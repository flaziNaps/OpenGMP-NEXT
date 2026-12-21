// Package delivery 定义同节点交付协议，不包含存储定位信息。
package delivery

import (
	"errors"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// Ticket 只交给可信调用方，不写入日志。
type Ticket struct {
	ID    string `json:"id"`
	Token string `json:"token"`
}

// Entry 表示一个实际副本，路径相对统一输入目录。
type Entry struct {
	File string `json:"file_id"`
	Path string `json:"path"`
	Size int64  `json:"size"`
	SHA  string `json:"sha256"`
}

// Request 在请求体中传递授权编号，只有文件请求指定文件编号。
type Request struct {
	ID   string `json:"id"`
	File string `json:"file_id,omitempty"`
}

// Reply 表示冻结清单。
type Reply struct {
	Entries []Entry `json:"entries"`
}

var uuid = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")

// UUID 限定协议中的规范小写标识。
func UUID(s string) bool { return uuid.MatchString(s) }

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

var sha = regexp.MustCompile("^[0-9a-f]{64}$")

// ValidSHA 检查冻结摘要是否为小写十六进制 SHA-256。
func ValidSHA(s string) bool { return sha.MatchString(s) }
