package main

// 容器内扫码登录：直接走 Copilot / WorkBuddy 的插件授权协议，
// 不依赖 Node.js、CodeBuddy CLI 或任何外部 Go 依赖。

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	pluginTokenPath = "/v2/plugin/auth/token"
	pluginAccount   = "/v2/plugin/login/account"

	qrLoginTTL     = 5 * time.Minute
	qrPollInterval = time.Second
)

// 用变量便于单元测试注入 mock 服务。
var pluginBaseURL = "https://copilot.tencent.com"

func pluginStateURL() string {
	return pluginBaseURL + "/v2/plugin/auth/state?platform=CLI"
}

var qrLoginHTTPClient = &http.Client{
	Timeout: 15 * time.Second,
	Transport: &http.Transport{
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
		MaxIdleConns:        8,
		IdleConnTimeout:     60 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
	},
}

func pluginRequestHeaders() map[string]string {
	return map[string]string{
		"Accept":            "application/json, text/plain, */*",
		"Content-Type":      "application/json",
		"X-Requested-With":  "XMLHttpRequest",
		"User-Agent":        "CLI/2.63.2 CodeBuddy/2.63.2",
		"Origin":            "https://www.codebuddy.cn",
		"Referer":           "https://www.codebuddy.cn/",
		"X-Client-Platform": "CLI",
	}
}

// pluginJSON 调用腾讯插件协议接口，返回统一信封。
func pluginJSON(method, urlStr, token string, payload interface{}) (map[string]interface{}, error) {
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, urlStr, body)
	if err != nil {
		return nil, err
	}
	for k, v := range pluginRequestHeaders() {
		req.Header.Set(k, v)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := qrLoginHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw))[:minInt(len(strings.TrimSpace(string(raw))), 160)])
	}
	var env map[string]interface{}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&env); err != nil {
		return nil, fmt.Errorf("响应不是合法 JSON: %w", err)
	}
	return env, nil
}

// qrLoginSession 一次扫码登录会话。
type qrLoginSession struct {
	mu         sync.Mutex
	ID         string
	State      string
	AuthURL    string
	QR         string
	Status     string
	Message    string
	Started    time.Time
	ExpiresAt  time.Time
	LastPoll   time.Time
	AccountUID string
	Target     string // 重新登录时指定的账号名；为空表示新建/按 uid 自动匹配
}

func (s *qrLoginSession) snapshot(includeQR bool) map[string]interface{} {
	out := map[string]interface{}{
		"id": s.ID, "status": s.Status, "message": s.Message,
		"url": s.AuthURL, "uid": s.AccountUID,
		"started": s.Started.Unix(), "expires_at": s.ExpiresAt.Unix(),
	}
	if includeQR {
		out["qr"] = s.QR
	}
	return out
}

// startQRLogin 向腾讯申请 state + authUrl，并生成二维码 SVG。
func startQRLogin(target string) (*qrLoginSession, error) {
	env, err := pluginJSON(http.MethodPost, pluginStateURL(), "", map[string]interface{}{})
	if err != nil {
		return nil, fmt.Errorf("获取授权链接失败：%w", err)
	}
	if code := asInt(env["code"], -1); code != 0 {
		return nil, fmt.Errorf("获取授权链接失败（code=%d）：%s", code, asString(env["msg"]))
	}
	data := asMap(env["data"])
	state := strings.TrimSpace(asString(data["state"]))
	authURL := strings.TrimSpace(asString(data["authUrl"]))
	if state == "" || authURL == "" {
		return nil, fmt.Errorf("授权响应缺少 state / authUrl")
	}
	qr, err := encodeQR([]byte(authURL))
	if err != nil {
		return nil, fmt.Errorf("生成二维码失败：%w", err)
	}
	now := time.Now()
	s := &qrLoginSession{
		ID:        randomHex(8),
		State:     state,
		AuthURL:   authURL,
		QR:        qrToSVG(qr, 6),
		Target:    strings.TrimSpace(target),
		Status:    "waiting",
		Message:   "请用 WorkBuddy / 腾讯 Copilot 扫码授权，链接 5 分钟内有效",
		Started:   now,
		ExpiresAt: now.Add(qrLoginTTL),
	}
	return s, nil
}

// pollQRLogin 轮询授权结果。返回是否发生了终态变化。
func pollQRLogin(s *qrLoginSession) bool {
	if s.Status != "waiting" {
		return false
	}
	if time.Now().After(s.ExpiresAt) {
		s.Status = "expired"
		s.Message = "二维码已过期，请重新发起登录"
		return true
	}
	s.LastPoll = time.Now()

	tokenURL := pluginBaseURL + pluginTokenPath + "?state=" + url.QueryEscape(s.State)
	env, err := pluginJSON(http.MethodGet, tokenURL, "", nil)
	if err != nil {
		s.Message = "等待扫码：" + err.Error()
		return false
	}
	if code := asInt(env["code"], -1); code != 0 {
		msg := asString(env["msg"])
		if msg == "" {
			msg = "等待扫码或确认"
		}
		s.Message = fmt.Sprintf("等待扫码（code=%d）：%s", code, msg)
		return false
	}
	data := asMap(env["data"])
	accessToken := strings.TrimSpace(asString(data["accessToken"]))
	refreshToken := strings.TrimSpace(asString(data["refreshToken"]))
	if accessToken == "" {
		s.Message = "授权返回缺少 accessToken，请重新扫码"
		return false
	}
	expiresIn := asInt(data["expiresIn"], 3600)
	if expiresIn <= 0 {
		expiresIn = 3600
	}

	accountURL := pluginBaseURL + pluginAccount + "?state=" + url.QueryEscape(s.State)
	acctEnv, err := pluginJSON(http.MethodGet, accountURL, accessToken, nil)
	if err != nil {
		s.Message = "获取账号信息失败：" + err.Error()
		return false
	}
	if code := asInt(acctEnv["code"], -1); code != 0 {
		s.Message = fmt.Sprintf("获取账号信息失败（code=%d）：%s", code, asString(acctEnv["msg"]))
		return false
	}
	acct := asMap(acctEnv["data"])
	uid := strings.TrimSpace(asString(acct["uid"]))
	if uid == "" {
		s.Message = "账号信息缺少 uid，请重新扫码"
		return false
	}

	cred := map[string]interface{}{
		"account": map[string]interface{}{
			"uid":          uid,
			"enterpriseId": asString(acct["enterpriseId"]),
			"nickname":     asString(acct["nickname"]),
		},
		"auth": map[string]interface{}{
			"accessToken":  accessToken,
			"refreshToken": refreshToken,
			"expiresAt":    time.Now().Add(time.Duration(expiresIn) * time.Second).UnixMilli(),
			"domain":       asString(data["domain"]),
		},
	}
	payload, _ := json.MarshalIndent(cred, "", "  ")
	result, err := upsertCredential(append(payload, '\n'), s.Target)
	if err != nil {
		s.Message = "凭据保存失败：" + err.Error()
		s.Status = "error"
		return true
	}
	s.Status = "success"
	s.AccountUID = uidHint(uid)
	s.Message = asString(result["report"])
	return true
}
