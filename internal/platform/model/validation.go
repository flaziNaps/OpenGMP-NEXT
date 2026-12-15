package model

import (
	"bytes"
	"encoding/json"
	"io"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
	"uuid"
)

type bodyKind int

const (
	noBody bodyKind = iota
	createModel
	patchModel
	createVersion
	patchVersion
	fileBody
	refBody
)

type input struct {
	name, description, category, sourceURL, label, externalVersion *string
	tags                                                           []string
	kind, provider, externalID, fileID, path, ref                  string
}

func validID(s string) bool {
	_, err := uuid.Parse(s)
	return len(s) == 36 && err == nil
}

func (r *request) query(raw string, list, search bool) error {
	q, err := url.ParseQuery(raw)
	if err != nil || !list && raw != "" {
		return invalidParameters
	}
	r.limit = 20
	for k, v := range q {
		if len(v) != 1 {
			return invalidParameters
		}
		if k == "q" && search {
			r.term = strings.TrimSpace(v[0])
			if !validText(r.term, 128) {
				return invalidParameters
			}
			continue
		}
		n, err := strconv.ParseInt(v[0], 10, 64)
		if err != nil || n < 0 {
			return invalidParameters
		}
		switch k {
		case "limit":
			if n < 1 || n > 100 {
				return invalidParameters
			}
			r.limit = n
		case "offset":
			r.offset = n
		default:
			return invalidParameters
		}
	}
	return nil
}

func validText(s string, max int) bool {
	return utf8.ValidString(s) && utf8.RuneCountInString(s) <= max && !strings.ContainsRune(s, 0)
}

// 路径按原始 UTF-8 字节比较。拒绝转义、不可见格式符和解码替换符，避免产生歧义。
func validPath(path string) bool {
	if len(path) > 1024 || !utf8.ValidString(path) || strings.ContainsAny(path, "\\:%") || strings.IndexFunc(path, unicode.IsControl) >= 0 ||
		strings.ContainsRune(path, utf8.RuneError) || strings.ContainsFunc(path, func(r rune) bool { return unicode.Is(unicode.Cf, r) }) {
		return false
	}
	for _, part := range strings.Split(path, "/") {
		if part == "" || strings.TrimSpace(part) != part || strings.HasSuffix(part, ".") {
			return false
		}
	}
	return true
}

// 先收集所有文件路径，再按分隔符检查祖先，结果不依赖输入顺序。
func checkPaths(files []link) error {
	paths := make(map[string]bool, len(files))
	for _, f := range files {
		if !validPath(f.Path) || paths[f.Path] {
			return pathConflict
		}
		paths[f.Path] = true
	}
	for path := range paths {
		for i, c := range path {
			if c == '/' && paths[path[:i]] {
				return pathConflict
			}
		}
	}
	return nil
}

func allowedFields(kind bodyKind) map[string]int {
	fields := map[string]int{}
	switch kind {
	case createModel, patchModel:
		fields = map[string]int{"name": 128, "description": 4096, "category": 128, "source_url": 2048, "tags": 64}
		if kind == createModel {
			fields["type"] = 8
			fields["provider"] = 128
			fields["external_model_id"] = 512
		}
	case createVersion, patchVersion:
		fields = map[string]int{"label": 64, "description": 4096, "external_version_id": 512}
	case fileBody:
		fields = map[string]int{"file_id": 36, "path": 1024}
	case refBody:
		fields["model_version_id"] = 36
	}
	return fields
}

func (in *input) decode(body []byte, kind bodyKind) error {
	d := json.NewDecoder(bytes.NewReader(body))
	if start, err := d.Token(); err != nil || start != json.Delim('{') || !utf8.Valid(body) {
		return invalidRequest
	}
	// 按操作列出可写字段，避免大小写别名、重复键和客户端指定所有者。
	fields := allowedFields(kind)
	seen := map[string]bool{}
	for d.More() {
		token, err := d.Token()
		key, ok := token.(string)
		if err != nil || !ok || fields[key] == 0 || seen[key] {
			return invalidRequest
		}
		seen[key] = true
		if key == "tags" {
			if d.Decode(&in.tags) != nil || in.tags == nil {
				return invalidRequest
			}
			if len(in.tags) > 32 {
				return invalidParameters
			}
			for _, tag := range in.tags {
				if strings.TrimSpace(tag) == "" || !validText(tag, 64) {
					return invalidParameters
				}
			}
			continue
		}
		if err := in.stringField(d, key, fields[key]); err != nil {
			return err
		}
	}
	if end, err := d.Token(); err != nil || end != json.Delim('}') {
		return invalidRequest
	}
	if _, err := d.Token(); err != io.EOF {
		return invalidRequest
	}
	if len(seen) == 0 {
		return invalidParameters
	}
	switch kind {
	case createModel:
		if in.name == nil {
			return invalidParameters
		}
		switch in.kind {
		case "MANAGED":
			if in.provider != "" || in.externalID != "" || in.sourceURL != nil {
				return invalidParameters
			}
		case "EXTERNAL":
			if in.provider == "" || in.externalID == "" {
				return invalidParameters
			}
		default:
			return invalidParameters
		}
	case createVersion:
		if in.label == nil {
			return invalidParameters
		}
	case fileBody:
		if !validID(in.fileID) || !validPath(in.path) {
			return invalidParameters
		}
	case refBody:
		if !validID(in.ref) {
			return invalidParameters
		}
	}
	return nil
}

func (in *input) stringField(d *json.Decoder, key string, max int) error {
	var value *string
	if d.Decode(&value) != nil || value == nil {
		return invalidRequest
	}
	s := *value
	switch key {
	case "name", "label", "provider", "external_model_id", "external_version_id":
		s = strings.TrimSpace(s)
		if (s == "" && key != "external_version_id") || strings.IndexFunc(s, unicode.IsControl) >= 0 {
			return invalidParameters
		}
	}
	if !validText(s, max) {
		return invalidParameters
	}
	switch key {
	case "name":
		in.name = &s
	case "type":
		in.kind = s
	case "provider":
		in.provider = s
	case "external_model_id":
		in.externalID = s
	case "label":
		in.label = &s
	case "description":
		in.description = &s
	case "category":
		in.category = &s
	case "external_version_id":
		in.externalVersion = &s
	case "source_url":
		if s != "" {
			u, err := url.Parse(s)
			if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") || strings.ContainsAny(s, " \t\n\r") {
				return invalidParameters
			}
		}
		in.sourceURL = &s
	case "file_id":
		in.fileID = s
	case "path":
		in.path = s
	case "model_version_id":
		in.ref = s
	}
	return nil
}
