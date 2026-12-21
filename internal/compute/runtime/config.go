package runtime

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// LoadConfig 从 COMPUTE_ 环境变量加载配置。必须提供逗号分隔的可信摘要清单。
func LoadConfig() (Config, error) {
	c := Defaults()
	for _, key := range []string{"INPUT_BYTES", "MODEL_BYTES", "INPUT_FILES", "MODEL_FILES"} {
		if _, ok := os.LookupEnv("COMPUTE_" + key); ok {
			return Config{}, fmt.Errorf("obsolete COMPUTE_%s: %w", key, ErrInvalid)
		}
	}
	for key, target := range map[string]*string{"SOCKET": &c.Socket, "ROOT": &c.Root, "INSTANCE": &c.Instance} {
		if v, ok := os.LookupEnv("COMPUTE_" + key); ok {
			*target = v
		}
	}
	c.Trusted = strings.Split(os.Getenv("COMPUTE_TRUSTED"), ",")
	for key, target := range map[string]*int64{
		"STAGE_FILE_BYTES": &c.Stage.FileBytes, "STAGE_FILES": &c.Stage.Files,
		"STAGE_RUN_BYTES": &c.Stage.RunBytes, "STAGE_TOTAL_BYTES": &c.Stage.TotalBytes,
		"STAGE_TOTAL_FILES": &c.Stage.TotalFiles, "STAGE_FREE_BYTES": &c.Stage.FreeBytes,
		"CPU": &c.Default.CPU, "MEMORY_BYTES": &c.Default.MemoryBytes, "PIDS": &c.Default.PIDs,
		"MAX_CPU": &c.Max.CPU, "MAX_MEMORY_BYTES": &c.Max.MemoryBytes, "MAX_PIDS": &c.Max.PIDs,
		"WORK_BYTES": &c.WorkBytes, "TEMP_BYTES": &c.TempBytes, "OUTPUT_BYTES": &c.OutputBytes,
		"LOG_BYTES": &c.LogBytes, "STREAM_BYTES": &c.StreamBytes,
	} {
		if v, ok := os.LookupEnv("COMPUTE_" + key); ok {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n <= 0 {
				return Config{}, fmt.Errorf("COMPUTE_%s: %w", key, ErrInvalid)
			}
			*target = n
		}
	}
	if v, ok := os.LookupEnv("COMPUTE_TIMEOUT"); ok {
		timeout, err := time.ParseDuration(v)
		if err != nil {
			return Config{}, fmt.Errorf("COMPUTE_TIMEOUT: %w", ErrInvalid)
		}
		c.Timeout = timeout
	}
	return c, c.Validate()
}
