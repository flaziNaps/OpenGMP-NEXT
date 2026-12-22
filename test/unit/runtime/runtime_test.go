// Package runtime_test 验证不依赖运行中引擎的部署契约。
package runtime_test

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	rt "github.com/flaziNaps/OpenGMP-NEXT/internal/compute/runtime"
)

func TestConfig(t *testing.T) {
	c := rt.Defaults()
	if c.Default != (rt.Resources{CPU: 1, MemoryBytes: 1_000_000_000, PIDs: 128}) || c.Max != (rt.Resources{CPU: 4, MemoryBytes: 8_000_000_000, PIDs: 512}) {
		t.Fatal(c)
	}
	if c.Validate() == nil {
		t.Fatal("empty policy")
	}
	c.Trusted = []string{"docker.io/library/python@sha256:" + strings.Repeat("a", 64)}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	for field, change := range map[string]func(*rt.Config){
		"Socket":          func(c *rt.Config) { c.Socket = "tcp://localhost" },
		"Root":            func(c *rt.Config) { c.Root = "/a/../b" },
		"Instance":        func(c *rt.Config) { c.Instance = "../other" },
		"Trusted":         func(c *rt.Config) { c.Trusted = []string{"python:latest"} },
		"Default.PIDs":    func(c *rt.Config) { c.Default.PIDs = 0 },
		"Max.CPU":         func(c *rt.Config) { c.Max.CPU = 0 },
		"Max.MemoryBytes": func(c *rt.Config) { c.Max.MemoryBytes = 1 },
		"Default.CPU":     func(c *rt.Config) { c.Default.CPU = 5 },
		"StreamBytes":     func(c *rt.Config) { c.StreamBytes = -1 },
		"WorkBytes":       func(c *rt.Config) { c.WorkBytes = 1 },
		"TempBytes":       func(c *rt.Config) { c.TempBytes = 0 },
		"OutputBytes":     func(c *rt.Config) { c.OutputBytes = 100 },
		"LogBytes":        func(c *rt.Config) { c.LogBytes = 0 },
		"Timeout":         func(c *rt.Config) { c.Timeout = 0 },
	} {
		t.Run(field, func(t *testing.T) {
			bad := c
			change(&bad)
			if err := bad.Validate(); !errors.Is(err, rt.ErrInvalid) {
				t.Errorf("%s: got %v, want ErrInvalid", field, err)
			}
		})
	}
}

func TestOffline(t *testing.T) {
	c := rt.Defaults()
	c.Socket = filepath.Join(t.TempDir(), "absent.sock")
	c.Trusted = []string{"docker.io/library/python@sha256:" + strings.Repeat("a", 64)}
	if _, err := rt.New(t.Context(), c); !errors.Is(err, rt.ErrEngine) {
		t.Fatal(err)
	}
}

func TestEnvironment(t *testing.T) {
	t.Setenv("COMPUTE_TRUSTED", "docker.io/library/python@sha256:"+strings.Repeat("a", 64))
	for _, v := range []string{"", "0", "-1", "1GB", "9223372036854775808"} {
		t.Run("runBytes="+v, func(t *testing.T) {
			t.Setenv("COMPUTE_STAGE_RUN_BYTES", v)
			if _, err := rt.LoadConfig(); !errors.Is(err, rt.ErrInvalid) {
				t.Fatal(err)
			}
		})
	}
	t.Setenv("COMPUTE_CPU", "2")
	t.Setenv("COMPUTE_TIMEOUT", "1m")
	c, err := rt.LoadConfig()
	if err != nil || c.Default.CPU != 2 || c.Timeout.Seconds() != 60 {
		t.Fatal(c, err)
	}
	for _, key := range []string{"MAX_PIDS", "OUTPUT_BYTES", "TIMEOUT", "MEMORY_BYTES"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv("COMPUTE_"+key, "0")
			if _, err := rt.LoadConfig(); !errors.Is(err, rt.ErrInvalid) {
				t.Fatal(err)
			}
		})
	}
}

func TestPolicy(t *testing.T) {
	t.Setenv("COMPUTE_TRUSTED", "docker.io/library/python@sha256:"+strings.Repeat("a", 64))
	for k, v := range map[string]string{"CPU": "5", "MEMORY_BYTES": "9000000000", "PIDS": "513"} {
		t.Setenv("COMPUTE_"+k, v)
		t.Setenv("COMPUTE_MAX_"+k, v)
	}
	t.Setenv("COMPUTE_STAGE_TOTAL_BYTES", "42")
	c, err := rt.LoadConfig()
	if err != nil || c.Max != (rt.Resources{CPU: 5, MemoryBytes: 9_000_000_000, PIDs: 513}) || c.Max != c.Default || c.Stage.TotalBytes != 42 {
		t.Fatal(c, err)
	}
	for field, value := range map[string]string{
		"CPU": "6", "MEMORY_BYTES": "9000000001", "PIDS": "514",
		"MAX_CPU": "1025", "MAX_MEMORY_BYTES": "1125899906842625", "MAX_PIDS": "1073741825",
		"INPUT_BYTES": "-1", "MODEL_FILES": "0", "STAGE_TOTAL_BYTES": "9223372036854775808", "STAGE_TOTAL_FILES": "1e4", "STAGE_FREE_BYTES": "-1",
	} {
		t.Run(field, func(t *testing.T) {
			t.Setenv("COMPUTE_"+field, value)
			if _, err := rt.LoadConfig(); !errors.Is(err, rt.ErrInvalid) {
				t.Fatalf("%s=%s: %v", field, value, err)
			}
		})
	}
}

func TestStageUpgrade(t *testing.T) {
	t.Setenv("COMPUTE_TRUSTED", "example/image@sha256:"+strings.Repeat("a", 64))
	t.Setenv("COMPUTE_STAGE_FILE_BYTES", "200")
	t.Setenv("COMPUTE_STAGE_FILES", "12")
	c, e := rt.LoadConfig()
	if e != nil || c.Stage.FileBytes != 200 || c.Stage.Files != 12 {
		t.Fatal(c, e)
	}
	for _, k := range []string{"INPUT_BYTES", "MODEL_BYTES", "INPUT_FILES", "MODEL_FILES"} {
		t.Run(k, func(t *testing.T) {
			t.Setenv("COMPUTE_"+k, "1")
			if _, e := rt.LoadConfig(); !errors.Is(e, rt.ErrInvalid) || !strings.Contains(e.Error(), k) {
				t.Fatal(e)
			}
		})
	}
}
