package model

import (
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/httpapi"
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
	name, description, category, label *string
	tags                               []string
	kind, fileID, path, ref            string
}

func (r *request) query(raw string, list, search bool) error {
	if !list && raw != "" {
		return invalidParameters
	}
	var term *string
	var ok bool
	r.limit, r.offset, term, ok = httpapi.Page(raw, "q")
	if !ok || term != nil && !search {
		return invalidParameters
	}
	if term != nil {
		r.term = strings.TrimSpace(*term)
		if !validText(r.term, 128) {
			return invalidParameters
		}
	}
	return nil
}

func validText(s string, max int) bool {
	return utf8.ValidString(s) && utf8.RuneCountInString(s) <= max && !strings.ContainsRune(s, 0)
}

// ValidPath 检查单个模型清单路径，发布和交付均须校验。
// 路径按原始 UTF-8 字节比较。拒绝转义、不可见格式符和解码替换符，避免产生歧义。
func ValidPath(path string) bool {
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
		if !ValidPath(f.Path) || paths[f.Path] {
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
		fields = map[string]int{"name": 128, "description": 4096, "category": 128, "tags": 64}
		if kind == createModel {
			fields["type"] = 8

		}
	case createVersion, patchVersion:
		fields = map[string]int{"label": 64, "description": 4096}
	case fileBody:
		fields = map[string]int{"file_id": 36, "path": 1024}
	case refBody:
		fields["model_version_id"] = 36
	}
	return fields
}

func (in *input) decode(body []byte, kind bodyKind) error {
	fields := allowedFields(kind)
	count, err := httpapi.Object(body, invalidRequest, func(d *json.Decoder, key string) error {
		if fields[key] == 0 {
			return invalidRequest
		}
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
			return nil
		}
		if err := in.stringField(d, key, fields[key]); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	if count == 0 {
		return invalidParameters
	}
	switch kind {
	case createModel:
		if in.name == nil {
			return invalidParameters
		}
		if in.kind != "MANAGED" {
			return invalidParameters
		}
	case createVersion:
		if in.label == nil {
			return invalidParameters
		}
	case fileBody:
		if !httpapi.UUID(in.fileID) || !ValidPath(in.path) {
			return invalidParameters
		}
	case refBody:
		if !httpapi.UUID(in.ref) {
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
	case "name", "label":
		s = strings.TrimSpace(s)
		if s == "" || strings.IndexFunc(s, unicode.IsControl) >= 0 {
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
	case "label":
		in.label = &s
	case "description":
		in.description = &s
	case "category":
		in.category = &s
	case "file_id":
		in.fileID = s
	case "path":
		in.path = s
	case "model_version_id":
		in.ref = s
	}
	return nil
}
