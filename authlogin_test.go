package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestQRLoginFlow(t *testing.T) {
	tmp := t.TempDir()
	origFile := CLI_AUTH_FILE
	CLI_AUTH_FILE = filepath.Join(tmp, "auth", "Tencent-Cloud.coding-copilot.info")
	defer func() { CLI_AUTH_FILE = origFile }()
	if err := os.MkdirAll(filepath.Dir(CLI_AUTH_FILE), 0o700); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/v2/plugin/auth/state", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("state 接口方法 = %s", r.Method)
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"code": 0, "msg": "OK",
			"data": map[string]interface{}{
				"state": "test-state", "authUrl": "https://example.com/login?state=test-state",
			},
		})
	})
	mux.HandleFunc("/v2/plugin/auth/token", func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("state"); got != "test-state" {
			t.Errorf("token state = %s", got)
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"code": 0, "msg": "OK",
			"data": map[string]interface{}{
				"accessToken": "test-access", "refreshToken": "test-refresh",
				"expiresIn": 3600, "domain": "",
			},
		})
	})
	mux.HandleFunc("/v2/plugin/login/account", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer test-access" {
			t.Errorf("account Authorization = %s", got)
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"code": 0, "msg": "OK",
			"data": map[string]interface{}{
				"uid": "12345678", "enterpriseId": "", "nickname": "测试账号",
			},
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	origBase := pluginBaseURL
	pluginBaseURL = srv.URL
	defer func() { pluginBaseURL = origBase }()

	session, err := startQRLogin()
	if err != nil {
		t.Fatalf("startQRLogin: %v", err)
	}
	if session.Status != "waiting" || session.State != "test-state" {
		t.Fatalf("会话状态异常: %+v", session)
	}
	if !strings.Contains(session.QR, "<svg") {
		t.Fatal("二维码 SVG 为空")
	}
	if !pollQRLogin(session) || session.Status != "success" {
		t.Fatalf("轮询未成功: status=%s message=%s", session.Status, session.Message)
	}
	raw, err := os.ReadFile(CLI_AUTH_FILE)
	if err != nil {
		t.Fatalf("凭据未写入: %v", err)
	}
	var cred map[string]interface{}
	if err := json.Unmarshal(raw, &cred); err != nil {
		t.Fatalf("凭据不是合法 JSON: %v", err)
	}
	if got := asString(asMap(cred["account"])["uid"]); got != "12345678" {
		t.Fatalf("uid = %s", got)
	}
	if got := asString(asMap(cred["auth"])["accessToken"]); got != "test-access" {
		t.Fatalf("accessToken = %s", got)
	}
	expires, ok := asFloat(asMap(cred["auth"])["expiresAt"])
	if !ok || expires < float64(time.Now().Add(50*time.Minute).UnixMilli()) {
		t.Fatalf("expiresAt 异常: %v", asMap(cred["auth"])["expiresAt"])
	}
}
