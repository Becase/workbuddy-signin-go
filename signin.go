package main

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	defaultEndpoint = "https://copilot.tencent.com"
	aiEndpoint      = "https://www.workbuddy.ai"
	aiDomain        = "www.workbuddy.ai"

	codeNoNetwork = -1
	codeBudgetOut = -2

	requestTimeout = 30 * time.Second

	defaultBudget = 420.0
	maxBudget     = 540.0
	pollBudget    = 180.0
	pollMaxBudget = 240.0
)

var networkRetryDelays = []float64{5, 15, 30, 60, 90}
var serverRetryDelays = []float64{3, 10}

var (
	miniprogramHeaders = map[string]string{"X-Client-Platform": "miniprogram"}
	redeemRewards      = map[string]string{
		"7d":  "+2 能量 +1 补登卡 +1 次抽奖",
		"14d": "+50 积分 +3 能量 +1 补登卡 +1 次抽奖",
		"28d": "+150 积分 +5 能量 +1 补登卡 +1 次抽奖",
	}
	redeemTiers = []struct {
		Tier, StatusKey, Label string
		Days                   int
	}{
		{"7d", "starter", "入门", 7},
		{"14d", "advanced", "进阶", 14},
		{"28d", "legendary", "巅峰", 28},
	}
)

// ---------- 凭据查找与会话校验 ----------

func findAuthFile() (string, []string) {
	if override := strings.TrimSpace(os.Getenv("WORKBUDDY_AUTH_FILE")); override != "" {
		if _, err := os.Stat(override); err == nil {
			return override, []string{override}
		}
		return "", []string{override}
	}
	legacyDir := filepathJoin(DATA_DIR, ".local", "share", "CodeBuddyExtension", "Data", "Public", "auth")
	candidates := []string{
		CLI_AUTH_FILE,
		filepathJoin(legacyDir, "Tencent-Cloud.coding-copilot.info"),
	}
	// 手工导入与 CLI 登录写出的凭据
	for _, p := range listInfoFiles(legacyDir) {
		candidates = append(candidates, p)
	}
	// 手工导入与 CLI 登录写出的凭据。文件名带时间戳，倒序取最新的那份作为“当前登录态”，
	// 这样连续导入两个账号再分别绑定时，第二次绑定拿到的是刚导入的账号。
	imported := listInfoFiles(AUTH_DIR)
	for i := len(imported) - 1; i >= 0; i-- {
		candidates = append(candidates, imported[i])
	}
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c, candidates
		}
	}
	if cfg := loadConfig(); cfg != nil {
		if override := strings.TrimSpace(cfg.Env["WORKBUDDY_AUTH_FILE"]); override != "" {
			if st, err := os.Stat(override); err == nil && !st.IsDir() {
				return override, candidates
			}
		}
	}
	return "", candidates
}

func listInfoFiles(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".info") {
			out = append(out, filepathJoin(dir, e.Name()))
		}
	}
	sort.Strings(out)
	return out
}

func filepathJoin(parts ...string) string {
	return strings.Join(parts, string(os.PathSeparator))
}

type authError struct {
	Reason string
	Result string
	Msg    string
}

func (e *authError) Error() string { return e.Msg }

func newAuthError(reason, result, msg string) *authError {
	return &authError{Reason: reason, Result: result, Msg: msg}
}

func authFailure(code int) (int, map[string]interface{}) {
	if code == 401 {
		return 1, map[string]interface{}{
			"result": "AUTH_REJECTED", "http": code, "needs_attention": true,
			"report": "服务端拒绝认证（HTTP 401），请检查客户端登录状态、凭据对应的服务地址及脚本版本",
		}
	}
	return 1, map[string]interface{}{
		"result": "FORBIDDEN", "http": code, "needs_attention": true,
		"report": "服务端拒绝此操作（HTTP 403），请检查账号权限或活动条件；不能据此判断登录过期",
	}
}

var tokenRE = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`)
var printableRE = regexp.MustCompile(`^[\x21-\x7e]+$`)

// validPrintable 校验可打印 ASCII 字符串，长度上限 2048（Go 正则不支持 {1,2048} 这种大计数）。
func validPrintable(v string) bool {
	return v != "" && len(v) <= 2048 && printableRE.MatchString(v)
}

func validToken(token interface{}) bool {
	s, ok := token.(string)
	return ok && len(s) > 0 && len(s) <= 32768 && tokenRE.MatchString(s)
}

func sessionEdition(session map[string]interface{}) string {
	auth := asMap(session["auth"])
	if auth == nil {
		return "cn"
	}
	if strings.EqualFold(asString(auth["domain"]), aiDomain) {
		return "ai"
	}
	if ep := asString(auth["endpoint"]); ep != "" {
		if u, err := url.Parse(ep); err == nil && strings.EqualFold(u.Hostname(), aiDomain) {
			return "ai"
		}
	}
	return "cn"
}

func sessionEndpoint(session map[string]interface{}) string {
	auth := asMap(session["auth"])
	def := defaultEndpoint
	if sessionEdition(session) == "ai" {
		def = aiEndpoint
	}
	ep := asString(auth["endpoint"])
	if ep == "" {
		ep = def
	}
	return strings.TrimRight(ep, "/")
}

// tokenKind: "plaintext" 或 "encrypted"
func tokenKind(value interface{}) (string, error) {
	if s, ok := value.(string); ok {
		if !validToken(s) {
			return "", newAuthError("INVALID_FORMAT", "AUTH_ERROR", "凭据格式无效")
		}
		return "plaintext", nil
	}
	m := asMap(value)
	if m == nil {
		return "", newAuthError("INVALID_FORMAT", "AUTH_ERROR", "凭据格式无效")
	}
	if len(m) != 2 || asInt(m["$wbEncrypted"], 0) != 1 {
		return "", newAuthError("UNSUPPORTED_ENVELOPE", "AUTH_ERROR", "不支持加密凭据格式，请重新登录并导入明文凭据")
	}
	return "encrypted", nil
}

func validateSession(session map[string]interface{}) error {
	if session == nil {
		return newAuthError("INVALID_FORMAT", "AUTH_ERROR", "凭据格式无效")
	}
	auth := asMap(session["auth"])
	account := asMap(session["account"])
	if auth == nil || account == nil {
		return newAuthError("MISSING_SESSION", "NO_SESSION", "凭据缺少 auth / account 字段，请重新登录")
	}
	if asString(auth["accessToken"]) == "" || asString(account["uid"]) == "" {
		return newAuthError("MISSING_SESSION", "NO_SESSION", "凭据缺少 accessToken / uid，请重新登录")
	}
	for _, field := range []string{"uid", "enterpriseId"} {
		v := asString(account[field])
		if v != "" && !validPrintable(v) {
			return newAuthError("INVALID_FORMAT", "AUTH_ERROR", "凭据字段格式无效")
		}
	}
	if v := asString(auth["domain"]); v != "" && !validPrintable(v) {
		return newAuthError("INVALID_FORMAT", "AUTH_ERROR", "凭据字段格式无效")
	}
	ep := asString(auth["endpoint"])
	if ep == "" {
		if sessionEdition(session) == "ai" {
			ep = aiEndpoint
		} else {
			ep = defaultEndpoint
		}
	}
	if ep == "" || strings.ContainsAny(ep, " \x00\x01\x02\x03\x04\x05\x06\x07\x08\x09\x0a\x0b\x0c\x0d\x0e\x0f") {
		return newAuthError("INVALID_FORMAT", "AUTH_ERROR", "凭据服务地址格式无效")
	}
	u, err := url.Parse(ep)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return newAuthError("INVALID_FORMAT", "AUTH_ERROR", "凭据服务地址格式无效")
	}
	return nil
}

func loadSession(path string) (map[string]interface{}, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m map[string]interface{}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	return m, nil
}

// resolveSession：Go 版不支持加密令牌的本地解密（那需要桌面端运行时），
// 遇到加密信封直接给出明确提示，引导用户重新登录并导入明文凭据。
func resolveSession(session map[string]interface{}) (map[string]interface{}, error) {
	if err := validateSession(session); err != nil {
		return nil, err
	}
	kind, err := tokenKind(asMap(session["auth"])["accessToken"])
	if err != nil {
		return nil, err
	}
	if kind == "encrypted" {
		return nil, newAuthError("UNSUPPORTED_ENVELOPE", "AUTH_ERROR",
			"当前凭据为加密格式，容器内无法解密；请在已登录 WorkBuddy 的机器上导出明文凭据后重新导入")
	}
	return session, nil
}

func buildHeaders(session map[string]interface{}) map[string]string {
	auth := asMap(session["auth"])
	account := asMap(session["account"])
	token := asString(auth["accessToken"])
	uid := asString(account["uid"])
	headers := map[string]string{
		"Accept":        "application/json",
		"Authorization": "Bearer " + token,
		"Content-Type":  "application/json",
		"X-User-Id":     uid,
		"User-Agent":    "WorkBuddy",
	}
	if eid := asString(account["enterpriseId"]); eid != "" {
		headers["X-Enterprise-Id"] = eid
		headers["X-Tenant-Id"] = eid
	}
	if domain := asString(auth["domain"]); domain != "" {
		headers["X-Domain"] = domain
	}
	return headers
}

// ---------- 带预算/重试的 HTTP 请求 ----------

type budget struct {
	started    time.Time
	seconds    float64
	configWarn string
}

func newBudget(action string, accounts int) *budget {
	def, max := defaultBudget, maxBudget
	if action == "silent-poll" || action == "silent-growth" {
		def, max = pollBudget, pollMaxBudget
	}
	if accounts > 1 {
		def = math.Max(def, math.Min(max, 30.0*float64(accounts)))
	}
	sec, warn := parseBudgetEnv(def, max)
	return &budget{started: time.Now(), seconds: sec, configWarn: warn}
}

func parseBudgetEnv(def, max float64) (float64, string) {
	raw := strings.TrimSpace(os.Getenv("WORKBUDDY_BUDGET_SECONDS"))
	if raw == "" {
		return def, ""
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return def, fmt.Sprintf("WORKBUDDY_BUDGET_SECONDS=%s 不是数字，已回落 %d 秒", raw, int(def))
	}
	if v <= 0 {
		return def, fmt.Sprintf("WORKBUDDY_BUDGET_SECONDS=%s 必须为正数，已回落 %d 秒", raw, int(def))
	}
	if v > max {
		return max, fmt.Sprintf("WORKBUDDY_BUDGET_SECONDS=%s 超过本命令上限，已夹到 %d 秒", raw, int(max))
	}
	return v, ""
}

func (b *budget) left() float64 {
	if b == nil {
		return defaultBudget
	}
	return b.seconds - time.Since(b.started).Seconds()
}

var signinHTTPClient = &http.Client{
	Timeout: requestTimeout,
	Transport: &http.Transport{
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
		MaxIdleConns:        20,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 15 * time.Second,
	},
}

func rawRequest(urlStr string, headers map[string]string, method string, payload interface{}, timeout time.Duration) (int, map[string]interface{}) {
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return codeNoNetwork, map[string]interface{}{"error": err.Error()}
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, urlStr, body)
	if err != nil {
		return codeNoNetwork, map[string]interface{}{"error": err.Error()}
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := *signinHTTPClient
	client.Timeout = timeout
	resp, err := client.Do(req)
	if err != nil {
		return codeNoNetwork, map[string]interface{}{"error": err.Error()}
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var parsed map[string]interface{}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if dec.Decode(&parsed) != nil || parsed == nil {
		parsed = map[string]interface{}{"raw": string(data[:minInt(len(data), 500)])}
	}
	return resp.StatusCode, parsed
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func requestWithRetry(b *budget, urlStr string, headers map[string]string, method string, payload interface{}, retry bool) (int, map[string]interface{}) {
	if b.left() <= 1 {
		return codeBudgetOut, map[string]interface{}{"error": "已达本次运行时间预算，跳过剩余请求"}
	}
	to := durationFromSeconds(math.Max(1, math.Min(requestTimeout.Seconds(), b.left())))
	code, body := rawRequest(urlStr, headers, method, payload, to)
	if !retry {
		return code, body
	}
	attempts := map[int]int{}
	for {
		delays := retryDelays(code)
		if len(delays) == 0 {
			return code, body
		}
		key := len(delays)
		used := attempts[key]
		if used >= len(delays) {
			return code, body
		}
		delay := delays[used]
		attempts[key] = used + 1
		if b.left() <= delay+requestTimeout.Seconds() {
			return code, body
		}
		time.Sleep(time.Duration(delay * float64(time.Second)))
		to = durationFromSeconds(math.Max(1, math.Min(requestTimeout.Seconds(), b.left())))
		code, body = rawRequest(urlStr, headers, method, payload, to)
	}
}

func durationFromSeconds(s float64) time.Duration {
	return time.Duration(s * float64(time.Second))
}

func retryDelays(code int) []float64 {
	if code == codeNoNetwork {
		return networkRetryDelays
	}
	if code >= 500 {
		return serverRetryDelays
	}
	return nil
}

func isHardFailure(code int) bool {
	return code >= 500 || code == codeNoNetwork || code == codeBudgetOut
}

func httpLabel(code int) string {
	switch code {
	case codeNoNetwork:
		return "网络不可达"
	case codeBudgetOut:
		return "时间预算耗尽"
	default:
		return fmt.Sprintf("HTTP %d", code)
	}
}

func post(b *budget, urlStr string, headers map[string]string, payload interface{}, retry bool) (int, map[string]interface{}) {
	return requestWithRetry(b, urlStr, headers, http.MethodPost, payload, retry)
}

func get(b *budget, urlStr string, headers map[string]string) (int, map[string]interface{}) {
	return requestWithRetry(b, urlStr, headers, http.MethodGet, nil, true)
}

func clientToken(prefix string) string {
	return prefix + "-" + randomHex(16)
}

func envFlagSet(name string) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(name)))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

// ---------- 签到 ----------

func isAlreadyCheckedIn(code int, body interface{}) bool {
	if code < 200 || (code >= 300 && code != 400) {
		return false
	}
	m := asMap(body)
	if m == nil {
		return code >= 200 && code < 300
	}
	msg := asString(m["msg"])
	re := regexp.MustCompile(`^(?:您|你)?(?:今日|今天)?(?:已经|已)(?:签到(?:过)?|签过|打卡(?:过)?)(?:了)?(?:$|[。！!，,；;\s])`)
	return re.MatchString(strings.TrimSpace(msg))
}

func alreadyReport(status interface{}, via string) map[string]interface{} {
	today := dig(status, "today_credit")
	if today == nil {
		today = dig(status, "daily_credit")
	}
	streak := dig(status, "streak_days")
	total := dig(status, "total_credits")
	inner := []string{}
	if today != nil {
		inner = append(inner, fmt.Sprintf("今日 +%v", fmtCredit(today)))
	}
	if streak != nil {
		inner = append(inner, fmt.Sprintf("连续 %v 天", streak))
	}
	if total != nil {
		inner = append(inner, fmt.Sprintf("累计 %v 积分", fmtCredit(total)))
	}
	prefix := via
	if prefix == "" {
		prefix = "今日已签过"
	}
	report := prefix
	if len(inner) > 0 {
		report = fmt.Sprintf("%s（%s）", prefix, strings.Join(inner, "，"))
	}
	return map[string]interface{}{
		"result": "ALREADY", "report": report,
		"today_credit": today, "streak_days": streak, "total_credits": total,
		"is_streak_day": dig(status, "is_streak_day"), "next_streak_day": dig(status, "next_streak_day"),
	}
}

func runAuto(b *budget, headers map[string]string, endpoint string) (int, map[string]interface{}) {
	code, body := post(b, endpoint+"/v2/billing/meter/checkin-activity-status", headers, map[string]interface{}{}, true)
	if code == codeBudgetOut {
		return 1, map[string]interface{}{"result": "TIMEOUT", "report": "已达本次运行时间预算，签到跳过，下次自动重试"}
	}
	if code == codeNoNetwork {
		return 1, map[string]interface{}{"result": "NETWORK", "report": "网络不可达，签到跳过，下次自动重试", "error": dig(body, "error")}
	}
	if code == 401 || code == 403 {
		return authFailure(code)
	}
	if !apiSuccess(code, body) {
		detail := dig(body, "msg")
		if detail == nil {
			detail = httpLabel(code)
		}
		return 1, map[string]interface{}{
			"result": "ERROR", "report": fmt.Sprintf("签到状态查询失败（%v）", detail),
			"http": code, "status_body": body,
		}
	}
	status := asMap(body)
	if status == nil {
		status = map[string]interface{}{}
	}
	active := dig(status, "active")
	if active != nil {
		if bv, ok := active.(bool); ok && !bv {
			name := dig(status, "activity_name")
			report := "签到活动未开启"
			if name != nil && asString(name) != "" {
				report += fmt.Sprintf("（%v）", name)
			}
			return 0, map[string]interface{}{"result": "INACTIVE", "report": report, "active": false}
		}
	}
	checked := dig(status, "today_checked_in")
	if checked == true || asInt(checked, -1) == 1 {
		return 0, alreadyReport(status, "")
	}
	if !(checked == false || asInt(checked, -1) == 0) {
		return 1, map[string]interface{}{"result": "UNKNOWN", "report": "签到状态缺失或无法识别，跳过本轮领取"}
	}

	ccode, cbody := post(b, endpoint+"/v2/billing/meter/daily-checkin", headers, map[string]interface{}{}, true)
	if ccode == codeNoNetwork || ccode == codeBudgetOut {
		result := "NETWORK"
		if ccode == codeBudgetOut {
			result = "TIMEOUT"
		}
		return 1, map[string]interface{}{"result": result, "report": "领取请求未能送达，下次自动重试"}
	}
	if ccode == 401 || ccode == 403 {
		return authFailure(ccode)
	}
	if isAlreadyCheckedIn(ccode, cbody) {
		s2, b2 := post(b, endpoint+"/v2/billing/meter/checkin-activity-status", headers, map[string]interface{}{}, true)
		fresh := status
		if apiSuccess(s2, b2) && asMap(b2) != nil {
			fresh = asMap(b2)
		}
		return 0, alreadyReport(fresh, "今日已签过（服务端判定已领取）")
	}
	credit := dig(cbody, "credit")
	if apiSuccess(ccode, cbody) && credit != nil {
		s2, b2 := post(b, endpoint+"/v2/billing/meter/checkin-activity-status", headers, map[string]interface{}{}, true)
		fresh := asMap(b2)
		if !apiSuccess(s2, b2) || fresh == nil {
			fresh = status
		}
		streak := dig(fresh, "streak_days")
		if streak == nil {
			streak = dig(status, "streak_days")
		}
		total := dig(fresh, "total_credits")
		bonus := ""
		if dig(fresh, "is_streak_day") == true {
			bonus = "，且为连签奖励日"
		}
		cum := ""
		if total != nil {
			cum = fmt.Sprintf("，累计 %v 积分", fmtCredit(total))
		}
		var streakStr string
		if streak != nil {
			streakStr = fmt.Sprintf("（连续 %v 天%s）", streak, cum)
		} else if cum != "" {
			streakStr = fmt.Sprintf("（%s）", strings.TrimPrefix(cum, "，"))
		}
		report := fmt.Sprintf("成功领取 %v 积分%s%s", fmtCredit(credit), bonus, streakStr)
		return 0, map[string]interface{}{
			"result": "CLAIMED", "report": report, "credit": credit,
			"streak_days": streak, "total_credits": total,
			"is_streak_day": dig(fresh, "is_streak_day"), "next_streak_day": dig(fresh, "next_streak_day"),
		}
	}
	cb := asMap(cbody)
	if cb != nil {
		if _, hasCode := cb["code"]; hasCode {
			msg := dig(cb, "msg")
			if msg == nil {
				msg = fmt.Sprintf("code %v", cb["code"])
			}
			return 1, map[string]interface{}{
				"result": "ERROR", "report": fmt.Sprintf("领取失败：%v（HTTP %d）", msg, ccode),
				"http": ccode, "claim_body": cbody,
			}
		}
	}
	blob, _ := json.Marshal(cbody)
	return 1, map[string]interface{}{
		"result": "UNKNOWN", "report": fmt.Sprintf("未识别的领取返回，请检查接口：%s", string(blob[:minInt(len(blob), 200)])),
		"http": ccode, "claim_body": cbody,
	}
}

// ---------- 成长中心 ----------

func makeUpCandidates(streakBody, heatmapBody interface{}) ([]string, error) {
	todayObj := asMap(dig(heatmapBody, "today"))
	if todayObj == nil {
		return nil, errors.New("活跃日历缺少服务端日期")
	}
	today, err := time.Parse("2006-01-02", asString(todayObj["date"]))
	if err != nil {
		return nil, errors.New("补登日期格式无效")
	}
	launch, err := time.Parse("2006-01-02", asString(dig(streakBody, "launch_date")))
	if err != nil {
		return nil, errors.New("活动上线日期格式无效")
	}
	start := today.AddDate(0, 0, -today.Day()+1) // 当月1号
	if launch.After(start) {
		start = launch
	}
	baseline, _ := time.Parse("2006-01-02", "2026-06-17")
	if baseline.After(start) {
		start = baseline
	}
	streak := asMap(dig(streakBody, "streak"))
	if streak == nil {
		return nil, errors.New("连登状态格式无效")
	}
	madeUp := map[string]bool{}
	for _, v := range asSlice(streak["makeup_dates"]) {
		d, err := time.Parse("2006-01-02", asString(v))
		if err != nil {
			return nil, errors.New("已补登记录格式无效")
		}
		madeUp[d.Format("2006-01-02")] = true
	}
	cells := asSlice(dig(heatmapBody, "cells"))
	if cells == nil {
		return nil, errors.New("活跃日历缺少日期列表")
	}
	scores := map[string]float64{}
	for _, item := range cells {
		cell := asMap(item)
		if cell == nil {
			return nil, errors.New("活跃日历记录格式无效")
		}
		d, err := time.Parse("2006-01-02", asString(cell["date"]))
		if err != nil {
			return nil, errors.New("补登日期格式无效")
		}
		score, ok := asFloat(cell["score"])
		if !ok || score < 0 {
			return nil, errors.New("活跃日历分数无效")
		}
		key := d.Format("2006-01-02")
		if prev, exists := scores[key]; exists && prev != score {
			return nil, errors.New("活跃日历同一日期的记录冲突")
		}
		scores[key] = score
	}
	var candidates []string
	for day, score := range scores {
		d, _ := time.Parse("2006-01-02", day)
		if d.Before(start) || !d.Before(today) || score != 0 || madeUp[day] {
			continue
		}
		candidates = append(candidates, day)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(candidates)))
	return candidates, nil
}

func redeemRewardDesc(body interface{}, tier string) string {
	bits := []string{}
	if n := firstInt(body, "credit_granted", 0); n > 0 {
		bits = append(bits, fmt.Sprintf("+%d 积分", n))
	}
	if n := firstInt(body, "energy_granted", 0); n > 0 {
		bits = append(bits, fmt.Sprintf("+%d 能量", n))
	}
	if n := firstInt(body, "cards_granted", 0); n > 0 {
		bits = append(bits, fmt.Sprintf("+%d 补登卡", n))
	}
	if n := firstInt(body, "chances_granted", 0); n > 0 {
		bits = append(bits, fmt.Sprintf("+%d 次抽奖", n))
	}
	if len(bits) > 0 {
		return "（" + strings.Join(bits, " ") + "）"
	}
	return "（" + redeemRewards[tier] + "）"
}

func discoverCampaignCodes(b *budget, headers map[string]string, endpoint string) []string {
	seen := map[string]bool{}
	var codes []string
	add := func(code string) {
		if safeRouteToken(code) && !seen[code] {
			seen[code] = true
			codes = append(codes, code)
		}
	}
	for _, item := range strings.FieldsFunc(strings.TrimSpace(os.Getenv("WORKBUDDY_CAMPAIGN_CODES")), func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n'
	}) {
		add(item)
	}
	if b.left() > 0 {
		code, body := get(b, endpoint+"/v2/activity/workbuddy/banner", headers)
		if code >= 200 && code < 300 && apiSuccess(code, body) {
			data := asMap(dig(body, "data"))
			if data != nil {
				add(asString(data["activity_id"]))
				action := asMap(data["action"])
				if action != nil {
					for _, key := range []string{"url", "fallback_url"} {
						link := asString(action[key])
						if link != "" && strings.Contains(link, "activity_code=") {
							if u, err := url.Parse(link); err == nil {
								for _, v := range u.Query()["activity_code"] {
									add(v)
								}
							}
						}
					}
				}
			}
		}
	}
	add("campaign_reporter_2026")
	return codes
}

func fetchRemainingCredits(b *budget, headers map[string]string, endpoint string) interface{} {
	if b.left() <= 0 {
		return nil
	}
	code, body := post(b, endpoint+"/billing/meter/get-user-resource-summary", headers, map[string]interface{}{}, false)
	if code >= 200 && code < 300 && apiSuccess(code, body) {
		return formatCreditBalance(dig(body, "TotalCredits"))
	}
	return nil
}

func formatCreditBalance(raw interface{}) interface{} {
	v, ok := asFloat(raw)
	if !ok || v < 0 {
		return nil
	}
	if math.Abs(v-math.Round(v)) < 1e-6 {
		return int(math.Round(v))
	}
	return math.Round(v*100) / 100
}

// parseBillingTime 解析账单时间：毫秒时间戳（数字或纯数字字符串）或常见日期格式，统一按北京时间。
func parseBillingTime(v interface{}) (time.Time, bool) {
	if v == nil {
		return time.Time{}, false
	}
	loc := localNow().Location()
	if f, ok := asFloat(v); ok && f > 0 {
		ms := int64(math.Round(f))
		if ms > 100000000000 {
			return time.UnixMilli(ms).In(loc), true
		}
		return time.Unix(ms, 0).In(loc), true
	}
	s := strings.TrimSpace(asString(v))
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{"2006/01/02 15:04:05", "2006-01-02 15:04:05", time.RFC3339Nano, time.RFC3339, "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// packageRemainCredits 按客户端口径取积分包剩余额度；CapacityType=4 为配额片，跳过。
func packageRemainCredits(e map[string]interface{}) float64 {
	if asInt(e["CapacityType"], 0) == 4 {
		return 0
	}
	for _, key := range []string{"CapacityRemainPrecise", "CycleCapacityRemainPrecise"} {
		if v, ok := asFloat(e[key]); ok && v >= 0 {
			return v
		}
	}
	total, _ := asFloat(e["CapacitySizePrecise"])
	if total <= 0 {
		total, _ = asFloat(e["CycleCapacitySizePrecise"])
	}
	used, _ := asFloat(e["CapacityUsedPrecise"])
	remain := total - used
	if remain < 0 {
		return 0
	}
	return remain
}

// packageExpireTime 按客户端 toExpiredCreditPackage 的优先级取到期时间。
func packageExpireTime(e map[string]interface{}) (time.Time, bool) {
	for _, key := range []string{"DeductionEndTime", "ExpiredTime", "CycleEndTime"} {
		if t, ok := parseBillingTime(e[key]); ok {
			return t, true
		}
	}
	return time.Time{}, false
}

// 与客户端 5.13.2 的 pe / me 保持一致；积分包接口需要显式传 PackageCodes。
var paidPackageCodes = []string{
	"TCACA_code_002_AkiJS3ZHF5", "TCACA_code_005_maRGyrHhw1", "TCACA_code_003_FAnt7lcmRT",
	"TCACA_code_023_4xbGhMrE6q", "TCACA_code_026_BaESVICNoi", "TCACA_code_027_0FCGVA6vSa",
	"TCACA_code_043_6oIkxT7Z0S", "TCACA_code_009_0XmEQc2xOf", "TCACA_code_038_OhvqZtiPKr",
	"TCACA_code_036_lupO5WgNdG",
}
var freePackageCodes = []string{
	"TCACA_code_001_PqouKr6QWV", "TCACA_code_008_cfWoLwvjU4", "TCACA_code_035_ArVxJcGDsm",
	"TCACA_code_006_DbXS0lrypC", "TCACA_code_039_KRcQj7wUat", "TCACA_code_040_mi9rCYg46x",
	"TCACA_code_007_nzdH5h4Nl0", "TCACA_code_028_NtpWi0jzXs", "TCACA_code_037_WxOD3MpI2o",
	"TCACA_code_029_6wCGEWquYy", "TCACA_code_030_BjSt89qTvr",
}

// packageName 尽量取积分包的可读名称；上游没有名称字段时返回空。
func packageName(e map[string]interface{}) string {
	for _, k := range []string{"PackageName", "Name", "Title", "SubscriptionPackageName"} {
		if s := strings.TrimSpace(asString(e[k])); s != "" {
			return s
		}
	}
	return ""
}

// fetchExpiringCredits 汇总 days 天内到期的平台奖励积分、最早到期时间与逐笔明细。
// 请求口径对齐客户端「平台奖励积分 / 查看明细」：显式 PackageCodes + Status[0,3] + OnlyValidPeriod。
// 接口异常时返回已取得的部分，不打断签到主流程。
func fetchExpiringCredits(b *budget, headers map[string]string, endpoint string, days int) (float64, string, []map[string]interface{}, bool) {
	if days <= 0 {
		return 0, "", nil, false
	}
	now := localNow()
	deadline := now.AddDate(0, 0, days)
	var total float64
	var earliest time.Time
	var items []map[string]interface{}
	found := false

	paths := []struct {
		path  string
		codes []string
		extra map[string]interface{}
	}{
		{"/billing/meter/get-user-resource-paid-packages", paidPackageCodes,
			map[string]interface{}{"NeedRenewInfo": true}},
		{"/billing/meter/get-user-resource-free-packages", freePackageCodes, nil},
	}
	for _, p := range paths {
		for page := 1; page <= 10; page++ {
			if b.left() <= 2 {
				return 0, "", nil, false
			}
			payload := map[string]interface{}{
				"PageNumber":         page,
				"PageSize":           200,
				"PackageCodes":       p.codes,
				"Status":             []int{0, 3},
				"OnlyValidPeriod":    true,
				"IsDisplayTotalInfo": true,
			}
			for k, v := range p.extra {
				payload[k] = v
			}
			code, body := post(b, endpoint+p.path, headers, payload, false)
			if code < 200 || code >= 300 || !apiSuccess(code, body) {
				fmt.Printf("[积分到期] %s 第 %d 页失败: HTTP %d, msg=%v\n", p.path, page, code, dig(body, "msg"))
				break
			}
			accts := asSlice(dig(body, "Accounts"))
			fmt.Printf("[积分到期] %s 第 %d 页返回 %d 条\n", p.path, page, len(accts))
			for _, item := range accts {
				e := asMap(item)
				if e == nil {
					continue
				}
				remain := packageRemainCredits(e)
				if remain <= 0 {
					continue
				}
				exp, ok := packageExpireTime(e)
				if !ok || exp.Before(now) || exp.After(deadline) {
					continue
				}
				total += remain
				if !found || exp.Before(earliest) {
					earliest = exp
				}
				item := map[string]interface{}{
					"credits": math.Round(remain*100) / 100,
					"expire":  exp.Format("2006-01-02 15:04"),
				}
				if name := packageName(e); name != "" {
					item["name"] = name
				}
				items = append(items, item)
				found = true
			}
			if len(accts) < 200 {
				break
			}
		}
	}
	if !found {
		return 0, "", nil, false
	}
	sort.Slice(items, func(i, j int) bool {
		return asString(items[i]["expire"]) < asString(items[j]["expire"])
	})
	return math.Round(total*100) / 100, earliest.Format("2006-01-02 15:04"), items, true
}

func fmtETA(arriveAt, serverNow interface{}) string {
	a, ok1 := asFloat(arriveAt)
	n, ok2 := asFloat(serverNow)
	if !ok1 || !ok2 {
		return ""
	}
	left := a - n
	if math.IsNaN(left) || math.IsInf(left, 0) {
		return ""
	}
	if left <= 0 {
		return "，已到达待领取"
	}
	minutes := int(math.Round(left / 60))
	if minutes < 60 {
		return fmt.Sprintf("，约 %d 分钟后回", maxInt(1, minutes))
	}
	return fmt.Sprintf("，约 %.1f 小时后回", left/3600)
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func taskProgressDone(task interface{}) bool {
	t := asMap(task)
	if t == nil {
		return false
	}
	prog := asMap(t["progress"])
	if prog == nil {
		return false
	}
	target := asInt(prog["target"], 0)
	current := asInt(prog["current"], 0)
	return target > 0 && current >= target
}

func isNoChance(msg interface{}) bool {
	m := strings.ToLower(asString(msg))
	if m == "" {
		return false
	}
	if strings.Contains(m, "insufficient") || strings.Contains(m, "not enough") {
		return strings.Contains(m, "chance") || strings.Contains(m, "balance")
	}
	return strings.Contains(m, "no chance")
}

func isUnknownTier(code int, body interface{}) bool {
	if code != 400 {
		return false
	}
	m := strings.ToLower(asString(dig(body, "msg")))
	return strings.Contains(m, "tier") && (strings.Contains(m, "unknown") || strings.Contains(m, "unsupported") || strings.Contains(m, "invalid"))
}

func isTierLocked(code int, body interface{}) bool {
	if code != 403 {
		return false
	}
	m := asString(dig(body, "msg"))
	return strings.Contains(m, "天数不足") || strings.Contains(m, "不足")
}

func runGrowth(b *budget, headers map[string]string, endpoint string) (int, map[string]interface{}) {
	base := endpoint + "/v2/activity/growth"
	parts := []string{}
	creditsGained := 0
	failures := 0
	hardFailures := 0
	successes := 0
	pendingActivities := []interface{}{}

	checkAuth := func(code int) bool { return code == 401 || code == 403 }
	stopForAuth := func(code int) (int, map[string]interface{}) {
		_, out := authFailure(code)
		all := append(append([]string{}, parts...), asString(out["report"]))
		out["report"] = strings.Join(all, "；")
		out["credits_gained"] = creditsGained
		return 1, out
	}
	noteHTTP := func(code int, body interface{}, label string, required bool) bool {
		if code >= 200 && code < 300 && (!required || apiSuccess(code, body)) {
			return false
		}
		reason := httpLabel(code)
		detail := ""
		if m := asMap(body); m != nil {
			detail = asString(dig(body, "error"))
			if detail == "" {
				detail = asString(dig(body, "msg"))
			}
		}
		text := label + "失败：" + reason
		if detail != "" && detail != reason {
			text += "（" + detail + "）"
		}
		parts = append(parts, text)
		if required || isHardFailure(code) {
			failures++
			hardFailures++
		}
		return true
	}

	// 1. Buddy 旅行
	travel := ""
	dailyLimit := false
	func() {
		code, body := get(b, base+"/buddy/travel/status", headers)
		if code == codeBudgetOut {
			parts = append(parts, "时间预算耗尽，成长中心跳过")
			return
		}
		if code == codeNoNetwork {
			parts = append(parts, "网络不可达")
			hardFailures++
			return
		}
		if checkAuth(code) {
			return
		}
		if !noteHTTP(code, body, "查旅行状态", true) {
			state := asString(dig(body, "state"))
			if state == "idle" || state == "traveling" || state == "arrived" {
				travel = state
				dailyLimit = dig(body, "daily_limit_reached") == true
			} else {
				parts = append(parts, "旅行状态无法识别，跳过开 Buddy 与派出")
				failures++
				hardFailures++
			}
		}
		if travel == "arrived" {
			cc, cb := post(b, base+"/buddy/travel/claim", headers, map[string]interface{}{"record_id": dig(body, "record_id")}, false)
			if cc == 401 || cc == 403 {
				return
			}
			if apiSuccess(cc, cb) && dig(cb, "reward_credit") != nil {
				got := asInt(dig(cb, "reward_credit"), 0)
				creditsGained += got
				parts = append(parts, fmt.Sprintf("领旅行礼物 +%v 积分", fmtCredit(got)))
				successes++
				travel = "idle"
			} else {
				msg := asString(dig(cb, "msg"))
				if msg == "" {
					msg = fmt.Sprintf("HTTP %d", cc)
				}
				parts = append(parts, "领旅行礼物失败："+msg)
				failures++
				if isHardFailure(cc) {
					hardFailures++
				}
			}
		}
		if travel == "idle" && dailyLimit {
			parts = append(parts, "今日旅行名额已用完")
		} else if travel == "traveling" {
			loc := asMap(dig(body, "location"))
			locName := "?"
			if loc != nil {
				locName = asString(loc["name"])
			}
			parts = append(parts, fmt.Sprintf("Buddy 旅行中（%s%s）", locName, fmtETA(dig(body, "arrive_at"), dig(body, "server_now"))))
		}
	}()
	// 顶层认证失败在后面统一处理（这里保守：若第一步就是 401/403，直接返回）
	if len(parts) > 0 && strings.HasPrefix(parts[0], "查旅行状态失败") {
		// 继续尝试其它步骤，不在这里终止
	}

	// 2. 多端任务
	attemptedAccepts := map[string]bool{}
	attemptedClaims := map[string]bool{}
	pendingHints := map[string]map[string]interface{}{}
	type channel struct {
		label    string
		hdr      map[string]string
		optional bool
	}
	channels := []channel{
		{"桌面", headers, false},
		{"小程序", mergeHeaders(headers, miniprogramHeaders), true},
	}
	for _, ch := range channels {
		if b.left() <= 0 {
			if !ch.optional {
				parts = append(parts, "时间预算耗尽，任务领奖跳过")
			}
			break
		}
		code, body := get(b, base+"/tasks", ch.hdr)
		if ch.optional && (code == 400 || code == 403 || code == 404) {
			continue
		}
		if checkAuth(code) {
			return stopForAuth(code)
		}
		if noteHTTP(code, body, "查"+ch.label+"任务列表", code >= 200 && code < 300) {
			continue
		}
		tasks := []map[string]interface{}{}
		for _, item := range asSlice(dig(body, "tasks")) {
			t := asMap(item)
			if t != nil && safeRouteToken(t["task_code"]) {
				tasks = append(tasks, t)
			}
		}
		titles := map[string]string{}
		for _, t := range tasks {
			code := asString(t["task_code"])
			title := asString(t["title"])
			if title == "" {
				title = code
			}
			titles[code] = title
		}
		var pending []string
		for _, t := range tasks {
			code := asString(t["task_code"])
			if !attemptedAccepts[code] && dig(t, "locked") != true && t["accept_status"] == "not_accepted" {
				pending = append(pending, code)
			}
		}
		permissionDenied := false
		for i := 0; i < len(pending); i += 20 {
			if b.left() <= 0 {
				parts = append(parts, "时间预算耗尽，剩余任务下次再接单")
				break
			}
			end := minInt(i+20, len(pending))
			batch := pending[i:end]
			for _, c := range batch {
				attemptedAccepts[c] = true
			}
			ac, ab := post(b, base+"/tasks/accept", ch.hdr, map[string]interface{}{"task_codes": batch}, false)
			if ch.optional && ac == 403 {
				permissionDenied = true
				break
			}
			if checkAuth(ac) {
				return stopForAuth(ac)
			}
			accepted := apiJSONSuccess(ac, ab)
			results := asSlice(dig(ab, "results"))
			if results == nil {
				for _, c := range batch {
					status := "error"
					if accepted {
						status = "ok"
					}
					results = append(results, map[string]interface{}{"task_code": c, "status": status, "message": dig(ab, "msg")})
				}
			}
			for _, item := range results {
				r := asMap(item)
				if r == nil {
					continue
				}
				title := titles[asString(r["task_code"])]
				if title == "" {
					title = asString(r["task_code"])
				}
				if asString(r["status"]) == "error" {
					msg := asString(r["message"])
					if msg == "" {
						msg = fmt.Sprintf("HTTP %d", ac)
					}
					parts = append(parts, fmt.Sprintf("领取任务「%s」失败：%s", title, msg))
					failures++
					if isHardFailure(ac) {
						hardFailures++
					}
				} else {
					parts = append(parts, fmt.Sprintf("领取任务「%s」（进度开始计）", title))
					successes++
				}
			}
		}
		if permissionDenied {
			continue
		}
		for _, t := range tasks {
			if b.left() <= 0 {
				parts = append(parts, "时间预算耗尽，剩余任务奖下次再领")
				break
			}
			code := asString(t["task_code"])
			if attemptedClaims[code] || dig(t, "locked") == true || t["accept_status"] == "claimed" || dig(t, "claimed") == true {
				continue
			}
			completed := t["accept_status"] == "completed" || taskProgressDone(t)
			if !completed {
				if t["valid_end"] != nil && len(pendingHints) < 10 {
					pendingHints[code] = map[string]interface{}{
						"source": ch.label, "task_code": code, "title": titles[code],
						"valid_end": t["valid_end"], "reward_credit": asInt(t["reward_credit"], 0),
					}
				}
				continue
			}
			attemptedClaims[code] = true
			delete(pendingHints, code)
			title := titles[code]
			cc, cb := post(b, base+"/tasks/"+url.PathEscape(code)+"/claim", ch.hdr, map[string]interface{}{}, false)
			if ch.optional && cc == 403 {
				break
			}
			if checkAuth(cc) {
				return stopForAuth(cc)
			}
			claimed := apiJSONSuccess(cc, cb)
			if claimed && dig(cb, "already_claimed") != true {
				rc := firstInt(cb, "credit", t["reward_credit"])
				re := firstInt(cb, "energy", t["reward_energy"])
				creditsGained += rc
				parts = append(parts, fmt.Sprintf("领任务奖「%s」+credit%d+energy%d", title, rc, re))
				successes++
			} else if claimed {
				parts = append(parts, fmt.Sprintf("任务奖「%s」已领过", title))
			} else {
				msg := asString(dig(cb, "msg"))
				if msg == "" {
					msg = fmt.Sprintf("HTTP %d", cc)
				}
				parts = append(parts, fmt.Sprintf("领任务奖「%s」失败：%s", title, msg))
				failures++
				if isHardFailure(cc) {
					hardFailures++
				}
			}
		}
	}
	for _, hint := range pendingHints {
		pendingActivities = append(pendingActivities, hint)
	}

	// 2b. 等级任务
	if b.left() > 0 {
		code, body := get(b, endpoint+"/activity/growth/tasks", headers)
		if code == 401 {
			return stopForAuth(code)
		}
		if code >= 200 && code < 300 && apiSuccess(code, body) {
			for _, item := range asSlice(dig(body, "tasks")) {
				t := asMap(item)
				if t == nil {
					continue
				}
				tcode := asString(t["code"])
				if tcode == "" {
					tcode = asString(t["task_code"])
				}
				if !safeRouteToken(tcode) {
					continue
				}
				status := strings.ToLower(asString(t["status"]))
				if status == "" {
					status = strings.ToLower(asString(t["accept_status"]))
				}
				if status == "claimed" || status == "locked" || dig(t, "locked") == true || dig(t, "claimed") == true {
					continue
				}
				if status != "completed" && !taskProgressDone(t) {
					continue
				}
				if b.left() <= 0 {
					break
				}
				cc, cb := post(b, endpoint+"/activity/growth/tasks/"+url.PathEscape(tcode)+"/claim", headers, map[string]interface{}{}, false)
				if cc == 401 {
					return stopForAuth(cc)
				}
				if apiJSONSuccess(cc, cb) && dig(cb, "already_claimed") != true {
					got := firstInt(cb, "credit", t["reward_credit"])
					creditsGained += got
					title := asString(t["title"])
					if title == "" {
						title = tcode
					}
					parts = append(parts, fmt.Sprintf("领等级任务「%s」+%d 积分", title, got))
					successes++
				}
			}
		}
	}

	// 2c. 礼包与补偿
	type gift struct{ label, statusPath, claimPath string }
	for _, g := range []gift{
		{"新手礼包", "/billing/meter/check-gift-claimed", "/billing/meter/claim-gift"},
		{"补偿积分", "/billing/meter/compensation-status", "/billing/meter/claim-compensation"},
	} {
		if b.left() <= 0 {
			break
		}
		code, body := post(b, endpoint+g.statusPath, headers, map[string]interface{}{}, false)
		if code == 401 {
			return stopForAuth(code)
		}
		if !(code >= 200 && code < 300 && apiSuccess(code, body)) {
			continue
		}
		if dig(body, "active") == true && (dig(body, "claimed") == false || asInt(dig(body, "claimed"), -1) == 0) {
			creditNum := asInt(dig(body, "credit_num"), 0)
			if creditNum > 0 {
				cc, cb := post(b, endpoint+g.claimPath, headers, map[string]interface{}{}, false)
				if cc == 401 {
					return stopForAuth(cc)
				}
				if apiJSONSuccess(cc, cb) {
					got := firstInt(cb, "credit", creditNum)
					creditsGained += got
					parts = append(parts, fmt.Sprintf("领%s +%d 积分", g.label, got))
					successes++
				} else if cc != 400 && cc != 403 && cc != 404 {
					msg := asString(dig(cb, "msg"))
					if msg == "" {
						msg = fmt.Sprintf("HTTP %d", cc)
					}
					parts = append(parts, fmt.Sprintf("领%s失败：%s", g.label, msg))
					failures++
					if isHardFailure(cc) {
						hardFailures++
					}
				}
			}
		}
	}

	// 2d. 活动页任务
	if b.left() > 0 {
		mpHeaders := mergeHeaders(headers, miniprogramHeaders)
		for _, camp := range discoverCampaignCodes(b, headers, endpoint) {
			if b.left() <= 0 {
				break
			}
			code, body := get(b, fmt.Sprintf("%s/portal/activity/tasks?activity_code=%s", endpoint, url.QueryEscape(camp)), mpHeaders)
			if code == 401 {
				return stopForAuth(code)
			}
			if !(code >= 200 && code < 300 && apiSuccess(code, body)) {
				continue
			}
			progRows := map[string]map[string]interface{}{}
			for _, item := range asSlice(dig(body, "progress")) {
				p := asMap(item)
				if p != nil && asString(p["task_code"]) != "" {
					progRows[asString(p["task_code"])] = p
				}
			}
			for _, item := range asSlice(dig(body, "tasks")) {
				t := asMap(item)
				if t == nil || (t["enabled"] != nil && dig(t, "enabled") == false) {
					continue
				}
				tcode := asString(t["task_code"])
				if !safeRouteToken(tcode) {
					continue
				}
				prow := progRows[tcode]
				if prow == nil {
					prow = map[string]interface{}{}
				}
				if prow["claimed_at"] != nil {
					continue
				}
				target := asInt(t["target_count"], 0)
				cur := asInt(prow["progress"], 0)
				if prow["completed_at"] != nil || (target > 0 && cur >= target) {
					if b.left() <= 0 {
						break
					}
					cc, cb := post(b, fmt.Sprintf("%s/portal/activity/tasks/%s/claim?activity_code=%s", endpoint, url.PathEscape(tcode), url.QueryEscape(camp)), mpHeaders, map[string]interface{}{}, false)
					if cc == 401 {
						return stopForAuth(cc)
					}
					if apiJSONSuccess(cc, cb) {
						got := firstInt(cb, "credit", t["reward_credit"])
						creditsGained += got
						title := asString(t["title"])
						if title == "" {
							title = tcode
						}
						parts = append(parts, fmt.Sprintf("领活动「%s」+%d 积分", title, got))
						successes++
					}
				} else if len(pendingActivities) < 10 {
					title := asString(t["title"])
					if title == "" {
						title = tcode
					}
					pendingActivities = append(pendingActivities, map[string]interface{}{
						"source": camp, "task_code": tcode, "title": title,
						"reward_credit": asInt(t["reward_credit"], 0),
					})
				}
			}
		}
	}

	// 3. 补登卡
	streakBody := interface{}(nil)
	streakStale := false
	if b.left() <= 0 {
		parts = append(parts, "时间预算耗尽，补登跳过")
	} else {
		code, body := get(b, base+"/streak", headers)
		if checkAuth(code) {
			return stopForAuth(code)
		}
		if !noteHTTP(code, body, "查连登状态", true) {
			streakBody = body
			cardsObj := dig(body, "makeup_cards")
			var cards int
			if cm := asMap(cardsObj); cm != nil {
				cards = asInt(dig(cardsObj, "balance"), 0)
			} else {
				cards = asInt(cardsObj, 0)
			}
			var dates []string
			if cards > 0 {
				hc, hb := get(b, base+"/heatmap", headers)
				if checkAuth(hc) {
					return stopForAuth(hc)
				}
				if !noteHTTP(hc, hb, "查补登日历", true) {
					d, err := makeUpCandidates(body, hb)
					if err != nil {
						parts = append(parts, "补登模块异常："+err.Error())
						failures++
						hardFailures++
					} else {
						dates = d
					}
				}
			}
			if len(dates) > 0 {
				limit := minInt(cards, 1)
				madeUp := 0
				for _, d := range dates[:limit] {
					if b.left() <= 0 {
						parts = append(parts, "时间预算耗尽，剩余补登下次再做")
						break
					}
					uc, ub := post(b, base+"/makeup-cards/use", headers, map[string]interface{}{"target_date": d}, false)
					if checkAuth(uc) {
						return stopForAuth(uc)
					}
					if apiSuccess(uc, ub) {
						cards--
						madeUp++
						streakStale = true
						leftObj := dig(ub, "makeup_cards")
						var leftCards int
						if cm := asMap(leftObj); cm != nil {
							leftCards = asInt(dig(leftObj, "balance"), cards)
						} else {
							leftCards = asInt(leftObj, cards)
						}
						parts = append(parts, fmt.Sprintf("补登 %s（剩 %d 张卡）", d, leftCards))
						cards = maxInt(0, leftCards)
						successes++
					} else {
						msg := asString(dig(ub, "msg"))
						if uc == 400 && strings.EqualFold(strings.TrimSpace(msg), "date is not broken, no makeup needed") {
							parts = append(parts, d+" 已活跃或已补登，无需再次补登")
							break
						}
						if msg == "" {
							msg = fmt.Sprintf("HTTP %d", uc)
						}
						parts = append(parts, fmt.Sprintf("补登 %s 失败：%s", d, msg))
						failures++
						hardFailures++
						break
					}
				}
				if madeUp > 0 && len(dates) > madeUp && cards > 0 {
					parts = append(parts, fmt.Sprintf("另有 %d 天可补、剩 %d 张卡，下轮继续", len(dates)-madeUp, cards))
				}
			}
		}
	}

	// 4. 连登兑换
	if b.left() <= 0 {
		parts = append(parts, "时间预算耗尽，连登兑换跳过")
	} else {
		code, body := get(b, base+"/redeem/summary", headers)
		if checkAuth(code) {
			return stopForAuth(code)
		}
		if !noteHTTP(code, body, "查连登兑换", false) {
			for _, tier := range redeemTiers {
				if b.left() <= 0 {
					parts = append(parts, "时间预算耗尽，剩余连登兑换下次再领")
					break
				}
				status := dig(body, tier.StatusKey+"_status")
				if status == nil || asString(status) == "" || status == "claimed" || status == "locked" {
					continue
				}
				cc, cb := post(b, base+"/redeem", headers, map[string]interface{}{"tier": tier.Tier, "client_token": clientToken("u")}, false)
				if isUnknownTier(cc, cb) {
					cc, cb = post(b, base+"/redeem", headers, map[string]interface{}{"tier": tier.Days, "client_token": clientToken("u")}, false)
				}
				if isTierLocked(cc, cb) {
					parts = append(parts, fmt.Sprintf("连登兑换「%s」未解锁（连登天数不足）", tier.Label))
					continue
				}
				if checkAuth(cc) {
					return stopForAuth(cc)
				}
				if cc >= 200 && cc < 300 {
					creditsGained += asInt(dig(cb, "credit_granted"), 0)
					parts = append(parts, fmt.Sprintf("连登兑换「%s」%s", tier.Label, redeemRewardDesc(cb, tier.Tier)))
					successes++
				} else {
					msg := asString(dig(cb, "msg"))
					if msg == "" {
						msg = fmt.Sprintf("HTTP %d", cc)
					}
					parts = append(parts, fmt.Sprintf("连登兑换「%s」失败：%s", tier.Label, msg))
					failures++
					if isHardFailure(cc) {
						hardFailures++
					}
				}
			}
		}
	}

	// 5. 盲盒/抽奖
	if b.left() <= 0 {
		parts = append(parts, "时间预算耗尽，盲盒跳过")
	} else {
		code, body := get(b, base+"/lottery/chances", headers)
		if checkAuth(code) {
			return stopForAuth(code)
		}
		chances := 0
		if !noteHTTP(code, body, "查抽奖机会", false) {
			chances = asInt(dig(body, "balance"), 0)
		}
		if chances > 0 {
			cc, cb := post(b, base+"/lottery/draw", headers, map[string]interface{}{"client_token": clientToken("u")}, false)
			if checkAuth(cc) {
				return stopForAuth(cc)
			}
			if cc >= 200 && cc < 300 {
				prize := dig(cb, "prize_name")
				if prize == nil {
					prize = dig(cb, "prize")
				}
				if prize == nil {
					prize = "未知"
				} else if _, ok := prize.(string); !ok {
					blob, _ := json.Marshal(prize)
					prize = string(blob)
				}
				prizeStr := asString(prize)
				if dig(cb, "need_address") == true || dig(cb, "require_address") == true {
					prizeStr += "（实物奖，需到成长中心填写收件信息）"
				}
				parts = append(parts, "开盲盒获得："+prizeStr)
				successes++
				if chances > 1 {
					parts = append(parts, fmt.Sprintf("还剩 %d 次抽奖机会，下轮继续", chances-1))
				}
			} else {
				msg := asString(dig(cb, "msg"))
				if isNoChance(msg) {
					if msg == "" {
						msg = "无抽奖机会"
					}
					parts = append(parts, "开盲盒："+msg)
				} else {
					if msg == "" {
						msg = fmt.Sprintf("HTTP %d", cc)
					}
					parts = append(parts, "开盲盒失败："+msg)
					failures++
					if isHardFailure(cc) {
						hardFailures++
					}
				}
			}
		}
	}

	// 6. Buddy 盲盒
	if travel != "idle" {
		reason := "旅行状态未知"
		if travel == "traveling" || travel == "arrived" {
			reason = "旅行尚未结束或礼物尚未领到"
		}
		parts = append(parts, "Buddy 盲盒跳过："+reason)
	} else if b.left() <= 0 {
		parts = append(parts, "时间预算耗尽，Buddy 盲盒跳过")
	} else {
		code, body := get(b, base+"/buddy/quota", headers)
		if checkAuth(code) {
			return stopForAuth(code)
		}
		if !noteHTTP(code, body, "查 Buddy 能量", false) {
			affordable := asInt(dig(body, "affordable"), 0)
			maxOpen := asInt(dig(body, "max_open_count"), 1)
			if maxOpen < 1 {
				maxOpen = 1
			}
			if affordable > 0 {
				count := minInt(affordable, maxOpen)
				cc, cb := post(b, base+"/buddy/open", headers, map[string]interface{}{"count": count, "client_token": clientToken("u")}, false)
				if checkAuth(cc) {
					return stopForAuth(cc)
				}
				if cc >= 200 && cc < 300 {
					name := dig(cb, "buddy")
					if name == nil {
						name = dig(cb, "name")
					}
					if name == nil {
						name = dig(cb, "buddies")
					}
					if _, ok := name.(string); !ok {
						name = "新 Buddy"
					}
					parts = append(parts, fmt.Sprintf("开 Buddy 盲盒 ×%d（%v）", count, name))
					successes++
				} else {
					msg := asString(dig(cb, "msg"))
					if msg == "" {
						msg = fmt.Sprintf("HTTP %d", cc)
					}
					parts = append(parts, "开 Buddy 盲盒失败："+msg)
					failures++
					if isHardFailure(cc) {
						hardFailures++
					}
				}
			}
		}
	}

	// 6b. 派出 Buddy
	if travel == "idle" && !dailyLimit {
		if b.left() <= 0 {
			parts = append(parts, "时间预算耗尽，派 Buddy 跳过")
		} else {
			code, body := get(b, base+"/buddy/travel/config", headers)
			if checkAuth(code) {
				return stopForAuth(code)
			}
			if !noteHTTP(code, body, "查旅行配置", true) {
				locs := asSlice(dig(body, "locations"))
				if len(locs) > 0 {
					first := asMap(locs[0])
					if first != nil {
						cc, cb := post(b, base+"/buddy/travel/depart", headers, map[string]interface{}{"location_id": first["id"]}, false)
						msg := asString(dig(cb, "msg"))
						if cc == 403 && strings.EqualFold(strings.TrimSpace(msg), "no active buddy") {
							parts = append(parts, "派 Buddy 跳过：尚未领养 Buddy")
						} else if checkAuth(cc) {
							return stopForAuth(cc)
						} else if apiSuccess(cc, cb) {
							loc := asMap(dig(cb, "location"))
							locName := "?"
							dur := dig(cb, "duration_hours")
							if loc != nil {
								if v := asString(loc["name"]); v != "" {
									locName = v
								}
								if dur == nil {
									dur = loc["duration_hours"]
								}
							}
							if dur == nil {
								dur = "?"
							}
							parts = append(parts, fmt.Sprintf("派 Buddy 去%s（%v 小时后回）", locName, dur))
							successes++
						} else {
							if msg == "" {
								msg = fmt.Sprintf("HTTP %d", cc)
							}
							parts = append(parts, "派 Buddy 失败："+msg)
							failures++
							if isHardFailure(cc) {
								hardFailures++
							}
						}
					}
				}
			}
		}
	}

	// 7. 能量 & 连签展示值
	energy := interface{}(nil)
	streakDays := interface{}(nil)
	if b.left() > 0 {
		code, body := get(b, base+"/energy", headers)
		if !(code == 401 || code == 403) && code >= 200 && code < 300 {
			energy = dig(body, "balance")
		}
	}
	if streakBody != nil && !streakStale {
		streakObj := asMap(dig(streakBody, "streak"))
		if streakObj != nil {
			streakDays = streakObj["days"]
		}
	} else if b.left() > 0 {
		code, body := get(b, base+"/streak", headers)
		if !(code == 401 || code == 403) {
			streakObj := asMap(dig(body, "streak"))
			if streakObj != nil {
				streakDays = streakObj["days"]
			}
		}
	}
	remaining := fetchRemainingCredits(b, headers, endpoint)
	expireDays := creditExpireDays()
	expiringCredits, expiringUntil, expiringItems, hasExpiring := fetchExpiringCredits(b, headers, endpoint, expireDays)

	tail := []string{}
	if energy != nil {
		tail = append(tail, fmt.Sprintf("能量 %v", energy))
	}
	if streakDays != nil {
		tail = append(tail, fmt.Sprintf("连签 %v 天", streakDays))
	}
	if remaining != nil {
		tail = append(tail, fmt.Sprintf("余额 %v 积分", remaining))
	}
	if creditsGained != 0 {
		tail = append(tail, fmt.Sprintf("本次 +共 %d 积分", creditsGained))
	}

	var report string
	if len(parts) > 0 {
		report = strings.Join(parts, "；")
	} else if failures > 0 {
		report = "成长中心各步骤均失败"
	} else {
		report = "成长中心无可领取项"
	}
	if len(tail) > 0 {
		report += "（" + strings.Join(tail, "，") + "）"
	}

	resultCode := 0
	if hardFailures > 0 {
		resultCode = 1
	}
	idle := successes == 0 && failures == 0
	out := map[string]interface{}{
		"result": "GROWTH", "report": report, "credits_gained": creditsGained,
		"energy": energy, "streak_days": streakDays, "idle": idle,
	}
	if remaining != nil {
		out["remaining_credits"] = remaining
	}
	if hasExpiring {
		out["expiring_credits"] = expiringCredits
		out["expiring_credits_until"] = expiringUntil
		out["expiring_credits_days"] = expireDays
		out["expiring_credits_items"] = expiringItems
	}
	if len(pendingActivities) > 0 {
		out["pending_activities"] = pendingActivities
	}
	if failures > 0 {
		out["failures"] = failures
	}
	return resultCode, out
}

func mergeHeaders(base, extra map[string]string) map[string]string {
	out := make(map[string]string, len(base)+len(extra))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

func runDaily(b *budget, headers map[string]string, endpoint string) (int, map[string]interface{}, bool) {
	code, out := runAuto(b, headers, endpoint)
	result := asString(out["result"])
	if result == "NETWORK" || result == "TIMEOUT" {
		out["growth"] = "网络不可达或时间预算耗尽，成长中心跳过"
		out["growth_result"] = result
		return code, out, false
	}
	if result == "NO_SESSION" || result == "AUTH_REJECTED" || result == "FORBIDDEN" {
		out["growth"] = "认证或权限检查未通过，成长中心跳过"
		out["growth_result"] = result
		return code, out, false
	}
	gcode, gout := runGrowth(b, headers, endpoint)
	out["growth"] = gout["report"]
	out["growth_result"] = gout["result"]
	for _, key := range []string{"remaining_credits", "pending_activities",
		"expiring_credits", "expiring_credits_until", "expiring_credits_days", "expiring_credits_items"} {
		if v, ok := gout[key]; ok {
			out[key] = v
		}
	}
	growthCredits := asInt(gout["credits_gained"], 0)
	checkinCredits := 0
	if result == "CLAIMED" {
		checkinCredits = asInt(out["credit"], 0)
	}
	out["growth_credits"] = growthCredits
	out["credits_gained"] = checkinCredits + growthCredits
	if growthCredits > 0 || gcode != 0 {
		out["report"] = asString(out["report"]) + "；" + asString(gout["report"])
	}
	if gcode != 0 && code == 0 {
		code = gcode
	}
	out["needs_attention"] = code != 0
	quiet := (result == "ALREADY" || result == "INACTIVE") && gout["idle"] == true
	return code, out, quiet
}

// ---------- 命令分发 ----------

var knownActions = map[string]bool{
	"auto": true, "silent": true, "growth": true, "silent-poll": true,
	"silent-growth": true, "status": true, "claim": true, "all": true,
	"doctor": true, "accounts": true, "help": true,
}

func dispatch(b *budget, action string, headers map[string]string, endpoint string) (int, map[string]interface{}, bool) {
	switch action {
	case "auto", "silent", "silent-poll", "silent-growth":
		code, out, quiet := runDaily(b, headers, endpoint)
		if strings.HasPrefix(action, "silent-poll") || action == "silent-growth" {
			out["trigger"] = "poll"
		}
		return code, out, quiet
	case "growth":
		code, out := runGrowth(b, headers, endpoint)
		out["needs_attention"] = code != 0
		return code, out, false
	case "status", "all":
		code, body := post(b, endpoint+"/v2/billing/meter/checkin-activity-status", headers, map[string]interface{}{}, true)
		if code == 401 || code == 403 {
			_, out := authFailure(code)
			out["step"] = "status"
			return 1, out, false
		}
		ok := apiJSONSuccess(code, body)
		out := map[string]interface{}{"step": "status", "http": code, "body": body, "needs_attention": !ok}
		if !ok {
			return 1, out, false
		}
		if action == "status" {
			return 0, out, false
		}
		fallthrough
	case "claim":
		cc, cb := post(b, endpoint+"/v2/billing/meter/daily-checkin", headers, map[string]interface{}{}, true)
		if cc == 401 || cc == 403 {
			_, out := authFailure(cc)
			out["step"] = "claim"
			return 1, out, false
		}
		success := isAlreadyCheckedIn(cc, cb) || apiJSONSuccess(cc, cb)
		out := map[string]interface{}{"step": "claim", "http": cc, "body": cb, "needs_attention": !success}
		if success {
			return 0, out, false
		}
		return 1, out, false
	default:
		return 0, map[string]interface{}{"result": "OK"}, false
	}
}
