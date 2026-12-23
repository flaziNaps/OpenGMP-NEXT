// Package probe 为 PoC-01 提供合成算术任务和局部上报故障注入。
package probe

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/conductor-sdk/conductor-go/sdk/model"
)

// Definitions 返回独立命名的任务，短响应期限只用于超时和进程退出实验。
func Definitions() []model.TaskDef {
	var out []model.TaskDef
	for _, op := range []string{"add", "mul", "out", "slow", "zero"} {
		d := model.TaskDef{
			Name: "p01_" + op, OwnerEmail: "poc@example.invalid",
			RetryCount: 1, RetryDelaySeconds: 2, RetryLogic: "FIXED",
			TimeoutPolicy: "RETRY", TimeoutSeconds: 180, ResponseTimeoutSeconds: 120,
		}
		if op == "slow" || op == "zero" {
			d.ResponseTimeoutSeconds = 5
		}
		if op == "zero" {
			d.RetryCount = 0
		}
		out = append(out, d)
	}
	return out
}

// Calculate 校验合成输入并计算单步结果。
func Calculate(name string, in map[string]any) (float64, error) {
	x, ok := in["x"].(float64)
	if !ok {
		return 0, errors.New("缺少数值 x")
	}
	if name == "p01_out" {
		return x, nil
	}
	n, ok := in["n"].(float64)
	if !ok {
		return 0, errors.New("缺少数值 n")
	}
	switch name {
	case "p01_add", "p01_slow", "p01_zero":
		return x + n, nil
	case "p01_mul":
		return x * n, nil
	}
	return 0, fmt.Errorf("未知任务 %q", name)
}

// Probe 在一个 Worker 进程内并发记录独立事件。首次使用后不可复制。
type Probe struct {
	Worker  string
	Recover bool
	Events  io.Writer
	mu      sync.Mutex
	active  int
	faults  sync.Map
}

func (p *Probe) record(kind string, data map[string]any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch kind {
	case "enter":
		p.active++
	case "exit":
		p.active--
	}
	data["active"] = p.active
	data["at"] = time.Now().UTC()
	data["worker"] = p.Worker
	data["event"] = kind
	// 证据不可写时停止实验，避免将缺失记录误判为没有重复执行。
	if err := json.NewEncoder(p.Events).Encode(data); err != nil {
		log.Fatalf("无法写入实验记录 %v", err)
	}
}

// Execute 供 SDK 调用。延迟仅模拟外部计算，工作流终止不会主动中断函数。
func (p *Probe) Execute(t *model.Task) (any, error) {
	in := t.InputData
	p.record("enter", map[string]any{
		"workflowId": t.WorkflowInstanceId, "taskId": t.TaskId,
		"taskReferenceName": t.ReferenceTaskName, "retriedTaskId": t.RetriedTaskId,
		"retry": t.RetryCount, "poll": t.PollCount, "scheduled": t.ScheduledTime,
		"start": t.StartTime, "input": in,
	})
	r := model.NewTaskResultFromTask(t)
	r.WorkerId = p.Worker
	r.Status = model.CompletedTask
	x, err := Calculate(t.TaskDefName, in)
	mode, _ := in["mode"].(string)
	switch {
	case err != nil:
		r.Status = model.FailedTask
		r.ReasonForIncompletion = err.Error()
	case mode == "fail" && !p.Recover || mode == "once" && t.RetryCount == 0:
		r.Status = model.FailedTask
		r.ReasonForIncompletion = "PoC-01 injected"
	case mode == "callback" && t.PollCount <= 1 && t.OutputData["pending"] != true:
		r.Status = model.InProgressTask
		r.CallbackAfterSeconds = 8
		r.OutputData = map[string]any{"pending": true}
	default:
		if mode == "before" || mode == "after" {
			p.faults.Store(t.TaskId, mode)
		}
		if mode == "long" && t.RetryCount == 0 {
			time.Sleep(65 * time.Second)
		}
		if mode == "load" {
			time.Sleep(2 * time.Second)
		}
		r.OutputData = map[string]any{"value": x}
	}
	p.record("exit", map[string]any{"workflowId": t.WorkflowInstanceId, "taskId": t.TaskId, "result": r})
	return r, nil
}

// RoundTrip 只拦截本进程的任务上报。每个指定 taskId 最多丢弃一次请求或成功响应。
func (p *Probe) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	if strings.Contains(req.URL.Path, "/tasks/poll/") {
		q := req.URL.Query()
		q.Set("workerid", p.Worker)
		req.URL.RawQuery = q.Encode()
	}
	if req.Method != "POST" || req.URL.Path != "/api/tasks" {
		return http.DefaultTransport.RoundTrip(req)
	}
	b, err := io.ReadAll(req.Body)
	req.Body.Close()
	if err != nil {
		return nil, err
	}
	var r model.TaskResult
	if err = json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	req.Body = io.NopCloser(bytes.NewReader(b))
	data := map[string]any{"taskId": r.TaskId, "workflowId": r.WorkflowInstanceId, "status": r.Status}
	mode, _ := p.faults.LoadAndDelete(r.TaskId)
	defer p.record("report", data)
	if mode == "before" {
		data["drop"] = mode
		return nil, errors.New("PoC-01 before")
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		data["transportError"] = true
		return nil, err
	}
	data["http"] = resp.StatusCode
	if mode == "after" && resp.StatusCode/100 == 2 {
		resp.Body.Close()
		data["drop"] = mode
		return nil, errors.New("PoC-01 after")
	}
	return resp, nil
}
