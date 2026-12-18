package main

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type taskInfo struct {
	ID       string      `json:"id"`
	Action   string      `json:"action"`
	Account  string      `json:"account"`
	Trigger  string      `json:"trigger"`
	Status   string      `json:"status"`
	Started  string      `json:"started"`
	Finished string      `json:"finished"`
	ExitCode interface{} `json:"exit_code"`
	Report   string      `json:"report"`
	Raw      interface{} `json:"raw"`
	Stdout   string      `json:"stdout"`
	Stderr   string      `json:"stderr"`
}

var (
	tasksMu sync.RWMutex
	tasks   = map[string]*taskInfo{}
)

var checkinActions = map[string]bool{
	"auto": true, "silent": true, "claim": true, "all": true,
	"silent-poll": true, "silent-growth": true, "status": true,
}

var growthTextEnergyRE = regexp.MustCompile(`能量\s*(\d+)`)
var growthTextStreakRE = regexp.MustCompile(`连签\s*(\d+)\s*天`)
var growthTextCreditsRE = regexp.MustCompile(`余额\s*([\d.]+)\s*积分`)

func parseGrowthText(text string) map[string]interface{} {
	out := map[string]interface{}{}
	if m := growthTextEnergyRE.FindStringSubmatch(text); len(m) > 1 {
		out["energy"] = asInt(m[1], 0)
	}
	if m := growthTextStreakRE.FindStringSubmatch(text); len(m) > 1 {
		out["growth_streak"] = asInt(m[1], 0)
	}
	if m := growthTextCreditsRE.FindStringSubmatch(text); len(m) > 1 {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil {
			out["credits"] = v
		}
	}
	return out
}

func normalizeResult(parsed map[string]interface{}) map[string]interface{} {
	if parsed == nil {
		return parsed
	}
	if parsed["result"] != nil && asString(parsed["result"]) != "" {
		return parsed
	}
	body := asMap(parsed["body"])
	data := asMap(dig(body, "data"))
	step := asString(parsed["step"])
	if data != nil {
		active := data["active"]
		checked := data["today_checked_in"]
		today := data["today_credit"]
		streak := data["streak_days"]
		total := data["total_credits"]
		gain := asInt(today, 0)
		days := asInt(streak, 0)
		acc := asInt(total, 0)
		if active == false {
			parsed["result"] = "INACTIVE"
			parsed["report"] = "签到活动未开启，等官方下一期"
			return parsed
		}
		if checked == true || asInt(checked, -1) == 1 {
			parsed["result"] = "ALREADY"
			parsed["report"] = fmt.Sprintf("今日已签过（今日 +%d，连续 %d 天，累计 %d 积分）", gain, days, acc)
			return parsed
		}
		if checked == false || asInt(checked, -1) == 0 {
			parsed["result"] = "PENDING"
			parsed["report"] = fmt.Sprintf("今日还没签到（连续 %d 天，累计 %d 积分），点「立即签到 + 成长中心」领取", days, acc)
			return parsed
		}
		if step != "" {
			parsed["result"] = "UNKNOWN"
			parsed["report"] = "接口返回里没有可识别的签到状态"
			return parsed
		}
	}
	if step != "" {
		parsed["result"] = "UNKNOWN"
		if parsed["http"] != nil {
			parsed["report"] = fmt.Sprintf("接口返回异常（HTTP %v）", parsed["http"])
		} else {
			parsed["report"] = "接口返回异常（HTTP 未知）"
		}
	}
	return parsed
}

// ---------- 单次执行（等价于 signin.py 的一次调用） ----------

type runOutcome struct {
	Code int
	Out  map[string]interface{}
}

func runActionOnce(action, account string) runOutcome {
	b := newBudget(action, 1)
	if !knownActions[action] {
		return runOutcome{2, map[string]interface{}{
			"result": "ERROR", "report": "未知命令：" + action, "needs_attention": true,
		}}
	}
	switch action {
	case "accounts":
		return runOutcome{0, listAccounts()}
	case "bind", "use", "unbind":
		return runAccountCommand(action, account)
	case "help":
		return runOutcome{0, map[string]interface{}{
			"result": "HELP",
			"report": "auto / silent / growth / silent-poll / status / claim / all / doctor",
		}}
	}

	contexts, warnings, err := credentialPlan(account, false)
	if err != nil {
		if ae, ok := err.(*accountsError); ok {
			code := 1
			if ae.Result == "NO_AUTH" {
				code = 2
			}
			return runOutcome{code, ae.output()}
		}
		return runOutcome{1, map[string]interface{}{"result": "ERROR", "report": err.Error(), "needs_attention": true}}
	}
	if len(contexts) == 0 {
		return runOutcome{1, map[string]interface{}{"result": "NO_ACCOUNTS", "report": "账号清单里没有可执行的账号", "needs_attention": true}}
	}

	ctx := contexts[0]
	out := runOneContext(b, action, ctx.Label, ctx.Path, ctx.Entry)
	if len(warnings) > 0 {
		out.Out["account_warnings"] = warnings
	}
	return out
}

func runOneContext(b *budget, action, label, path string, entry *accountEntry) runOutcome {
	if path == "" {
		return runOutcome{1, map[string]interface{}{
			"result": "MISSING", "needs_attention": true,
			"report": "该账号的凭据副本已丢失，请重新登录该账号后执行 bind --force",
		}}
	}
	session, err := loadSession(path)
	if err != nil {
		return runOutcome{2, map[string]interface{}{
			"result": "ERROR", "needs_attention": true,
			"report": "读取登录凭据失败，请重新登录 WorkBuddy 后导入凭据",
		}}
	}
	if err := validateSession(session); err != nil {
		if ae, ok := err.(*authError); ok {
			return runOutcome{1, map[string]interface{}{
				"result": ae.Result, "reason": ae.Reason, "report": ae.Msg, "needs_attention": true,
			}}
		}
		return runOutcome{1, map[string]interface{}{"result": "AUTH_ERROR", "report": err.Error(), "needs_attention": true}}
	}
	if entry != nil && entry.UID != "" && asString(asMap(session["account"])["uid"]) != entry.UID {
		return runOutcome{1, map[string]interface{}{"result": "AUTH_ERROR", "report": "凭据 uid 与账号记录不一致", "needs_attention": true}}
	}
	if action == "doctor" {
		return runOutcome{0, map[string]interface{}{
			"result": "AUTH_READY", "credential_format": "plaintext",
			"needs_attention": false, "report": "本地凭据格式有效；未验证服务端登录状态", "online_checked": false,
		}}
	}
	if entry != nil {
		if expired := sessionExpired(session); expired != "" {
			return runOutcome{1, map[string]interface{}{
				"result": "EXPIRED", "needs_attention": true,
				"report": fmt.Sprintf("该账号的登录凭据已于 %s 过期，请重新登录该账号后执行 bind --force", expired),
			}}
		}
	}
	session, err = resolveSession(session)
	if err != nil {
		if ae, ok := err.(*authError); ok {
			return runOutcome{1, map[string]interface{}{
				"result": ae.Result, "reason": ae.Reason, "report": ae.Msg, "needs_attention": true,
			}}
		}
		return runOutcome{1, map[string]interface{}{"result": "AUTH_ERROR", "report": err.Error(), "needs_attention": true}}
	}
	headers := buildHeaders(session)
	endpoint := sessionEndpoint(session)

	code, out, quiet := dispatch(b, action, headers, endpoint)
	if code != 0 {
		out["needs_attention"] = true
	}
	if label != "" {
		out["account"] = label
	}
	if uid := asString(asMap(session["account"])["uid"]); uid != "" {
		out["uid_hint"] = uidHint(uid)
	}
	recordAccountRun(label, out, code, entry)
	if (action == "silent-poll" || action == "silent-growth") && quiet && !envFlagSet("WORKBUDDY_GROWTH_LOG_EMPTY") {
		return runOutcome{code, out}
	}
	return runOutcome{code, out}
}

// runAllContexts 多账号轮转（auto/silent/growth/轮询）
func runAllContexts(action, account string, trigger string) runOutcome {
	b := newBudget(action, 1)
	contexts, warnings, err := credentialPlan(account, true)
	if err != nil {
		if ae, ok := err.(*accountsError); ok {
			code := 1
			if ae.Result == "NO_AUTH" {
				code = 2
			}
			return runOutcome{code, ae.output()}
		}
		return runOutcome{1, map[string]interface{}{"result": "ERROR", "report": err.Error()}}
	}
	if len(contexts) == 0 {
		return runOutcome{1, map[string]interface{}{"result": "NO_ACCOUNTS", "report": "账号清单里没有可执行的账号", "needs_attention": true}}
	}

	results := []interface{}{}
	overall := 0
	credits := 0
	quietAll := true
	for _, ctx := range contexts {
		one := runOneContext(b, action, ctx.Label, ctx.Path, ctx.Entry)
		if one.Code != 0 {
			overall = 1
		}
		credits += asInt(one.Out["credits_gained"], 0)
		quiet := one.Out["idle"] == true && asString(one.Out["result"]) == "ALREADY"
		quietAll = quietAll && quiet
		row := map[string]interface{}{
			"account": ctx.Label, "result": one.Out["result"],
			"code": one.Code, "report": one.Out["report"],
		}
		for _, key := range []string{"remaining_credits", "pending_activities"} {
			if v, ok := one.Out[key]; ok {
				row[key] = v
			}
		}
		if one.Out["uid_hint"] != nil {
			row["uid"] = one.Out["uid_hint"]
		}
		results = append(results, row)
	}
	var parts []string
	for _, r := range results {
		rm := asMap(r)
		parts = append(parts, fmt.Sprintf("[%s] %s", asString(rm["account"]), asString(rm["report"])))
	}
	out := map[string]interface{}{
		"result": "ALL", "total": len(results), "accounts": results,
		"credits_gained": credits, "needs_attention": overall != 0,
		"report": fmt.Sprintf("共 %d 个账号 → %s", len(results), strings.Join(parts, "；")),
	}
	if len(warnings) > 0 {
		out["account_warnings"] = warnings
	}
	return runOutcome{overall, out}
}

func runAccountCommand(op, name string) runOutcome {
	switch op {
	case "accounts":
		return runOutcome{0, listAccounts()}
	case "bind":
		result, err := bindAccount(name, "", false)
		if err != nil {
			if ae, ok := err.(*accountsError); ok {
				return runOutcome{1, ae.output()}
			}
			return runOutcome{1, map[string]interface{}{"result": "ERROR", "report": err.Error()}}
		}
		return runOutcome{0, result}
	case "use":
		result, err := useAccount(name)
		if err != nil {
			if ae, ok := err.(*accountsError); ok {
				return runOutcome{1, ae.output()}
			}
			return runOutcome{1, map[string]interface{}{"result": "ERROR", "report": err.Error()}}
		}
		return runOutcome{0, result}
	case "unbind":
		result, err := unbindAccount(name)
		if err != nil {
			if ae, ok := err.(*accountsError); ok {
				return runOutcome{1, ae.output()}
			}
			return runOutcome{1, map[string]interface{}{"result": "ERROR", "report": err.Error()}}
		}
		return runOutcome{0, result}
	default:
		return runOutcome{1, map[string]interface{}{"result": "ERROR", "report": "不支持的账号操作"}}
	}
}

// ---------- 任务管理与通知 ----------

func runSigninTask(action, account, trigger string) string {
	taskID := randomHex(6)
	task := &taskInfo{
		ID: taskID, Action: action, Account: account, Trigger: trigger,
		Status: "running", Started: stampStr(), ExitCode: nil,
	}
	tasksMu.Lock()
	tasks[taskID] = task
	running := 0
	for _, t := range tasks {
		if t.Status == "running" {
			running++
		}
	}
	tasksMu.Unlock()
	_ = running

	go func() {
		var outcome runOutcome
		// 多账号轮转仅用于 rotate 类命令；这里统一走 runActionOnce，
		// 它内部会读取账号清单的当前账号。轮转由 scheduler/manual 的 runRotate 处理。
		if action == "auto" || action == "silent" || action == "growth" || action == "silent-poll" || action == "silent-growth" {
			outcome = runAllContexts(action, account, trigger)
		} else {
			outcome = runActionOnce(action, account)
		}
		raw := normalizeResult(outcome.Out)
		report := asString(raw["report"])

		tasksMu.Lock()
		task.Status = "done"
		task.Finished = stampStr()
		task.ExitCode = outcome.Code
		task.Raw = raw
		task.Report = report
		tasksMu.Unlock()

		appendLog(map[string]interface{}{
			"action": action, "account": account, "trigger": trigger,
			"result": raw["result"], "report": report, "exit_code": outcome.Code,
			"needs_attention": raw["needs_attention"] == true, "detail": raw,
		})
		st := loadState()
		st.Runs++
		st.LastResult = report
		st.LastRun = stampStr()
		saveState(st)

		func() {
			defer func() { _ = recover() }()
			cfg := loadConfig()
			dispatchNotify(cfg, trigger, action, asString(raw["result"]), report, raw)
		}()
	}()
	return taskID
}

func getTask(id string) *taskInfo {
	tasksMu.RLock()
	defer tasksMu.RUnlock()
	return tasks[id]
}

func hasRunningTask() (*taskInfo, bool) {
	tasksMu.RLock()
	defer tasksMu.RUnlock()
	for _, t := range tasks {
		if t.Status == "running" {
			return t, true
		}
	}
	return nil, false
}

// ---------- 概览数据 ----------

func latestCheckin() map[string]interface{} {
	for _, item := range readLogs("", "", 80) {
		if checkinActions[asString(item["action"])] && item["result"] != nil && asString(item["result"]) != "" {
			return item
		}
	}
	return map[string]interface{}{}
}

func latestGrowth() map[string]interface{} {
	for _, item := range readLogs("", "", 60) {
		detail := asMap(item["detail"])
		if detail == nil {
			continue
		}
		if detail["energy"] == nil && detail["pending_activities"] == nil {
			continue
		}
		growthText := asString(detail["growth"])
		parsed := parseGrowthText(growthText)
		tasks := []interface{}{}
		for _, t := range asSlice(detail["pending_activities"]) {
			tm := asMap(t)
			if tm == nil {
				continue
			}
			title := asString(tm["title"])
			if title == "" {
				title = asString(tm["task_code"])
			}
			if title == "" {
				title = "未命名任务"
			}
			tasks = append(tasks, map[string]interface{}{"title": title, "reward": tm["reward_credit"]})
		}
		energy := detail["energy"]
		if energy == nil {
			energy = parsed["energy"]
		}
		streak := parsed["growth_streak"]
		if streak == nil {
			streak = detail["growth_streak"]
		}
		credits := detail["remaining_credits"]
		if credits == nil {
			credits = parsed["credits"]
		}
		report := growthText
		if report == "" {
			report = asString(detail["report"])
		}
		if report == "" {
			report = asString(item["report"])
		}
		return map[string]interface{}{
			"ts": asString(item["ts"]), "action": asString(item["action"]), "report": report,
			"energy": energy, "streak_days": streak, "remaining_credits": credits,
			"credits_gained": detail["credits_gained"], "pending_activities": tasks,
		}
	}
	return map[string]interface{}{}
}

func authSummary() map[string]interface{} {
	path, _ := findAuthFile()
	if path == "" {
		return map[string]interface{}{"present": false, "path": "", "uid": "", "format": "", "size": 0}
	}
	info := map[string]interface{}{
		"present": true, "path": path, "uid": "", "format": "",
		"size": int64(0), "expires_at": "", "refresh_expires_at": "", "days_left": nil,
	}
	if st, err := os.Stat(path); err == nil {
		info["size"] = st.Size()
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		info["format"] = "读取失败"
		return info
	}
	text := string(raw)
	if strings.Contains(text[:minInt(len(text), 2000)], "wbEncrypted") {
		info["format"] = "加密文件"
	} else {
		info["format"] = "命令行明文凭据"
	}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var data map[string]interface{}
	if dec.Decode(&data) != nil {
		info["format"] = "解析失败"
		return info
	}
	auth := asMap(data["auth"])
	if auth != nil {
		uid := asString(auth["uid"])
		if uid == "" {
			uid = asString(auth["userId"])
		}
		if acct := asMap(data["account"]); acct != nil && uid == "" {
			uid = asString(acct["uid"])
		}
		if len(uid) > 8 {
			uid = uid[:8]
		}
		info["uid"] = uid
		for key, field := range map[string]string{"expiresAt": "expires_at", "refreshExpiresAt": "refresh_expires_at"} {
			if auth[key] != nil {
				ms, ok := asFloat(auth[key])
				if ok && ms > 0 {
					t := time.UnixMilli(int64(ms)).In(time.FixedZone("CST", 8*3600))
					info[field] = t.Format("2006-01-02 15:04")
					if field == "expires_at" {
						days := int(t.Truncate(24*time.Hour).Sub(localNow().Truncate(24*time.Hour)).Hours() / 24)
						info["days_left"] = days
					}
				}
			}
		}
	}
	return info
}

func listLogDays() []string {
	entries, err := os.ReadDir(LOG_DIR)
	if err != nil {
		return []string{}
	}
	var days []string
	for _, e := range entries {
		name := e.Name()
		if strings.HasSuffix(name, ".jsonl") {
			days = append(days, strings.TrimSuffix(name, ".jsonl"))
		}
	}
	// 取最近 30 天，倒序
	if len(days) > 30 {
		days = days[len(days)-30:]
	}
	for i, j := 0, len(days)-1; i < j; i, j = i+1, j-1 {
		days[i], days[j] = days[j], days[i]
	}
	return days
}
