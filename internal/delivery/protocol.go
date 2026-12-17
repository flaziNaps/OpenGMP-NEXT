// Package delivery 定义同节点交付协议，不包含存储定位信息。
package delivery

import (
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"os"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Ticket 只交给可信调用方，不写入日志。
type Ticket struct {
	ID    string `json:"id"`
	Token string `json:"token"`
}

// Entry 表示一个实际副本，路径首段区分挂载点。
type Entry struct {
	File string `json:"file_id"`
	Path string `json:"path"`
	Size int64  `json:"size"`
	SHA  string `json:"sha256"`
}

// Request 通过请求体传递关联信息，恢复凭证单独放入请求头。
type Request struct {
	ID        string `json:"id"`
	Key       string `json:"key,omitempty"`
	Container string `json:"container,omitempty"`
	File      string `json:"file_id,omitempty"`
}

// Reply 只在清单操作中包含文件信息。
type Reply struct {
	State     string  `json:"state"`
	Container string  `json:"container,omitempty"`
	Entries   []Entry `json:"entries,omitempty"`
}

var uuid = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")

// UUID 限定协议中的规范小写标识。
func UUID(s string) bool { return uuid.MatchString(s) }

// Paths 在落盘前同时检测目录前缀冲突和重复目标。
type Paths struct{ files, dirs map[string]bool }

// Add 返回新增目录数。路径相对挂载根，失败后应丢弃整个集合。
func (p *Paths) Add(path string) (int, bool) {
	if p.files == nil {
		p.files = map[string]bool{}
		p.dirs = map[string]bool{}
	}
	if len(path) > 1152 || !utf8.ValidString(path) || strings.ContainsAny(path, "\\:") || strings.IndexFunc(path, unicode.IsControl) >= 0 || p.files[path] || p.dirs[path] {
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

// Config 从独立密钥文件加载同节点端口，禁止配置代理目标。
func Config() (string, string, error) {
	port := os.Getenv("ACCESS_PORT")
	if port == "" {
		port = "18091"
	}
	n, e := strconv.Atoi(port)
	path := os.Getenv("ACCESS_SECRET_FILE")
	st, err := os.Lstat(path)
	if e != nil || n < 1 || n > 65535 || err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Size() > 256 {
		return "", "", errors.New("invalid access configuration")
	}
	b, e := os.ReadFile(path)
	secret := strings.TrimSpace(string(b))
	if e != nil || !regexp.MustCompile("^[A-Za-z0-9_-]{32,128}$").MatchString(secret) {
		return "", "", errors.New("invalid service secret")
	}
	return "127.0.0.1:" + strconv.Itoa(n), secret, nil
}

// Recovery 派生只能用于终止核对的单向凭证，不能从中恢复读取令牌。
func (t Ticket) Recovery() string {
	sum := sha256.Sum256([]byte("access-recovery-v1/" + t.Token))
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:])
}
