// Package file_test 验证文件名称和文件配置的公开契约。
package file_test

import (
	"strings"
	"testing"
	"time"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/config"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/file"
)

// TestNames 验证名称长度按 Unicode 字符计算并排除控制字符。
func TestNames(t *testing.T) {
	for _, v := range []string{"", ".", "..", "../x", "a\\b", "\r\n", "\x7f", "\xff", "  ", strings.Repeat("测", 256)} {
		if file.ValidName(v) {
			t.Errorf("accepted %q", v)
		}
	}
	if !file.ValidName(strings.Repeat("测", 255)) {
		t.Fatal("valid filename")
	}
}

// TestSettings 检查容量、时间及并发配置边界。
func TestSettings(t *testing.T) {
	t.Setenv("STORAGE_ROOT", t.TempDir())
	t.Setenv("FILE_UPLOAD_TIMEOUT", "2m")
	c, err := config.LoadFile()
	if err != nil || c.Timeout != 2*time.Minute {
		t.Fatal(c, err)
	}
	for key, v := range map[string]string{"STORAGE_ROOT": "relative", "FILE_UPLOAD_TIMEOUT": "0s", "FILE_UPLOADS_PER_USER": "0", "FILE_UPLOADS_GLOBAL": "-2", "FILE_USER_QUOTA_BYTES": "9223372036854775808", "FILE_MIN_FREE_DISK_BYTES": "-1", "FILE_MAX_SIZE_BYTES": "9223372036854775807"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, v)
			if _, e := config.LoadFile(); e == nil {
				t.Fatal("invalid configuration")
			}
		})
	}
}
