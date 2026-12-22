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

// 页面里的版本占位符必须被替换，静态资源要带版本号，品牌文案按要求显示。
func TestIndexPageVersion(t *testing.T) {
	srv := httptest.NewServer(newServer().routes())
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body := make([]byte, 0, 64<<10)
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		body = append(body, buf[:n]...)
		if err != nil {
			break
		}
	}
	page := string(body)
	if strings.Contains(page, "__APP_VERSION__") {
		t.Fatal("页面仍残留版本占位符")
	}
	for _, want := range []string{
		"/static/app.js?v=" + APP_VERSION,
		"/static/style.css?v=" + APP_VERSION,
		"WorkBuddy signin",
		`class="brand-version">v` + APP_VERSION + `<`,
		`href="https://github.com/Becase/workbuddy-signin-go"`,
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("页面缺少 %q", want)
		}
	}
	if strings.Contains(page, "WorkBuddy on NAS") {
		t.Fatal("旧品牌文案仍在")
	}
}

func writeTestCredential(t *testing.T, path, uid string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	cred := map[string]interface{}{
		"account": map[string]interface{}{"uid": uid, "enterpriseId": "", "nickname": "测试"},
		"auth": map[string]interface{}{
			"accessToken": "fake-token-" + uid, "refreshToken": "fake-refresh",
			"expiresAt": time.Now().Add(10 * 24 * time.Hour).UnixMilli(), "domain": "",
		},
	}
	data, _ := json.Marshal(cred)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// 全部凭据清单：已绑定账号 + 当前登录态文件都要列出，并标出二者是同一身份。
func TestCredentialInventory(t *testing.T) {
	tmp := t.TempDir()
	origAccounts, origAuth, origFile := ACCOUNTS_DIR, AUTH_DIR, CLI_AUTH_FILE
	ACCOUNTS_DIR = filepath.Join(tmp, "accounts")
	AUTH_DIR = filepath.Join(tmp, "auth")
	CLI_AUTH_FILE = filepath.Join(tmp, "xdg", "Tencent-Cloud.coding-copilot.info")
	defer func() { ACCOUNTS_DIR, AUTH_DIR, CLI_AUTH_FILE = origAccounts, origAuth, origFile }()

	source := filepath.Join(tmp, "source.info")
	writeTestCredential(t, source, "uid-12345678")
	if _, err := bindAccount("work", source, false); err != nil {
		t.Fatalf("绑定失败: %v", err)
	}
	// 扫码登录写入的当前登录态，与已绑定账号是同一个 uid
	writeTestCredential(t, CLI_AUTH_FILE, "uid-12345678")
	// 另外导入的一份凭据，尚未绑定
	imported := filepath.Join(AUTH_DIR, "imported-1.info")
	writeTestCredential(t, imported, "uid-87654321")

	rows := credentialInventory()
	if len(rows) != 3 {
		t.Fatalf("应有 3 行，实际 %d: %+v", len(rows), rows)
	}
	var fileRow, importedRow, acctRow map[string]interface{}
	for _, r := range rows {
		switch {
		case r["kind"] == "file" && asString(r["source"]) == "当前登录态":
			fileRow = r
		case r["kind"] == "file":
			importedRow = r
		default:
			acctRow = r
		}
	}
	if fileRow == nil || !strings.Contains(asString(fileRow["status"]), "已绑定为「work」") {
		t.Fatalf("当前登录态行异常: %+v", fileRow)
	}
	if fileRow["days_left"] == nil || asInt(fileRow["days_left"], 0) < 9 {
		t.Fatalf("当前登录态应带剩余天数: %+v", fileRow)
	}
	if importedRow == nil || asString(importedRow["source"]) != "导入" || !strings.Contains(asString(importedRow["status"]), "未绑定") {
		t.Fatalf("导入凭据行异常: %+v", importedRow)
	}
	if acctRow == nil || asString(acctRow["status"]) != "当前账号，参与签到" || acctRow["credential_exists"] != true {
		t.Fatalf("已绑定账号行异常: %+v", acctRow)
	}
}

// 多个账号一批同时执行后，按账号清单顺序汇总；这里用缺失的凭据路径避免真实网络请求。
func TestRunContextsBatch(t *testing.T) {
	contexts := []credContext{{Label: "a", Path: ""}, {Label: "b", Path: ""}}
	out := runContextsBatch("status", contexts, []string{"提示"})
	if asString(out.Out["result"]) != "ALL" || asInt(out.Out["total"], 0) != 2 || out.Code != 1 {
		t.Fatalf("批量结果异常: %+v", out)
	}
	rows := asSlice(out.Out["accounts"])
	if len(rows) != 2 {
		t.Fatalf("应有 2 行账号结果，实际 %d", len(rows))
	}
	if asString(asMap(rows[0])["account"]) != "a" || asString(asMap(rows[1])["account"]) != "b" {
		t.Fatalf("账号顺序异常: %+v", rows)
	}
	if warnings, ok := out.Out["account_warnings"].([]string); !ok || len(warnings) != 1 {
		t.Fatalf("应保留账号提示: %+v", out.Out)
	}

	single := runContextsBatch("status", []credContext{{Label: "only", Path: ""}}, nil)
	if asString(single.Out["result"]) != "MISSING" {
		t.Fatalf("单账号应保持原结果结构: %+v", single)
	}
}
