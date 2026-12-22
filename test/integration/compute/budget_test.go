package compute

import (
	"errors"
	"math"
	"os"
	process "os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"testing"

	rt "github.com/flaziNaps/OpenGMP-NEXT/internal/compute/runtime"
	"golang.org/x/sys/unix"
)

func tiny(t *testing.T) rt.Config {
	t.Helper()
	c := config(t)
	c.Stage = rt.Staging{FileBytes: 3, Files: 2, RunBytes: 4, TotalBytes: 4, TotalFiles: 2, FreeBytes: 4096}
	return c
}

func rejectBudget(t *testing.T, r rt.Runtime, s rt.Spec) {
	t.Helper()
	if k, e := r.Create(t.Context(), s); k != "" || !errors.Is(e, rt.ErrBudget) {
		t.Fatalf("expected budget rejection: %s %v", k, e)
	}
}

func TestStageBudget(t *testing.T) {
	c := tiny(t)
	r := open(t, c)
	for name, change := range map[string]func(rt.Spec){
		"input":    func(s rt.Spec) { s.Inputs["x"] = rt.Bytes([]byte("1234")); delete(s.Inputs, "power") },
		"model":    func(s rt.Spec) { s.Inputs["power"] = rt.Bytes([]byte("1234")); delete(s.Inputs, "x") },
		"inputs":   func(s rt.Spec) { s.Inputs["z"] = rt.Bytes(nil) },
		"models":   func(s rt.Spec) { s.Inputs["z"] = rt.Bytes(nil) },
		"combined": func(s rt.Spec) { s.Inputs["power"] = rt.Bytes([]byte("12")) },
	} {
		t.Run(name, func(t *testing.T) { s := spec(idle); change(s); rejectBudget(t, r, s) })
	}
	must(t, r.Close())
	c.Stage.FreeBytes = math.MaxInt64
	rejectBudget(t, open(t, c), spec(idle))
}

func TestStageConcurrency(t *testing.T) {
	c := tiny(t)
	// 将累计文件数放宽，单独验证字节竞争。
	c.Stage.TotalFiles = 20
	r := open(t, c)
	type outcome struct {
		k   string
		err error
	}
	results := make(chan outcome, 8)
	for range 8 {
		go func() { k, e := r.Create(t.Context(), spec(idle)); results <- outcome{k, e} }()
	}
	var keys []string
	for range 8 {
		x := <-results
		if x.err == nil {
			keys = append(keys, x.k)
		} else if !errors.Is(x.err, rt.ErrBudget) {
			t.Error(x.err)
		}
	}
	if len(keys) != 1 {
		t.Fatal(keys)
	}
	k := keys[0]
	must(t, r.Close())
	r = open(t, c)
	rejectBudget(t, r, spec(idle))
	must(t, r.Remove(t.Context(), k))
	rejectBudget(t, r, spec(idle))
	small := spec(idle)
	small.Inputs["x"] = rt.Bytes(nil)
	path := filepath.Join(c.Root, k, "inputs")
	must(t, os.Chmod(path, 0500))
	if err := r.Cleanup(k); err == nil {
		t.Fatal("cleanup unexpectedly succeeded")
	}
	must(t, os.Chmod(path, 0755))
	rejectBudget(t, r, small)
	must(t, r.Close())
	r = open(t, c)
	rejectBudget(t, r, small)
	must(t, r.Cleanup(k))
	for range 3 {
		key, e := r.Create(t.Context(), spec(idle))
		must(t, e)
		finish(t, r, key)
	}
	must(t, r.Close())
	c.Stage.TotalFiles = 2
	c.Stage.TotalBytes = 100
	r = open(t, c)
	s := spec(idle)
	s.Inputs["x"] = rt.Bytes(nil)
	s.Inputs["power"] = rt.Bytes(nil)
	k, e := r.Create(t.Context(), s)
	must(t, e)
	rejectBudget(t, r, s)
	finish(t, r, k)
}

// 只收紧独立测试子进程的文件上限，让真实写入在半途收到 EFBIG。
func TestStageWriteFailure(t *testing.T) {
	c := config(t)
	if os.Getenv("OGMP_FILE_CHILD") != "1" {
		cmd := process.CommandContext(t.Context(), os.Args[0], "-test.run=^TestStageWriteFailure$")
		cmd.Env = append(os.Environ(), "OGMP_FILE_CHILD=1")
		if b, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("%s: %v", b, e)
		}
		return
	}
	c.Stage.TotalBytes = 4097
	r := open(t, c)
	var old unix.Rlimit
	must(t, unix.Getrlimit(unix.RLIMIT_FSIZE, &old))
	signal.Ignore(unix.SIGXFSZ)
	must(t, unix.Setrlimit(unix.RLIMIT_FSIZE, &unix.Rlimit{Cur: 2048, Max: old.Max}))
	s := spec(idle)
	s.Inputs["x"] = rt.Bytes(make([]byte, 4096))
	key, e := r.Create(t.Context(), s)
	must(t, unix.Setrlimit(unix.RLIMIT_FSIZE, &old))
	if key != "" || !errors.Is(e, unix.EFBIG) {
		t.Fatal(key, e)
	}
	key, e = r.Create(t.Context(), s)
	must(t, e)
	finish(t, r, key)
}

// TestDefaultStageCount 用空文件隔离默认数量限制，验证拒绝后可全额使用预算。
func TestDefaultStageCount(t *testing.T) {
	r := open(t, config(t))
	s := spec(idle)
	s.Inputs = make(map[string]rt.Source)
	for i := range 1001 {
		s.Inputs[strconv.Itoa(i)] = rt.Bytes(nil)
	}
	rejectBudget(t, r, s)
	delete(s.Inputs, "1000")
	p, e := r.Prepare(t.Context(), s)
	must(t, e)
	must(t, r.Cleanup(p.Key()))
}
