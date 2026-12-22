package main

import (
	"encoding/json"
	"os"
	"path/filepath"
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
	if got := nextScheduleText(daily, &AppState{}, now); got != "12-22 09:30 每日签到" {
		t.Fatalf("今天的每日签到未到点，期望 12-22 09:30，得到 %s", got)
	}
	done := &AppState{LastDaily: "2026-12-22"}
	if got := nextScheduleText(daily, done, now); got != "12-23 09:30 每日签到" {
		t.Fatalf("今天已签到应顺延到明天，得到 %s", got)
	}

	both := ScheduleConfig{DailyEnabled: true, DailyTime: "00:05", PollEnabled: true, PollIntervalHours: 4}
	pending := &AppState{LastPoll: float64(now.Add(-time.Hour).Unix())}
	if got := nextScheduleText(both, pending, now); got != "12-22 11:00 轮询补签" {
		t.Fatalf("下次应为轮询补签 11:00，得到 %s", got)
	}
	due := &AppState{LastPoll: float64(now.Add(-5 * time.Hour).Unix())}
	if got := nextScheduleText(both, due, now); got != "12-22 08:00 轮询补签" {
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
