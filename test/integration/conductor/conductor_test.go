//go:build poc01

// Package conductor_test 通过真实 SDK 和独立 Worker 验证内联定义。
package conductor_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"github.com/conductor-sdk/conductor-go/sdk/client"
	"github.com/conductor-sdk/conductor-go/sdk/model"
	"github.com/conductor-sdk/conductor-go/sdk/settings"
)

func TestInline(t *testing.T) {
	port, err := strconv.Atoi(os.Getenv("API_PORT"))
	if err != nil || port < 1024 || port > 65535 || os.Getenv("BATCH") == "" {
		t.Fatal("请通过 poc/conductor/verify 启动专项")
	}
	api := client.WorkflowResourceApiService{APIClient: client.NewAPIClient(nil, settings.NewHttpSettings("http://127.0.0.1:"+strconv.Itoa(port)+"/api"))}
	for _, tc := range []struct {
		flow, x string
		want    float64
	}{{"add", "10", 15}, {"A", "10", 30}, {"B", "10", 25}, {"A", "3", 16}, {"B", "3", 11}} {
		ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
		cmd := exec.CommandContext(ctx, "./lab", "def", tc.flow)
		cmd.Dir = "../../../poc/conductor"
		cmd.Env = append(os.Environ(), "X="+tc.x, "ADD=5", "MUL=2", "KEY=")
		b, err := cmd.Output()
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		var req model.StartWorkflowRequest
		if err := json.Unmarshal(b, &req); err != nil {
			cancel()
			t.Fatal(err)
		}
		t.Logf("定义 %s", b)
		id, _, err := api.StartWorkflowWithRequest(ctx, req)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		for {
			wf, _, err := api.GetExecutionStatus(ctx, id, nil)
			if err != nil {
				cancel()
				t.Fatalf("%s 查询失败 %v", id, err)
			}
			if wf.Status != model.RunningWorkflow {
				cancel()
				t.Logf("%s %s %v", id, wf.Status, wf.Output)
				for _, task := range wf.Tasks {
					t.Log(task.ReferenceTaskName, task.TaskId, task.InputData, task.OutputData)
				}
				if wf.Status != model.CompletedWorkflow || wf.Output["value"] != tc.want || len(wf.Tasks) != len(req.WorkflowDef.Tasks) {
					t.Fatalf("%s 结果或尝试次数不符", id)
				}
				break
			}
			select {
			case <-ctx.Done():
				cancel()
				t.Fatalf("%s 等待超时", id)
			case <-time.After(time.Second):
			}
		}
	}
}
