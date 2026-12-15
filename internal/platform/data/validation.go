package data

import (
	"bytes"
	"encoding/json"
	"io"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
	"uuid"
)

const maxBody = 256 << 10

type input struct {
	name, description, category, source, sourceURL, license *string
	tags                                                    []string
	files                                                   []string
	dataset                                                 string
}

func validID(s string) bool {
	_, err := uuid.Parse(s)
	return len(s) == 36 && err == nil
}

func pagination(raw string) (int64, int64, error) {
	q, err := url.ParseQuery(raw)
	if err != nil {
		return 0, 0, invalidParameters
	}
	limit, offset := int64(20), int64(0)
	for k, v := range q {
		n, err := strconv.ParseInt(v[0], 10, 64)
		if len(v) != 1 || err != nil || n < 0 {
			return 0, 0, invalidParameters
		}
		switch k {
		case "limit":
			if n < 1 || n > 100 {
				return 0, 0, invalidParameters
			}
			limit = n
		case "offset":
			offset = n
		default:
			return 0, 0, invalidParameters
		}
	}
	return limit, offset, nil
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
	d := json.NewDecoder(bytes.NewReader(body))
	start, err := d.Token()
	if err != nil || start != json.Delim('{') || !utf8.Valid(body) {
		return in, invalidRequest
	}
	seen := map[string]bool{}
	for d.More() {
		token, err := d.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] {
			return in, invalidRequest
		}
		seen[key] = true
		switch {
		case key == "file_ids" && (kind == createBody || kind == filesBody):
			if d.Decode(&in.files) != nil || in.files == nil {
				return in, invalidRequest
			}
			if len(in.files) == 0 || len(in.files) > 4096 {
				return in, invalidParameters
			}
			unique := make(map[string]bool, len(in.files))
			for i, s := range in.files {
				id := strings.ToLower(s)
				if !validID(s) || unique[id] {
					return in, invalidParameters
				}
				in.files[i] = id
				unique[id] = true
			}
		case key == "dataset_id" && kind == referenceBody:
			if d.Decode(&in.dataset) != nil {
				return in, invalidRequest
			}
			if !validID(in.dataset) {
				return in, invalidParameters
			}
		case kind == createBody || kind == patchBody:
			if err := in.metadata(d, key); err != nil {
				return in, err
			}
		default:
			return in, invalidRequest
		}
	}
	if end, err := d.Token(); err != nil || end != json.Delim('}') {
		return in, invalidRequest
	}
	if _, err := d.Token(); err != io.EOF {
		return in, invalidRequest
	}
	if len(seen) == 0 || kind == createBody && (in.name == nil || in.files == nil) {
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
