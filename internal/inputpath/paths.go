// Package inputpath 统一校验只读输入树的相对路径和目录数量。
package inputpath

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Paths 在落盘前同时检测目录前缀冲突和重复目标。
type Paths struct{ files, dirs map[string]bool }

// Add 返回新增目录数。路径相对挂载根，失败后应丢弃整个集合。
func (p *Paths) Add(path string) (int, bool) {
	if p.files == nil {
		p.files = map[string]bool{}
		p.dirs = map[string]bool{}
	}
	if len(path) > 1152 || !utf8.ValidString(path) || strings.ContainsAny(path, "\\:") || strings.IndexFunc(path, unicode.IsControl) >= 0 || strings.ContainsRune(path, utf8.RuneError) || strings.ContainsFunc(path, func(r rune) bool { return unicode.Is(unicode.Cf, r) }) || p.files[path] || p.dirs[path] {
		return 0, false
	}
	parts := strings.Split(path, "/")
	if len(parts) > 18 {
		return 0, false
	}
	n := len(p.dirs)
	for i, s := range parts {
		if s == "" || s == "." || s == ".." || len(s) > 255 {
			return 0, false
		}
		if i > 0 {
			prefix := strings.Join(parts[:i], "/")
			if p.files[prefix] {
				return 0, false
			}
			p.dirs[prefix] = true
		}
	}
	p.files[path] = true
	return len(p.dirs) - n, len(p.dirs) <= 4096
}
