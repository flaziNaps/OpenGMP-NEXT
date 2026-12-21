package data

import (
	"encoding/json"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/httpapi"
)

const maxBody = 256 << 10

type input struct {
	name, description, category, source, sourceURL, license *string
	tags                                                    []string
	files                                                   []string
	dataset                                                 string
}

type bodyKind int

const (
	noBody bodyKind = iota
	createBody
	patchBody
	filesBody
	referenceBody
)

// 按操作限定字段，逐个读取键以拒绝 JSON 重复字段及大小写别名。
func decode(body []byte, kind bodyKind) (input, error) {
	var in input
	count, err := httpapi.Object(body, invalidRequest, func(d *json.Decoder, key string) error {

		switch {
		case key == "file_ids" && (kind == createBody || kind == filesBody):
			if d.Decode(&in.files) != nil || in.files == nil {
				return invalidRequest
			}
			if len(in.files) == 0 || len(in.files) > 4096 {
				return invalidParameters
			}
			unique := make(map[string]bool, len(in.files))
			for i, s := range in.files {
				id := strings.ToLower(s)
				if !httpapi.UUID(s) || unique[id] {
					return invalidParameters
				}
				in.files[i] = id
				unique[id] = true
			}
		case key == "dataset_id" && kind == referenceBody:
			if d.Decode(&in.dataset) != nil {
				return invalidRequest
			}
			if !httpapi.UUID(in.dataset) {
				return invalidParameters
			}
		case kind == createBody || kind == patchBody:
			if err := in.metadata(d, key); err != nil {
				return err
			}
		default:
			return invalidRequest
		}
		return nil
	})
	if err != nil {
		return in, err
	}
	if count == 0 || kind == createBody && (in.name == nil || in.files == nil) {
		return in, invalidParameters
	}
	return in, nil
}

func (in *input) metadata(d *json.Decoder, key string) error {
	if key == "tags" {
		if d.Decode(&in.tags) != nil || in.tags == nil {
			return invalidRequest
		}
		if len(in.tags) > 32 {
			return invalidParameters
		}
		for _, s := range in.tags {
			if strings.TrimSpace(s) == "" || strings.ContainsRune(s, 0) || utf8.RuneCountInString(s) > 64 {
				return invalidParameters
			}
		}
		return nil
	}
	fields := map[string]struct {
		dest **string
		max  int
	}{
		"name": {&in.name, 128}, "description": {&in.description, 4096}, "category": {&in.category, 128},
		"source": {&in.source, 256}, "source_url": {&in.sourceURL, 2048}, "license": {&in.license, 256},
	}
	field, ok := fields[key]
	var s *string
	if !ok || d.Decode(&s) != nil || s == nil || strings.ContainsRune(*s, 0) {
		return invalidRequest
	}
	if key == "name" {
		*s = strings.TrimSpace(*s)
		if *s == "" {
			return invalidParameters
		}
	}
	if utf8.RuneCountInString(*s) > field.max {
		return invalidParameters
	}
	if key == "source_url" && *s != "" {
		u, err := url.Parse(*s)
		if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") || strings.ContainsAny(*s, " \t\n\r") {
			return invalidParameters
		}
	}
	*field.dest = s
	return nil
}
