package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestDig(t *testing.T) {
	body := map[string]interface{}{
		"code": float64(0),
		"data": map[string]interface{}{
			"today_checked_in": true,
			"streak_days":      float64(58),
		},
	}
	if dig(body, "today_checked_in") != true {
		t.Fatal("dig 未能穿透 data 包裹层")
	}
	if got := asInt(dig(body, "streak_days"), 0); got != 58 {
		t.Fatalf("streak_days 期望 58，得到 %d", got)
	}
	if dig(body, "missing") != nil {
		t.Fatal("不存在的字段应返回 nil")
	}
}

func TestAsInt(t *testing.T) {
	cases := []struct {
		in   interface{}
		want int
	}{
		{float64(100), 100},
		{"42", 42},
		{"3.9", 3},
		{json.Number("7"), 7},
		{nil, 0},
		{"abc", 0},
	}
	for _, c := range cases {
		if got := asInt(c.in, 0); got != c.want {
			t.Errorf("asInt(%v) = %d, 期望 %d", c.in, got, c.want)
		}
	}
}

func TestPasswordHash(t *testing.T) {
	h := generatePasswordHash("test123456")
	if !checkPasswordHash(h, "test123456") {
		t.Fatal("正确密码应校验通过")
	}
	if checkPasswordHash(h, "wrongpass") {
		t.Fatal("错误密码应校验失败")
	}
}

func TestSessionToken(t *testing.T) {
	secret := "test-secret-key"
	token := makeSessionToken(secret)
	if !validSessionToken(secret, token) {
		t.Fatal("合法会话应校验通过")
	}
	if validSessionToken("other-secret", token) {
		t.Fatal("错误密钥不应校验通过")
	}
	if validSessionToken(secret, "garbage") {
		t.Fatal("垃圾 token 不应校验通过")
	}
}

func TestAuthSummaryNoCredential(t *testing.T) {
	// 在没有凭据时，present 应为 false 且结构完整
	info := authSummary()
	if _, ok := info["present"]; !ok {
		t.Fatal("authSummary 缺少 present 字段")
	}
}

func TestIsAlreadyCheckedIn(t *testing.T) {
	if !isAlreadyCheckedIn(200, map[string]interface{}{"msg": "今天已签到，请明天再来"}) {
		t.Fatal("应识别已签到文案")
	}
	if !isAlreadyCheckedIn(400, map[string]interface{}{"code": float64(10001), "msg": "您今日已签到过"}) {
		t.Fatal("应识别 HTTP 400 的已签到")
	}
	if isAlreadyCheckedIn(200, map[string]interface{}{"credit": float64(100)}) {
		t.Fatal("领取成功不应误判为已签到")
	}
}

func TestMakeUpCandidates(t *testing.T) {
	streak := map[string]interface{}{
		"launch_date": "2026-06-17",
		"streak": map[string]interface{}{
			"makeup_dates": []interface{}{},
		},
	}
	heatmap := map[string]interface{}{
		"today": map[string]interface{}{"date": "2026-12-18"},
		"cells": []interface{}{
			map[string]interface{}{"date": "2026-12-10", "score": float64(0)},
			map[string]interface{}{"date": "2026-12-11", "score": float64(1)},
			map[string]interface{}{"date": "2026-12-12", "score": float64(0)},
		},
	}
	dates, err := makeUpCandidates(streak, heatmap)
	if err != nil {
		t.Fatalf("makeUpCandidates 出错: %v", err)
	}
	// 最近的断点优先，应为 12-12 在 12-10 之前
	if len(dates) != 2 || dates[0] != "2026-12-12" || dates[1] != "2026-12-10" {
		t.Fatalf("补登候选日期不符预期: %v", dates)
	}
}

func TestParseHHMM(t *testing.T) {
	if h, m, ok := parseHHMM("00:05"); !ok || h != 0 || m != 5 {
		t.Fatalf("解析 00:05 失败: %d:%d %v", h, m, ok)
	}
	if _, _, ok := parseHHMM("25:00"); ok {
		t.Fatal("非法时间应解析失败")
	}
}

func TestNextScheduleText(t *testing.T) {
	cst := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 22, 8, 0, 0, 0, cst)

	if got := nextScheduleText(ScheduleConfig{}, &AppState{}, now); got != "未启用" {
		t.Fatalf("全部停用时期望「未启用」，得到 %s", got)
	}

	daily := ScheduleConfig{DailyEnabled: true, DailyTime: "09:30"}
	if got := nextScheduleText(daily, &AppState{}, now); got != "2026-12-22 09:30:00 每日签到" {
		t.Fatalf("今天的每日签到未到点，期望 2026-12-22 09:30:00，得到 %s", got)
	}
	done := &AppState{LastDaily: "2026-12-22"}
	if got := nextScheduleText(daily, done, now); got != "2026-12-23 09:30:00 每日签到" {
		t.Fatalf("今天已签到应顺延到明天，得到 %s", got)
	}

	both := ScheduleConfig{DailyEnabled: true, DailyTime: "00:05", PollEnabled: true, PollIntervalHours: 4}
	pending := &AppState{LastPoll: float64(now.Add(-time.Hour).Unix())}
	if got := nextScheduleText(both, pending, now); got != "2026-12-22 11:00:00 轮询补签" {
		t.Fatalf("下次应为轮询补签 11:00:00，得到 %s", got)
	}
	due := &AppState{LastPoll: float64(now.Add(-5 * time.Hour).Unix())}
	if got := nextScheduleText(both, due, now); got != "2026-12-22 08:00:00 轮询补签" {
		t.Fatalf("轮询已到点应显示当前时间，得到 %s", got)
	}
}

func TestLatestGrowthByAccount(t *testing.T) {
	tmp := t.TempDir()
	origLog := LOG_DIR
	LOG_DIR = filepath.Join(tmp, "logs")
	defer func() { LOG_DIR = origLog }()
	if err := os.MkdirAll(LOG_DIR, 0o700); err != nil {
		t.Fatal(err)
	}

	appendLog(map[string]interface{}{"action": "auto", "account": "Sara", "result": "OK",
		"detail": map[string]interface{}{"energy": 10, "growth": "能量 10，余额 100 积分"}})
	appendLog(map[string]interface{}{"action": "auto", "account": "Tom", "result": "OK",
		"detail": map[string]interface{}{"energy": 20,
			"pending_activities": []interface{}{map[string]interface{}{"title": "看视频", "reward_credit": 5}}}})
	appendLog(map[string]interface{}{"action": "auto", "account": "Sara", "result": "OK",
		"detail": map[string]interface{}{"energy": 12}})
	appendLog(map[string]interface{}{"action": "auto", "account": "", "result": "ALL", "summary": true,
		"detail": map[string]interface{}{"energy": 99}})

	rows := latestGrowthByAccount()
	if len(rows) != 2 {
		t.Fatalf("期望两个账号各一条，实际 %d: %+v", len(rows), rows)
	}
	if asString(rows[0]["account"]) != "Sara" || asInt(rows[0]["energy"], 0) != 12 {
		t.Fatalf("Sara 应取最新一条（energy=12），得到 %+v", rows[0])
	}
	if asString(rows[1]["account"]) != "Tom" {
		t.Fatalf("第二个账号应为 Tom，得到 %+v", rows[1])
	}
	tasks := asSlice(rows[1]["pending_activities"])
	if len(tasks) != 1 || asString(asMap(tasks[0])["title"]) != "看视频" {
		t.Fatalf("Tom 的待完成活动解析异常: %+v", tasks)
	}
}

func TestLogMaxLinesAndCreditExpireDays(t *testing.T) {
	tmp := t.TempDir()
	origCfg, origLog := CONFIG_PATH, LOG_DIR
	CONFIG_PATH = filepath.Join(tmp, "config.json")
	LOG_DIR = filepath.Join(tmp, "logs")
	defer func() { CONFIG_PATH, LOG_DIR = origCfg, origLog }()
	if err := os.MkdirAll(LOG_DIR, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := defaultConfig()
	cfg.Env["WORKBUDDY_LOG_MAX_LINES"] = "3"
	saveConfig(cfg)

	for i := 1; i <= 5; i++ {
		appendLog(map[string]interface{}{"report": fmt.Sprintf("line-%d", i)})
	}
	items := readLogs("", "", 0)
	if len(items) != 3 || asString(items[0]["report"]) != "line-5" || asString(items[2]["report"]) != "line-3" {
		t.Fatalf("上限 3 应保留最近 3 条，得到 %+v", items)
	}

	cfg.Env["WORKBUDDY_LOG_MAX_LINES"] = "0"
	saveConfig(cfg)
	for i := 6; i <= 9; i++ {
		appendLog(map[string]interface{}{"report": fmt.Sprintf("line-%d", i)})
	}
	if got := len(readLogs("", "", 0)); got != 7 {
		t.Fatalf("上限 0 应不限制，期望 7 条，得到 %d", got)
	}

	if got := creditExpireDays(); got != 7 {
		t.Fatalf("默认提醒天数应为 7，得到 %d", got)
	}
	cfg.Env["WORKBUDDY_CREDIT_EXPIRE_DAYS"] = "0"
	saveConfig(cfg)
	if got := creditExpireDays(); got != 0 {
		t.Fatalf("配置为 0 应关闭提醒，得到 %d", got)
	}
	cfg.Env["WORKBUDDY_CREDIT_EXPIRE_DAYS"] = "14"
	saveConfig(cfg)
	if got := creditExpireDays(); got != 14 {
		t.Fatalf("配置为 14 应返回 14，得到 %d", got)
	}
}

func TestDisplayTimezone(t *testing.T) {
	tmp := t.TempDir()
	origCfg := CONFIG_PATH
	CONFIG_PATH = filepath.Join(tmp, "config.json")
	defer func() { CONFIG_PATH = origCfg }()

	cfg := defaultConfig()
	saveConfig(cfg)
	if got := displayTimezone(); got != "Asia/Shanghai" {
		t.Fatalf("默认时区应为 Asia/Shanghai，得到 %s", got)
	}
	cfg.Env["WORKBUDDY_TIMEZONE"] = "America/New_York"
	saveConfig(cfg)
	loc := displayLocation()
	if loc.String() != "America/New_York" {
		t.Fatalf("设置时区应生效，得到 %s", loc.String())
	}
	// 2026-12-25 00:30 +08:00 = 2026-12-24 11:30 -05:00
	moment := time.Date(2026, 12, 25, 0, 30, 0, 0, time.FixedZone("CST", 8*3600))
	if got := moment.In(loc).Format("2006-01-02 15:04"); got != "2026-12-24 11:30" {
		t.Fatalf("时区换算错误，得到 %s", got)
	}
	cfg.Env["WORKBUDDY_TIMEZONE"] = "Invalid/Zone"
	saveConfig(cfg)
	if got := displayTimezone(); got != "CST" {
		t.Fatalf("无效时区应回退到 CST(+08:00)，得到 %s", got)
	}
}

func TestFetchExpiringCredits(t *testing.T) {
	now := localNow()
	in3 := now.AddDate(0, 0, 3)
	in40 := now.AddDate(0, 0, 40)
	expired := now.AddDate(0, 0, -1)
	ts := func(tm time.Time) string { return strconv.FormatInt(tm.UnixMilli(), 10) }

	mux := http.NewServeMux()
	mux.HandleFunc("/billing/meter/get-user-resource-paid-packages", func(w http.ResponseWriter, r *http.Request) {
		var req map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if len(asSlice(req["PackageCodes"])) == 0 || req["OnlyValidPeriod"] != true {
			t.Errorf("付费积分包请求缺少 PackageCodes / OnlyValidPeriod: %+v", req)
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"code": 0, "data": map[string]interface{}{
				"Accounts": []interface{}{
					map[string]interface{}{"CapacityRemainPrecise": 300, "DeductionEndTime": ts(in3)},
					map[string]interface{}{"CapacityRemainPrecise": 9, "DeductionEndTime": ts(in3.Add(2 * time.Hour))},
					map[string]interface{}{"CapacityRemainPrecise": 1500, "DeductionEndTime": ts(in40)},
					map[string]interface{}{"CapacityRemainPrecise": 50, "DeductionEndTime": ts(expired)},
					map[string]interface{}{"CapacityRemainPrecise": 999, "CapacityType": 4, "DeductionEndTime": ts(in3)},
				},
			},
		})
	})
	mux.HandleFunc("/billing/meter/get-user-resource-free-packages", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"code": 0, "data": map[string]interface{}{
				"Accounts": []interface{}{
					map[string]interface{}{"CapacitySizePrecise": 20, "CapacityUsedPrecise": 5, "ExpiredTime": ts(in3.Add(4 * time.Hour))},
				},
			},
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	b := &budget{started: time.Now(), seconds: 60}
	total, until, items, ok := fetchExpiringCredits(b, map[string]string{}, srv.URL, 7)
	wantUntil := in3.Format("2006-01-02 15:04")
	if !ok || total != 324 || until != wantUntil || len(items) != 3 {
		t.Fatalf("期望 324、最早 %s、3 笔明细，得到 total=%v until=%s items=%+v ok=%v", wantUntil, total, until, items, ok)
	}
	firstCredits, _ := asFloat(items[0]["credits"])
	if firstCredits != 300 || asString(items[0]["expire"]) != wantUntil {
		t.Fatalf("明细应按到期时间升序且首笔为 300，得到 %+v", items[0])
	}
	if _, _, _, ok := fetchExpiringCredits(b, map[string]string{}, srv.URL, 0); ok {
		t.Fatal("天数为 0 应关闭统计")
	}
}

func TestValidSession(t *testing.T) {
	good := map[string]interface{}{
		"auth": map[string]interface{}{
			"accessToken": "abc123.def456",
			"domain":      "copilot.tencent.com",
		},
		"account": map[string]interface{}{"uid": "user-1"},
	}
	if err := validateSession(good); err != nil {
		t.Fatalf("合法会话应通过: %v", err)
	}
	bad := map[string]interface{}{
		"auth":    map[string]interface{}{"accessToken": ""},
		"account": map[string]interface{}{},
	}
	if err := validateSession(bad); err == nil {
		t.Fatal("缺少 token 的会话应被拒绝")
	}
}
