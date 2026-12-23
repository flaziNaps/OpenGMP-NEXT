// 命令 conductor 注册 PoC-01 任务或运行独立 SDK Worker。
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/conductor-sdk/conductor-go/sdk/client"
	"github.com/conductor-sdk/conductor-go/sdk/settings"
	"github.com/conductor-sdk/conductor-go/sdk/worker"

	"github.com/flaziNaps/OpenGMP-NEXT/poc/conductor/probe"
)

func main() {
	port := flag.Int("port", 18080, "本机 API 端口")
	register := flag.Bool("register", false, "注册并读回定义")
	id := flag.String("id", "one", "Worker 标识")
	first := flag.Bool("first", false, "只领取加法任务")
	recoverFailure := flag.Bool("recover", false, "撤销持续失败注入")
	path := flag.String("events", ".local/events.jsonl", "追加事件文件")
	flag.Parse()
	base := fmt.Sprintf("http://127.0.0.1:%d", *port)
	if *register {
		if err := registerTasks(base); err != nil {
			log.Fatal(err)
		}
		return
	}
	file, err := os.OpenFile(*path, os.O_CREATE|os.O_APPEND|os.O_WRONLY|os.O_SYNC, 0600)
	if err != nil {
		log.Fatal(err)
	}
	defer file.Close()
	p := &probe.Probe{Worker: *id, Events: file, Recover: *recoverFailure}
	target, err := url.Parse(base)
	if err != nil {
		log.Fatal(err)
	}
	// SDK 内部创建 HTTP Transport，使用仅监听回环的临时代理观察每次真实更新。
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = p
	srv := httptest.NewServer(proxy)
	defer srv.Close()
	cfg := settings.NewHttpSettings(srv.URL + "/api")
	cfg.Timeout = 10 * time.Second
	runner := worker.NewTaskRunner(nil, cfg)
	if err := runner.SetPollTimeout(time.Second); err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var names []string
	for _, d := range probe.Definitions() {
		if *first && d.Name != "p01_add" {
			continue
		}
		if err := runner.StartWorker(d.Name, p.Execute, 1, 200*time.Millisecond); err != nil {
			log.Fatal(err)
		}
		names = append(names, d.Name)
	}
	<-ctx.Done()
	for _, name := range names {
		runner.Shutdown(name)
	}
	runner.WaitWorkers()
}

func registerTasks(base string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	api := client.MetadataResourceApiService{APIClient: client.NewAPIClient(nil, settings.NewHttpSettings(base+"/api"))}
	defs := probe.Definitions()
	if _, err := api.RegisterTaskDef(ctx, defs); err != nil {
		return err
	}
	for _, want := range defs {
		d, _, err := api.GetTaskDef(ctx, want.Name)
		if err != nil {
			return err
		}
		if d.Name != want.Name || d.RetryCount != want.RetryCount ||
			d.TimeoutSeconds != want.TimeoutSeconds || d.ResponseTimeoutSeconds != want.ResponseTimeoutSeconds ||
			d.RetryDelaySeconds != want.RetryDelaySeconds || d.TimeoutPolicy != want.TimeoutPolicy || d.RetryLogic != want.RetryLogic {
			return fmt.Errorf("%s 读回定义不一致", want.Name)
		}
		fmt.Println(d.Name, d.RetryCount, d.RetryDelaySeconds, d.ResponseTimeoutSeconds, d.TimeoutSeconds)
	}
	return nil
}
