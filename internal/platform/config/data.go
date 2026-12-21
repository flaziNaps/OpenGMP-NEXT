package config

import (
	"fmt"
	"strconv"
)

// Data 保存各层关联数量限制。
type Data struct {
	DatasetsPerUser, FilesPerDataset, DatasetsPerProject int64
}

// LoadData 读取启动时的限制，拒绝非正整数与超出 int64 的配置。
func LoadData() (Data, error) {
	var d Data
	for _, s := range []struct {
		key, fallback string
		dest          *int64
	}{
		{"DATA_MAX_DATASETS_PER_USER", "1000", &d.DatasetsPerUser},
		{"DATA_MAX_FILES_PER_DATASET", "1000", &d.FilesPerDataset},
		{"DATA_MAX_DATASETS_PER_PROJECT", "100", &d.DatasetsPerProject},
	} {
		n, err := positive(s.key, s.fallback)
		if err != nil {
			return d, err
		}
		*s.dest = n
	}
	return d, nil
}

func positive(key, fallback string) (int64, error) {
	n, err := strconv.ParseInt(env(key, fallback), 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer", key)
	}
	return n, nil
}
