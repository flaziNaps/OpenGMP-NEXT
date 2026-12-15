package config

import (
	"fmt"
	"strconv"
)

// Data 保存项目逻辑字节上限和各层关联数量限制。
type Data struct {
	ProjectQuota, DatasetsPerUser, FilesPerDataset, DatasetsPerProject int64
}

// LoadData 读取启动时的限制，拒绝非正整数与超出 int64 的配置。
func LoadData() (Data, error) {
	var d Data
	for _, s := range []struct {
		key, fallback string
		dest          *int64
	}{
		{"DATA_PROJECT_QUOTA_BYTES", "5000000000", &d.ProjectQuota},
		{"DATA_MAX_DATASETS_PER_USER", "1000", &d.DatasetsPerUser},
		{"DATA_MAX_FILES_PER_DATASET", "1000", &d.FilesPerDataset},
		{"DATA_MAX_DATASETS_PER_PROJECT", "100", &d.DatasetsPerProject},
	} {
		n, err := strconv.ParseInt(env(s.key, s.fallback), 10, 64)
		if err != nil || n <= 0 {
			return d, fmt.Errorf("%s must be a positive integer", s.key)
		}
		*s.dest = n
	}
	return d, nil
}
