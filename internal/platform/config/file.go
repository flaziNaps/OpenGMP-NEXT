package config

import (
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strconv"
	"time"
)

// File 保存文件存储路径、字节限额和单实例上传限制。
type File struct {
	Root                    string
	MaxSize, Quota, MinFree int64
	PerUser, Global         int64
	Timeout                 time.Duration
}

// Validate 拒绝无效路径、非正限制及无法安全计入请求开销的上限。
func (f File) Validate() error {
	if !filepath.IsAbs(f.Root) || filepath.Clean(f.Root) != f.Root || f.Root == "/" {
		return errors.New("invalid STORAGE_ROOT")
	}
	if f.MaxSize <= 0 || f.MaxSize > math.MaxInt64-(64<<10) || f.Quota <= 0 || f.MinFree < 0 || f.PerUser <= 0 || f.Global <= 0 || f.Timeout <= 0 {
		return errors.New("invalid file limits")
	}
	return nil
}

// LoadFile 从环境读取文件配置，容量使用十进制字节。
func LoadFile() (File, error) {
	f := File{Root: env("STORAGE_ROOT", "/srv/opengmp/storage")}
	for _, s := range []struct {
		key, def string
		target   *int64
	}{
		{"FILE_MAX_SIZE_BYTES", "800000000", &f.MaxSize},
		{"FILE_USER_QUOTA_BYTES", "10000000000", &f.Quota},
		{"FILE_MIN_FREE_DISK_BYTES", "1000000000", &f.MinFree},
		{"FILE_UPLOADS_PER_USER", "2", &f.PerUser},
		{"FILE_UPLOADS_GLOBAL", "8", &f.Global},
	} {
		n, err := strconv.ParseInt(env(s.key, s.def), 10, 64)
		if err != nil {
			return f, fmt.Errorf("invalid %s", s.key)
		}
		*s.target = n
	}
	var err error
	f.Timeout, err = time.ParseDuration(env("FILE_UPLOAD_TIMEOUT", "30m"))
	if err != nil {
		return f, errors.New("invalid FILE_UPLOAD_TIMEOUT")
	}
	return f, f.Validate()
}
