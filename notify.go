package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/smtp"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var channelNames = map[string]string{
	"wecom": "企业微信", "email": "邮箱", "serverchan": "Server酱",
	"dingtalk": "钉钉", "bark": "Bark", "telegram": "Telegram", "webhook": "自定义 Webhook",
}

var attentionResults = map[string]bool{
	"ERROR": true, "UNKNOWN": true, "NETWORK": true, "TIMEOUT": true,
	"NO_AUTH": true, "NO_SESSION": true, "AUTH_ERROR": true, "AUTH_REJECTED": true,
	"FORBIDDEN": true, "MISSING": true, "EXPIRED": true,
}

var notifyResultCN = map[string]string{
	"OK": "签到成功", "ALREADY": "今日已签", "PENDING": "今日未签",
	"GROWTH": "成长中心完成", "CLAIMED": "奖励已领", "INACTIVE": "暂无活动",
	"NO_AUTH": "未登录", "AUTH_ERROR": "登录失效", "AUTH_REJECTED": "凭据被拒",
	"NO_SESSION": "未登录（本机没有登录凭据）", "EXPIRED": "登录凭据已过期",
	"FORBIDDEN": "无权限", "TIMEOUT": "执行超时", "NETWORK": "网络异常",
	"ERROR": "执行失败", "UNKNOWN": "结果未知", "MISSING": "凭据缺失",
	"OK_NO_OUTPUT": "执行完成",
}

const alertQuietHours = 12

var notifyHTTPClient = &http.Client{
	Timeout: 12 * time.Second,
	Transport: &http.Transport{
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout: 10 * time.Second,
	},
}

func httpPostJSON(urlStr string, payload interface{}, headers map[string]string, timeout time.Duration) (bool, string) {
	data, err := json.Marshal(payload)
	if err != nil {
		return false, "encode_error"
	}
	req, err := http.NewRequest(http.MethodPost, urlStr, strings.NewReader(string(data)))
	if err != nil {
		return false, "invalid_url"
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("User-Agent", "WorkBuddy-Signin/1.0")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := *notifyHTTPClient
	client.Timeout = timeout
	resp, err := client.Do(req)
	if err != nil {
		return false, err.Error()
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	if resp.StatusCode >= 400 {
		return false, fmt.Sprintf("HTTP %d %s", resp.StatusCode, string(body[:minInt(len(body), 200)]))
	}
	return true, string(body)
}

func compact(s string) string {
	return strings.Join(strings.Fields(s), "")
}

func sendWecom(conf map[string]interface{}, title, content string) (bool, string) {
	webhook := strings.TrimSpace(asString(conf["webhook"]))
	if webhook == "" {
		return false, "未填写 Webhook 地址"
	}
	ok, text := httpPostJSON(webhook, map[string]interface{}{
		"msgtype": "markdown", "markdown": map[string]interface{}{"content": "**" + title + "**\n" + content},
	}, nil, 12*time.Second)
	if ok && strings.Contains(compact(text), `"errcode":0`) {
		return true, "已发送"
	}
	return false, text
}

func sendServerchan(conf map[string]interface{}, title, content string) (bool, string) {
	key := strings.TrimSpace(asString(conf["sendkey"]))
	if key == "" {
		return false, "未填写 SendKey"
	}
	if strings.HasPrefix(strings.ToLower(key), "sctp") {
		rest := key[4:]
		idx := strings.Index(rest, "t")
		if idx <= 0 {
			return false, "SendKey 格式不对，应为 sctp{uid}t{token}"
		}
		uid := rest[:idx]
		target := fmt.Sprintf("https://%s.push.ft07.com/send/%s.send", uid, key)
		ok, text := httpPostJSON(target, map[string]interface{}{"title": title, "desp": content, "tags": "WorkBuddy"}, nil, 12*time.Second)
		if ok && strings.Contains(compact(text), `"code":0`) {
			return true, "已发送"
		}
		return false, text
	}
	target := fmt.Sprintf("https://sctapi.ftqq.com/%s.send", key)
	ok, text := httpPostJSON(target, map[string]interface{}{"title": title, "desp": content}, nil, 12*time.Second)
	if ok && strings.Contains(compact(text), `"code":0`) {
		return true, "已发送"
	}
	return false, text
}

func sendDingtalk(conf map[string]interface{}, title, content string) (bool, string) {
	webhook := strings.TrimSpace(asString(conf["webhook"]))
	if webhook == "" {
		return false, "未填写 Webhook 地址"
	}
	if secret := strings.TrimSpace(asString(conf["secret"])); secret != "" {
		ts := strconv.FormatInt(time.Now().UnixMilli(), 10)
		signRaw := ts + "\n" + secret
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(signRaw))
		sign := url.QueryEscape(base64.StdEncoding.EncodeToString(mac.Sum(nil)))
		if strings.Contains(webhook, "?") {
			webhook += "&"
		} else {
			webhook += "?"
		}
		webhook += "timestamp=" + ts + "&sign=" + sign
	}
	ok, text := httpPostJSON(webhook, map[string]interface{}{
		"msgtype": "text", "text": map[string]interface{}{"content": title + "\n" + content},
	}, nil, 12*time.Second)
	if ok && strings.Contains(compact(text), `"errcode":0`) {
		return true, "已发送"
	}
	return false, text
}

func sendBark(conf map[string]interface{}, title, content string) (bool, string) {
	base := strings.TrimRight(asString(conf["url"]), "/")
	if base == "" {
		base = "https://api.day.app"
	}
	key := strings.TrimSpace(asString(conf["key"]))
	if key == "" {
		return false, "未填写设备 Key"
	}
	ok, text := httpPostJSON(base+"/"+key, map[string]interface{}{
		"title": title, "body": content, "group": "WorkBuddy",
	}, nil, 12*time.Second)
	if ok && strings.Contains(compact(text), `"code":200`) {
		return true, "已发送"
	}
	return false, text
}

func sendTelegram(conf map[string]interface{}, title, content string) (bool, string) {
	token := strings.TrimSpace(asString(conf["token"]))
	chat := strings.TrimSpace(asString(conf["chat_id"]))
	if token == "" || chat == "" {
		return false, "未填写 Token 或 Chat ID"
	}
	ok, text := httpPostJSON("https://api.telegram.org/bot"+token+"/sendMessage", map[string]interface{}{
		"chat_id": chat, "text": title + "\n" + content,
	}, nil, 12*time.Second)
	if ok && strings.Contains(compact(text), `"ok":true`) {
		return true, "已发送"
	}
	return false, text
}

func sendWebhook(conf map[string]interface{}, title, content string) (bool, string) {
	target := strings.TrimSpace(asString(conf["url"]))
	if target == "" {
		return false, "未填写地址"
	}
	return httpPostJSON(target, map[string]interface{}{"title": title, "content": content}, nil, 12*time.Second)
}

func sendEmail(conf map[string]interface{}, title, content string) (bool, string) {
	host := strings.TrimSpace(asString(conf["host"]))
	user := strings.TrimSpace(asString(conf["user"]))
	password := asString(conf["password"])
	to := strings.TrimSpace(asString(conf["to"]))
	if host == "" || to == "" {
		return false, "服务器或收件人未填"
	}
	port := asInt(conf["port"], 465)
	sslOn := true
	if v, ok := conf["ssl"].(bool); ok {
		sslOn = v
	}
	if port == 0 {
		if sslOn {
			port = 465
		} else {
			port = 587
		}
	}
	sender := user
	if sender == "" {
		sender = "workbuddy@localhost"
	}
	subject := fmt.Sprintf("=?utf-8?B?%s?=", base64.StdEncoding.EncodeToString([]byte(title)))
	fromHeader := fmt.Sprintf("=?utf-8?B?%s?= <%s>", base64.StdEncoding.EncodeToString([]byte("WorkBuddy 签到")), sender)
	body := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n%s", fromHeader, to, subject, content)
	recipients := []string{}
	for _, x := range strings.Split(to, ",") {
		if t := strings.TrimSpace(x); t != "" {
			recipients = append(recipients, t)
		}
	}
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	var conn net.Conn
	var err error
	if sslOn {
		conn, err = tls.Dial("tcp", addr, &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host})
	} else {
		conn, err = net.DialTimeout("tcp", addr, 15*time.Second)
	}
	if err != nil {
		return false, fmt.Sprintf("连接失败: %s", err.Error()[:minInt(len(err.Error()), 100)])
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	client, err := smtp.NewClient(conn, host)
	if err != nil {
		return false, err.Error()
	}
	defer client.Close()
	if user != "" && password != "" {
		auth := smtp.PlainAuth("", user, password, host)
		if err := client.Auth(auth); err != nil {
			return false, "认证失败: " + err.Error()[:minInt(len(err.Error()), 100)]
		}
	}
	if err := client.Mail(sender); err != nil {
		return false, err.Error()
	}
	for _, rcpt := range recipients {
		if err := client.Rcpt(rcpt); err != nil {
			return false, err.Error()
		}
	}
	w, err := client.Data()
	if err != nil {
		return false, err.Error()
	}
	_, _ = io.WriteString(w, body)
	_ = w.Close()
	_ = client.Quit()
	return true, "已发送"
}

var senders = map[string]func(map[string]interface{}, string, string) (bool, string){
	"wecom": sendWecom, "serverchan": sendServerchan, "dingtalk": sendDingtalk,
	"bark": sendBark, "telegram": sendTelegram, "webhook": sendWebhook, "email": sendEmail,
}

func maskSecret(value string, keep int) string {
	if value == "" {
		return ""
	}
	if len(value) <= keep {
		return strings.Repeat("*", len(value))
	}
	return strings.Repeat("*", 6) + value[len(value)-keep:]
}

func maskedNotify(cfg *Config) map[string]interface{} {
	n := cfg.Notify
	out := map[string]interface{}{
		"enabled": asBool(n["enabled"]), "push_poll": asBool(n["push_poll"]),
		"push_manual": asBool(n["push_manual"]), "channels": map[string]interface{}{},
	}
	channels := asMap(n["channels"])
	maskedCh := map[string]interface{}{}
	for name, raw := range channels {
		item := map[string]interface{}{}
		for k, v := range asMap(raw) {
			item[k] = v
		}
		for _, secret := range []string{"webhook", "sendkey", "password", "token"} {
			if v, ok := item[secret]; ok && asString(v) != "" {
				item[secret] = maskSecret(asString(v), 4)
			}
		}
		maskedCh[name] = item
	}
	out["channels"] = maskedCh
	return out
}

func asBool(v interface{}) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	return false
}

func buildMessage(action, result string, report string, detail interface{}, attention bool) (string, string) {
	title := "WorkBuddy 签到日报 " + shortDay()
	if attention {
		title = "WorkBuddy 签到异常 " + shortDay()
	}
	cn := result
	if v, ok := notifyResultCN[result]; ok {
		cn = v
	}
	prefix := ""
	if attention {
		prefix = "【需要处理】"
	}
	lines := []string{prefix + "结果：" + cn, "详情：" + report}
	if attention {
		if CONSOLE_URL != "" {
			lines = append(lines, "处理：打开控制台 "+CONSOLE_URL+" 查看「登录与凭据」")
		} else {
			lines = append(lines, "处理：打开控制台「登录与凭据」重新登录")
		}
		lines = append(lines, "说明：凭据未恢复前，定时任务每次都会重试并失败")
	}
	if d := asMap(detail); d != nil {
		bits := []string{}
		if d["remaining_credits"] != nil {
			bits = append(bits, fmt.Sprintf("积分余额 %v", d["remaining_credits"]))
		}
		if d["energy"] != nil {
			bits = append(bits, fmt.Sprintf("能量 %v", d["energy"]))
		}
		if d["streak_days"] != nil {
			bits = append(bits, fmt.Sprintf("连签 %v 天", d["streak_days"]))
		}
		if len(bits) > 0 {
			lines = append(lines, "成长中心："+strings.Join(bits, " / "))
		}
		var titles []string
		for _, p := range asSlice(d["pending_activities"]) {
			if pm := asMap(p); pm != nil {
				titles = append(titles, asString(pm["title"]))
			}
		}
		if len(titles) > 0 {
			lines = append(lines, "待完成活动："+strings.Join(titles, "、"))
		}
	}
	// 凭据剩余天数提醒
	if auth := authSummary(); auth["present"] == true {
		if left, ok := auth["days_left"].(int); ok && left <= 7 {
			lines = append(lines, fmt.Sprintf("注意：登录凭据还剩 %d 天到期，请到控制台重新扫码登录", left))
		}
	}
	lines = append(lines, "时间："+minuteStr())
	return title, strings.Join(lines, "\n")
}

func alertSuppressed(result string) bool {
	st := loadState()
	last := asMap(st.LastAlert)
	if asString(last["result"]) != result {
		return false
	}
	ts, _ := asFloat(last["ts"])
	return time.Now().Unix()-int64(ts) < alertQuietHours*3600
}

func markAlert(result string) {
	st := loadState()
	st.LastAlert = map[string]interface{}{
		"result": result, "ts": float64(time.Now().Unix()), "at": stampStr(),
	}
	saveState(st)
}

func clearAlert() {
	st := loadState()
	if st.LastAlert != nil {
		st.LastAlert = nil
		saveState(st)
	}
}

func dispatchNotify(cfg *Config, trigger, action, result, report string, detail interface{}) []map[string]interface{} {
	n := cfg.Notify
	if !asBool(n["enabled"]) {
		return []map[string]interface{}{}
	}
	attention := attentionResults[result]
	poll := action == "silent-poll" || action == "silent-growth"
	if !attention {
		clearAlert()
	}
	if poll && !asBool(n["push_poll"]) && !attention {
		return []map[string]interface{}{}
	}
	if trigger == "manual" && !asBool(n["push_manual"]) && !attention {
		return []map[string]interface{}{}
	}
	if attention && poll && trigger != "schedule-daily" && alertSuppressed(result) {
		appendLog(map[string]interface{}{
			"action": "notify", "trigger": trigger, "result": "OK",
			"report":    fmt.Sprintf("同类异常 %d 小时内已提醒过，本次跳过", alertQuietHours),
			"exit_code": 0, "detail": map[string]interface{}{"suppressed": result},
		})
		return []map[string]interface{}{}
	}
	title, content := buildMessage(action, result, report, detail, attention)
	out := []map[string]interface{}{}
	channels := asMap(n["channels"])
	for name, sender := range senders {
		conf := asMap(channels[name])
		if conf == nil || !asBool(conf["enabled"]) {
			continue
		}
		ok, msg := sender(conf, title, content)
		out = append(out, map[string]interface{}{
			"channel": name, "name": channelNames[name], "ok": ok, "message": msg,
		})
		reportText := channelNames[name] + "：" + msg
		if !ok {
			reportText = channelNames[name] + "失败：" + msg
		}
		appendLog(map[string]interface{}{
			"action": "notify", "trigger": trigger, "result": map[bool]string{true: "OK", false: "ERROR"}[ok],
			"report": reportText, "exit_code": 0, "detail": map[string]interface{}{"channel": name},
		})
	}
	if attention && len(out) > 0 {
		markAlert(result)
	}
	st := loadState()
	st.LastNotify = map[string]interface{}{
		"ts": stampStr(), "title": title, "attention": attention, "items": out,
	}
	saveState(st)
	return out
}

func testNotify(cfg *Config, only string) map[string]interface{} {
	title := "WorkBuddy 测试推送"
	content := "这是一条测试消息，收到说明通道配置正确。\n时间：" + stampStr()
	results := []map[string]interface{}{}
	channels := asMap(cfg.Notify["channels"])
	for name, sender := range senders {
		if only != "" && name != only {
			continue
		}
		conf := asMap(channels[name])
		if only == "" && (conf == nil || !asBool(conf["enabled"])) {
			continue
		}
		if conf == nil {
			conf = map[string]interface{}{}
		}
		ok, msg := sender(conf, title, content)
		results = append(results, map[string]interface{}{
			"channel": name, "name": channelNames[name], "ok": ok, "message": msg,
		})
	}
	if len(results) == 0 {
		return map[string]interface{}{"ok": false, "message": "没有可用的通道，先启用至少一个并保存", "items": results}
	}
	allOK := true
	for _, r := range results {
		if r["ok"] != true {
			allOK = false
		}
	}
	return map[string]interface{}{"ok": allOK, "items": results}
}
