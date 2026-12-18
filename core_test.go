package main

import (
	"encoding/json"
	"testing"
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
