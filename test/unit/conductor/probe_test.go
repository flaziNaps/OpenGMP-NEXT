// Package conductor_test 验证合成计算和 SDK 对本地 HTTP 替身的请求。
package conductor_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/conductor-sdk/conductor-go/sdk/model"
	"github.com/conductor-sdk/conductor-go/sdk/settings"
	"github.com/conductor-sdk/conductor-go/sdk/worker"

	"github.com/flaziNaps/OpenGMP-NEXT/poc/conductor/probe"
)

func TestCalculate(t *testing.T) {
	for _, tc := range []struct {
		name string
		want float64
	}{{"add", 15}, {"mul", 50}, {"out", 10}} {
		got, err := probe.Calculate("p01_"+tc.name, map[string]any{"x": 10.0, "n": 5.0})
		if err != nil || got != tc.want {
			t.Fatalf("%s 得到 %v，错误 %v", tc.name, got, err)
		}
	}
	if _, err := probe.Calculate("p01_add", nil); err == nil {
		t.Fatal("接受了空输入")
	}
}

func TestInjection(t *testing.T) {
	p := &probe.Probe{Worker: "test", Events: io.Discard}
	task := &model.Task{TaskDefName: "p01_add", TaskId: "t", InputData: map[string]any{"x": 10.0, "n": 5.0}}
	for _, tc := range []struct {
		mode        string
		retry, poll int32
		want        model.TaskResultStatus
	}{
		{"callback", 0, 1, model.InProgressTask}, {"callback", 0, 2, model.CompletedTask}, {"once", 0, 1, model.FailedTask}, {"once", 1, 1, model.CompletedTask}, {"fail", 1, 1, model.FailedTask},
	} {
		task.InputData["mode"] = tc.mode
		task.RetryCount, task.PollCount = tc.retry, tc.poll
		v, err := p.Execute(task)
		if err != nil || v.(*model.TaskResult).Status != tc.want {
			t.Fatalf("%+v 得到 %v", tc, v)
		}
	}
}

func TestSDK(t *testing.T) {
	for _, mode := range []string{"normal", "before", "after"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			var sent atomic.Bool
			var reports atomic.Int32
			done := make(chan struct{}, 1)
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/tasks/poll/batch/p01_add":
					if r.URL.Query().Get("workerid") != "local" {
						t.Error("Worker 标识错误")
					}
					w.Header().Set("Content-Type", "application/json")
					if sent.Swap(true) {
						fmt.Fprint(w, "[]")
						return
					}
					fmt.Fprintf(w, `[{"taskId":"t","workflowInstanceId":"w","taskDefName":"p01_add","inputData":{"x":10,"n":5,"mode":%q}}]`, mode)
				case "/api/tasks":
					var result model.TaskResult
					if err := json.NewDecoder(r.Body).Decode(&result); err != nil || result.OutputData["value"] != 15.0 || result.Status != model.CompletedTask || result.WorkerId != "local" {
						t.Errorf("上报 %v，错误 %v", result, err)
					}
					count := reports.Add(1)
					if mode != "after" || count == 2 {
						select {
						case done <- struct{}{}:
						default:
						}
					}
					w.Header().Set("Content-Type", "text/plain")
					fmt.Fprint(w, "t")
				default:
					t.Errorf("路径 %s", r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer backend.Close()
			target, err := url.Parse(backend.URL)
			if err != nil {
				t.Fatal(err)
			}
			proxy := httputil.NewSingleHostReverseProxy(target)
			var events bytes.Buffer
			p := &probe.Probe{Worker: "local", Events: &events}
			proxy.Transport = p
			server := httptest.NewServer(proxy)
			defer server.Close()
			runner := worker.NewTaskRunner(nil, settings.NewHttpSettings(server.URL+"/api"))
			if err := runner.StartWorker("p01_add", p.Execute, 1, 50*time.Millisecond); err != nil {
				t.Fatal(err)
			}
			select {
			case <-done:
			case <-time.After(18 * time.Second):
				t.Error("SDK 未完成上报")
			}
			runner.Shutdown("p01_add")
			runner.WaitWorkers()
			t.Log(events.String())
			want := 1
			if mode != "normal" {
				want = 2
			}
			if bytes.Count(events.Bytes(), []byte(`"event":"enter"`)) != 1 || bytes.Count(events.Bytes(), []byte(`"event":"report"`)) != want {
				t.Fatal("执行或上报次数错误")
			}
		})
	}
}
