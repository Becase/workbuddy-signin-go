package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// localNow 与 Web 版保持一致：固定按北京时间（UTC+8），不依赖镜像里的 tzdata。
func localNow() time.Time {
	return time.Now().In(time.FixedZone("CST", 8*3600))
}

func todayStr() string  { return localNow().Format("2006-01-02") }
func stampStr() string  { return localNow().Format("2006-01-02 15:04:05") }
func minuteStr() string { return localNow().Format("2006-01-02 15:04") }
func shortDay() string  { return localNow().Format("01-02") }

// ---------- JSON 通用助手 ----------

// dig 在可能被 data/result/resp/response 包裹的响应里找字段。
func dig(obj interface{}, key string) interface{} {
	m, ok := obj.(map[string]interface{})
	if !ok {
		return nil
	}
	if v, exists := m[key]; exists && v != nil {
		return v
	}
	for _, k := range []string{"data", "result", "resp", "response"} {
		if inner, ok := m[k].(map[string]interface{}); ok {
			if v := dig(inner, key); v != nil {
				return v
			}
		}
	}
	return nil
}

func asMap(v interface{}) map[string]interface{} {
	m, _ := v.(map[string]interface{})
	return m
}

func asSlice(v interface{}) []interface{} {
	s, _ := v.([]interface{})
	return s
}

func asString(v interface{}) string {
	switch x := v.(type) {
	case string:
		return x
	case nil:
		return ""
	default:
		return fmt.Sprint(x)
	}
}

// asInt 把可能是字符串/浮点/数字串的值安全地转成 int。
func asInt(v interface{}, fallback int) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return fallback
		}
		return int(x)
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return int(i)
		}
		if f, err := x.Float64(); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return int(f)
		}
		return fallback
	case string:
		if i, err := strconv.Atoi(strings.TrimSpace(x)); err == nil {
			return i
		}
		if f, err := strconv.ParseFloat(strings.TrimSpace(x), 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return int(f)
		}
		return fallback
	case bool:
		if x {
			return 1
		}
		return 0
	default:
		return fallback
	}
}

func asFloat(v interface{}) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	case int:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	default:
		return 0, false
	}
}

// fmtCredit 能转 int 就转，否则原样返回。
func fmtCredit(v interface{}) interface{} {
	switch x := v.(type) {
	case float64:
		if !math.IsNaN(x) && !math.IsInf(x, 0) && x == math.Trunc(x) {
			return int(x)
		}
		return x
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return int(i)
		}
		return x.String()
	case string:
		if i, err := strconv.Atoi(strings.TrimSpace(x)); err == nil {
			return i
		}
		return x
	default:
		return v
	}
}

func firstInt(body interface{}, key string, fallback interface{}) int {
	if v := dig(body, key); v != nil {
		return asInt(v, 0)
	}
	return asInt(fallback, 0)
}

func isTruthy(v interface{}) bool {
	switch x := v.(type) {
	case bool:
		return x
	case float64:
		return x != 0
	case json.Number:
		i, _ := x.Float64()
		return i != 0
	case string:
		return x == "true" || x == "1" || x == "yes" || x == "on"
	case nil:
		return false
	default:
		return true
	}
}

func apiSuccess(code int, body interface{}) bool {
	bc := dig(body, "code")
	if bc == nil {
		return code >= 200 && code < 300
	}
	n, ok := bc.(float64)
	if !ok {
		// json.Number 等
		return code >= 200 && code < 300
	}
	return code >= 200 && code < 300 && n == 0
}

func apiJSONSuccess(code int, body interface{}) bool {
	m := asMap(body)
	if m == nil {
		return false
	}
	if _, raw := m["raw"]; raw {
		return false
	}
	return apiSuccess(code, body)
}

var routeTokenRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func safeRouteToken(v interface{}) bool {
	s, ok := v.(string)
	return ok && routeTokenRE.MatchString(s)
}

// ---------- 文件原子写 ----------

func atomicWrite(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		tmp.Close()
		if !ok {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err = tmp.Write(data); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	_ = os.Chmod(tmpName, perm)
	if err = os.Rename(tmpName, path); err != nil {
		return err
	}
	ok = true
	return nil
}

func writeJSON(w http.ResponseWriter, status int, value interface{}) {
	body, err := json.Marshal(value)
	if err != nil {
		body = []byte(`{"error":"response_encode_failed"}`)
		status = http.StatusInternalServerError
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]interface{}{"error": msg})
}

func readJSONBody(r *http.Request, dst interface{}) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 2<<20))
	return dec.Decode(dst)
}

// ---------- 密码哈希（PBKDF2-HMAC-SHA256，兼容 werkzeug 的 pbkdf2 格式） ----------

func pbkdf2SHA256(password, salt []byte, iter, keyLen int) []byte {
	prf := func(key, msg []byte) []byte {
		mac := hmac.New(sha256.New, key)
		mac.Write(msg)
		return mac.Sum(nil)
	}
	hashLen := sha256.Size
	numBlocks := (keyLen + hashLen - 1) / hashLen
	var out []byte
	var prev []byte
	for i := 1; i <= numBlocks; i++ {
		block := make([]byte, len(salt)+4)
		copy(block, salt)
		binary.BigEndian.PutUint32(block[len(salt):], uint32(i))
		u := prf(password, block)
		t := make([]byte, len(u))
		copy(t, u)
		for j := 1; j < iter; j++ {
			u = prf(password, u)
			for k := range t {
				t[k] ^= u[k]
			}
		}
		out = append(out, t...)
		prev = t
		_ = prev
	}
	if keyLen == 0 {
		return out
	}
	return out[:keyLen]
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		// 极端情况下用时间兜底
		return hex.EncodeToString([]byte(fmt.Sprint(time.Now().UnixNano())))
	}
	return hex.EncodeToString(b)
}

// generatePasswordHash 生成 werkzeug 兼容的 pbkdf2:sha256:ITER$salt$hash。
func generatePasswordHash(password string) string {
	const iter = 600000
	salt := randomHex(16)
	dk := pbkdf2SHA256([]byte(password), []byte(salt), iter, 32)
	return fmt.Sprintf("pbkdf2:sha256:%d$%s$%s", iter, salt, hex.EncodeToString(dk))
}

// checkPasswordHash 校验 pbkdf2 格式；scrypt 格式给出明确提示（需重设密码）。
func checkPasswordHash(hash, password string) bool {
	parts := strings.Split(hash, "$")
	if len(parts) != 3 {
		return false
	}
	method := parts[0]
	salt, saltHex := parts[1], parts[2]
	_ = saltHex
	if strings.HasPrefix(method, "scrypt:") {
		return false
	}
	if !strings.HasPrefix(method, "pbkdf2:") {
		return false
	}
	iter := 600000
	segs := strings.Split(method, ":")
	if len(segs) >= 3 {
		if n, err := strconv.Atoi(segs[2]); err == nil && n > 0 {
			iter = n
		}
	}
	// werkzeug 的 salt 是原始字符串（此处为十六进制文本），直接按字节使用，不做 hex 解码。
	dk := pbkdf2SHA256([]byte(password), []byte(salt), iter, 32)
	got := hex.EncodeToString(dk)
	return hmac.Equal([]byte(got), []byte(parts[2]))
}

// ---------- 会话签名 cookie ----------

func signValue(secret, payload string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(payload))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return payload + "." + sig
}

func verifyValue(secret, token string) (string, bool) {
	idx := strings.LastIndex(token, ".")
	if idx < 0 {
		return "", false
	}
	payload, sig := token[:idx], token[idx+1:]
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(payload))
	want := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(sig), []byte(want)) {
		return "", false
	}
	return payload, true
}

func makeSessionToken(secret string) string {
	payload := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"ok":true,"exp":%d}`, time.Now().Add(7*24*time.Hour).Unix())))
	return signValue(secret, payload)
}

func validSessionToken(secret, token string) bool {
	payload, ok := verifyValue(secret, token)
	if !ok {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return false
	}
	var claims struct {
		OK  bool  `json:"ok"`
		Exp int64 `json:"exp"`
	}
	if json.Unmarshal(raw, &claims) != nil {
		return false
	}
	return claims.OK && time.Now().Unix() < claims.Exp
}
