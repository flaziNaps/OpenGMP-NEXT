package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"net/url"
	"strconv"
	"unicode/utf8"
	"uuid"
)

// UUID 接受带连字符的用户接口 UUID，内部票据和对象键有独立的格式约束。
func UUID(value string) bool {
	_, err := uuid.Parse(value)
	return len(value) == 36 && err == nil
}

// Page 只接受唯一的分页参数及可选的单个筛选字段，默认每页二十项。
func Page(raw, filter string) (limit, offset int64, term *string, ok bool) {
	q, err := url.ParseQuery(raw)
	if err != nil {
		return
	}
	limit = 20
	for k, v := range q {
		if len(v) != 1 {
			return
		}
		if filter != "" && k == filter {
			term = &v[0]
			continue
		}
		n, e := strconv.ParseInt(v[0], 10, 64)
		if e != nil || n < 0 {
			return
		}
		switch k {
		case "limit":
			if n < 1 || n > 100 {
				return
			}
			limit = n
		case "offset":
			offset = n
		default:
			return
		}
	}
	return limit, offset, term, true
}

// Object 严格解码一个 UTF-8 对象，拒绝重复键和尾随数据，返回字段数。
// 调用方按模块白名单读取每个字段，并提供格式错误对应的业务错误。
func Object(body []byte, invalid error, field func(*json.Decoder, string) error) (int, error) {
	d := json.NewDecoder(bytes.NewReader(body))
	if t, e := d.Token(); e != nil || t != json.Delim('{') || !utf8.Valid(body) {
		return 0, invalid
	}
	seen := map[string]bool{}
	for d.More() {
		t, e := d.Token()
		k, ok := t.(string)
		if e != nil || !ok || seen[k] {
			return 0, invalid
		}
		seen[k] = true
		if err := field(d, k); err != nil {
			return 0, err
		}
	}
	if t, e := d.Token(); e != nil || t != json.Delim('}') {
		return 0, invalid
	}
	if _, e := d.Token(); e != io.EOF {
		return 0, invalid
	}
	return len(seen), nil
}
