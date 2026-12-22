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

// 同一 uid 的散落凭据与账号清单合并为一行；重复扫码只更新凭据不新增账号。
func TestUpsertAndAdoptCredentials(t *testing.T) {
	tmp := t.TempDir()
	origAccounts, origAuth, origFile := ACCOUNTS_DIR, AUTH_DIR, CLI_AUTH_FILE
	ACCOUNTS_DIR = filepath.Join(tmp, "accounts")
	AUTH_DIR = filepath.Join(tmp, "auth")
	CLI_AUTH_FILE = filepath.Join(tmp, "xdg", "Tencent-Cloud.coding-copilot.info")
	defer func() { ACCOUNTS_DIR, AUTH_DIR, CLI_AUTH_FILE = origAccounts, origAuth, origFile }()

	writeTestCredential(t, CLI_AUTH_FILE, "uid-12345678")
	imported := filepath.Join(AUTH_DIR, "imported-1.info")
	writeTestCredential(t, imported, "uid-87654321")

	if got := adoptLooseCredentials(); got != 2 {
		t.Fatalf("启动收编应有 2 个账号，实际 %d", got)
	}
	if got := adoptLooseCredentials(); got != 2 {
		t.Fatalf("重复收编不应新增账号，实际 %d", got)
	}
	if _, err := os.Stat(CLI_AUTH_FILE); !os.IsNotExist(err) {
		t.Fatal("收编后散落凭据文件应删除")
	}
	rows := accountRows()
	if len(rows) != 2 {
		t.Fatalf("应有 2 个账号，实际 %d: %+v", len(rows), rows)
	}
	for _, r := range rows {
		if r["credential_exists"] != true {
			t.Fatalf("账号凭据副本应存在: %+v", r)
		}
		if r["days_left"] == nil || asInt(r["days_left"], 0) < 9 {
			t.Fatalf("账号应带剩余天数: %+v", r)
		}
	}

	// 同一 uid 再导入一次：只更新凭据，不新增账号
	raw, _ := os.ReadFile(credentialPath(*findEntryOrFail(t, "uid-12345678")))
	var cred map[string]interface{}
	_ = json.Unmarshal(raw, &cred)
	asMap(cred["auth"])["accessToken"] = "refreshed-token"
	updated, _ := json.Marshal(cred)
	if _, err := upsertCredential(updated, ""); err != nil {
		t.Fatalf("更新凭据失败: %v", err)
	}
	if len(accountRows()) != 2 {
		t.Fatal("更新凭据不应新增账号")
	}
	entry := findEntryOrFail(t, "uid-12345678")
	got, _ := os.ReadFile(credentialPath(*entry))
	if !strings.Contains(string(got), "refreshed-token") {
		t.Fatal("凭据副本未更新")
	}

	// 暂停后不再参与签到；结果仍然保留
	name := entry.Name
	if _, err := accountAction("pause", name, ""); err != nil {
		t.Fatalf("暂停失败: %v", err)
	}
	contexts, warnings, err := credentialPlan("")
	if err != nil || len(contexts) != 1 {
		t.Fatalf("暂停后应只剩 1 个账号，contexts=%d warnings=%v err=%v", len(contexts), warnings, err)
	}
	if !strings.Contains(strings.Join(warnings, ""), name) {
		t.Fatalf("应提示跳过的账号: %v", warnings)
	}
	if _, err := accountAction("resume", name, ""); err != nil {
		t.Fatalf("恢复失败: %v", err)
	}

	// 重新登录扫到另一个 uid：作为新账号加入，不覆盖原账号
	writeTestCredential(t, filepath.Join(tmp, "other.info"), "uid-99999999")
	other, _ := os.ReadFile(filepath.Join(tmp, "other.info"))
	if _, err := upsertCredential(other, name); err != nil {
		t.Fatalf("新账号加入失败: %v", err)
	}
	if len(accountRows()) != 3 {
		t.Fatalf("另一个 uid 应新加账号，实际 %d", len(accountRows()))
	}
	if findEntryOrFail(t, "uid-12345678").Name != name {
		t.Fatal("原账号不应被覆盖")
	}

	// 重命名与清除
	if _, err := accountAction("rename", name, "新名字"); err != nil {
		t.Fatalf("重命名失败: %v", err)
	}
	if findEntryOrFail(t, "uid-12345678").Name != "新名字" {
		t.Fatal("重命名未生效")
	}
	if _, err := accountAction("delete", "新名字", ""); err != nil {
		t.Fatalf("清除失败: %v", err)
	}
	if len(accountRows()) != 2 {
		t.Fatalf("清除后应剩 2 个账号，实际 %d", len(accountRows()))
	}
	if got := adoptLooseCredentials(); got != 2 {
		t.Fatalf("清除后的账号不应被散落凭据复活，实际 %d", got)
	}
}

// 全部账号暂停时签到不应执行，但历史结果保留。
func TestAllPaused(t *testing.T) {
	tmp := t.TempDir()
	origAccounts, origAuth, origFile := ACCOUNTS_DIR, AUTH_DIR, CLI_AUTH_FILE
	ACCOUNTS_DIR = filepath.Join(tmp, "accounts")
	AUTH_DIR = filepath.Join(tmp, "auth")
	CLI_AUTH_FILE = filepath.Join(tmp, "xdg", "Tencent-Cloud.coding-copilot.info")
	defer func() { ACCOUNTS_DIR, AUTH_DIR, CLI_AUTH_FILE = origAccounts, origAuth, origFile }()

	writeTestCredential(t, filepath.Join(AUTH_DIR, "imported-one.info"), "uid-11111111")
	adoptLooseCredentials()
	entry := findEntryOrFail(t, "uid-11111111")
	reg, _ := loadRegistry()
	reg.Accounts[0].LastResult = "ALREADY"
	reg.Accounts[0].LastReport = "昨日已签到"
	reg.Accounts[0].LastRunAt = "2026-12-21T09:00:00+08:00"
	_ = saveRegistry(reg)

	if _, err := accountAction("pause", entry.Name, ""); err != nil {
		t.Fatal(err)
	}
	if hasRunnableAccounts() {
		t.Fatal("全部暂停后定时任务不应继续执行")
	}
	_, _, err := credentialPlan("")
	ae, ok := err.(*accountsError)
	if !ok || ae.Result != "PAUSED" {
		t.Fatalf("应返回 PAUSED，实际 %v", err)
	}
	rows := latestAccountResults()
	if len(rows) != 1 || asString(rows[0]["last_result"]) != "ALREADY" || asString(rows[0]["last_report"]) != "昨日已签到" {
		t.Fatalf("暂停账号的历史结果应保留: %+v", rows)
	}
}

// 日志按账号筛选：多账号执行时每个账号各写一条。
func TestLogAccountFilter(t *testing.T) {
	tmp := t.TempDir()
	origLog := LOG_DIR
	LOG_DIR = filepath.Join(tmp, "logs")
	defer func() { LOG_DIR = origLog }()
	if err := os.MkdirAll(LOG_DIR, 0o700); err != nil {
		t.Fatal(err)
	}
	appendLog(map[string]interface{}{"action": "auto", "account": "Jack", "result": "ALREADY", "report": "a"})
	appendLog(map[string]interface{}{"action": "auto", "account": "Tom", "result": "PENDING", "report": "b"})
	appendLog(map[string]interface{}{"action": "auto", "account": "", "result": "ALL", "report": "c", "summary": true})

	all := readLogsFilter("", "", "", 20)
	if len(all) != 3 {
		t.Fatalf("不过滤应有 3 条，实际 %d", len(all))
	}
	jack := readLogsFilter("", "", "Jack", 20)
	if len(jack) != 1 || asString(jack[0]["result"]) != "ALREADY" {
		t.Fatalf("Jack 筛选异常: %+v", jack)
	}
}

func findEntryOrFail(t *testing.T, uid string) *accountEntry {
	t.Helper()
	reg, err := loadRegistry()
	if err != nil {
		t.Fatal(err)
	}
	entry := findEntry(reg, "", uid)
	if entry == nil {
		t.Fatalf("找不到 uid %s 对应的账号", uid)
	}
	return entry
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
