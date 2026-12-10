package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
)

// Redis 键的前缀把临时登录记录和正式会话分开，方便查找各自的记录。
const statePrefix = "auth:oidc:state:"
const sessionPrefix = "auth:session:"

var errMissing = errors.New("authentication record missing or expired")

// loginTransaction 保存跳转去门户前需要记住的信息，等浏览器回到平台时用于核对。
type loginTransaction struct {
	Browser  string `json:"browser"`
	Nonce    string `json:"nonce"`
	Verifier string `json:"verifier,omitempty"`
}

// session 是一次已完成登录的记录，包含本地账号编号、起止时间和写操作校验值。
type session struct {
	UserID          string `json:"user_id"`
	AuthenticatedAt int64  `json:"authenticated_at"`
	ExpiresAt       int64  `json:"expires_at"`
	CSRF            string `json:"csrf"`
}

// randomID 使用系统的安全随机源生成难以猜测的编号，并编码为网址和 Cookie 可携带的字符。
func randomID() (string, error) {
	var data [32]byte
	if _, err := rand.Read(data[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data[:]), nil
}

// validID 先检查编号格式。编号是否对应有效记录，还要去 Redis 核对。
func validID(id string) bool {
	if len(id) != 43 {
		return false
	}
	_, err := base64.RawURLEncoding.Strict().DecodeString(id)
	return err == nil
}

// consumeTransaction 先核对浏览器标识再删除记录。Redis 将读取、核对和删除作为一次操作执行，
// 因此错误的浏览器不会删除正确的记录，两个同时到达的请求也只有一个能取到它。
var consumeTransaction = redis.NewScript(`
	local value = redis.call('GET', KEYS[1])
	if not value or cjson.decode(value).browser ~= ARGV[1] then return nil end
	redis.call('DEL', KEYS[1])
	return value
`)

// countLogin 增加来源的登录次数。第一条记录设置六十秒有效期，到期后重新计数。
var countLogin = redis.NewScript(`
	local count = redis.call('INCR', KEYS[1])
	if count == 1 then redis.call('EXPIRE', KEYS[1], 60) end
	return count
`)

// saveJSON 把记录转换成 Redis 可保存的文本，只在编号尚未使用时写入，并设置自动过期时间。
func saveJSON(ctx context.Context, rdb *redis.Client, key string, data any, ttl time.Duration) error {
	value, err := json.Marshal(data)
	if err != nil {
		return err
	}
	ok, err := rdb.SetNX(ctx, key, value, ttl).Result()
	if err == nil && !ok {
		return errors.New("authentication record already exists")
	}
	return err
}

// loadSession 根据编号查询会话，同时检查记录内的结束时间。每次读取都沿用原来的结束时间。
func loadSession(ctx context.Context, rdb *redis.Client, id string) (session, error) {
	var s session
	data, err := rdb.Get(ctx, sessionPrefix+id).Bytes()
	if errors.Is(err, redis.Nil) {
		return s, errMissing
	}
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return s, err
	}
	if s.ExpiresAt <= time.Now().Unix() {
		return s, errMissing
	}
	return s, nil
}
