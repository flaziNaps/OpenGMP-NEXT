package config

import (
	"fmt"
	"strconv"
)

// Model 保存有效模型、版本、文件关联及项目引用的数量上限。
type Model struct {
	ModelsPerUser, VersionsPerModel, FilesPerVersion, VersionsPerProject int64
}

// LoadModel 读取启动配置，未设置时使用默认值，拒绝非正整数和溢出。
func LoadModel() (Model, error) {
	var m Model
	for _, s := range []struct {
		key, fallback string
		dest          *int64
	}{
		{"MODEL_MAX_MODELS_PER_USER", "1000", &m.ModelsPerUser},
		{"MODEL_MAX_VERSIONS_PER_MODEL", "100", &m.VersionsPerModel},
		{"MODEL_MAX_FILES_PER_VERSION", "1000", &m.FilesPerVersion},
		{"MODEL_MAX_VERSIONS_PER_PROJECT", "100", &m.VersionsPerProject},
	} {
		n, err := strconv.ParseInt(env(s.key, s.fallback), 10, 64)
		if err != nil || n <= 0 {
			return m, fmt.Errorf("%s must be a positive integer", s.key)
		}
		*s.dest = n
	}
	return m, nil
}
