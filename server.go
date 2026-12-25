package main

import (
	"bytes"
	"embed"
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed static
var staticFS embed.FS

var (
	loginFailsMu sync.Mutex
	loginFails   = map[string][]time.Time{}
)

const (
	loginMaxFails      = 5
	loginWindowSeconds = 300
)

func clientIP(r *http.Request) string {
	addr := r.RemoteAddr
	if h, _, err := netSplitHostPort(addr); err == nil {
		addr = h
	}
	priv := []string{"127.", "10.", "192.168.", "172.16.", "172.17.", "172.18.", "172.19.", "172.2", "172.30.", "172.31.", "::1"}
	for _, p := range priv {
		if strings.HasPrefix(addr, p) {
			if fwd := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-For"), ",")[0]); fwd != "" {
				return fwd
			}
		}
	}
	return addr
}

func netSplitHostPort(addr string) (string, string, error) {
	idx := strings.LastIndex(addr, ":")
	if idx < 0 {
		return addr, "", nil
	}
	return addr[:idx], addr[idx+1:], nil
}

func loginBlocked(r *http.Request) bool {
	ip := clientIP(r)
	loginFailsMu.Lock()
	defer loginFailsMu.Unlock()
	now := time.Now()
	hits := []time.Time{}
	for _, t := range loginFails[ip] {
		if now.Sub(t).Seconds() < loginWindowSeconds {
			hits = append(hits, t)
		}
	}
	loginFails[ip] = hits
	return len(hits) >= loginMaxFails
}

func loginFailed(r *http.Request) {
	ip := clientIP(r)
	loginFailsMu.Lock()
	defer loginFailsMu.Unlock()
	loginFails[ip] = append(loginFails[ip], time.Now())
}

func loginSucceeded(r *http.Request) {
	loginFailsMu.Lock()
	defer loginFailsMu.Unlock()
	delete(loginFails, clientIP(r))
}

func sessionSecret() string { return loadConfig().SecretKey }

func (s *appServer) isAuthed(r *http.Request) bool {
	cookie, err := r.Cookie("wb_session")
	if err != nil {
		return false
	}
	return validSessionToken(sessionSecret(), cookie.Value)
}

func setSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name: "wb_session", Value: makeSessionToken(sessionSecret()),
		Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		MaxAge: 7 * 24 * 3600,
	})
}

func clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: "wb_session", Value: "", Path: "/", HttpOnly: true,
		SameSite: http.SameSiteLaxMode, MaxAge: -1,
	})
}

type appServer struct{}

func newServer() *appServer { return &appServer{} }

func (s *appServer) routes() http.Handler {
	mux := http.NewServeMux()

	// 静态前端
	sub, _ := fs.Sub(staticFS, "static")
	staticHandler := http.FileServer(http.FS(sub))

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			data, err := staticFS.ReadFile("static/index.html")
			if err != nil {
				http.Error(w, "index.html missing", 500)
				return
			}
			// 把页面里的版本占位符替换成当前版本：静态资源带版本号，浏览器不会再用旧缓存。
			html := bytes.ReplaceAll(data, []byte("__APP_VERSION__"), []byte(APP_VERSION))
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(html)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/static/") {
			http.StripPrefix("/static/", staticHandler).ServeHTTP(w, r)
			return
		}
		http.NotFound(w, r)
	})

	// 无需登录
	mux.HandleFunc("/api/health", s.handleHealth)
	mux.HandleFunc("/api/setup/status", s.handleSetupStatus)
	mux.HandleFunc("/api/setup", s.handleSetup)
	mux.HandleFunc("/api/login", s.handleLogin)
	mux.HandleFunc("/api/logout", s.handleLogout)

	// 需要登录
	auth := func(fn http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !s.isAuthed(r) {
				writeErr(w, http.StatusUnauthorized, "unauthorized")
				return
			}
			fn(w, r)
		}
	}

	mux.HandleFunc("/api/state", auth(s.handleState))
	mux.HandleFunc("/api/password", auth(s.handlePassword))
	mux.HandleFunc("/api/run", auth(s.handleRun))
	mux.HandleFunc("/api/task/", auth(s.handleTask))
	mux.HandleFunc("/api/logs", auth(s.handleLogs))
	mux.HandleFunc("/api/logs/download", auth(s.handleLogsDownload))
	mux.HandleFunc("/api/schedule", auth(s.handleSchedule))
	mux.HandleFunc("/api/settings", auth(s.handleSettings))
	mux.HandleFunc("/api/notify", auth(s.handleNotify))
	mux.HandleFunc("/api/notify/test", auth(s.handleNotifyTest))
	mux.HandleFunc("/api/accounts", auth(s.handleAccounts))
	mux.HandleFunc("/api/accounts/action", auth(s.handleAccountsAction))
	mux.HandleFunc("/api/auth/status", auth(s.handleAuthStatus))
	mux.HandleFunc("/api/auth/login/start", auth(s.handleAuthLoginStart))
	mux.HandleFunc("/api/auth/login/poll", auth(s.handleAuthLoginPoll))
	mux.HandleFunc("/api/auth/login/cancel", auth(s.handleAuthLoginCancel))
	mux.HandleFunc("/api/auth/import", auth(s.handleAuthImport))
	mux.HandleFunc("/api/auth", auth(s.handleAuthDelete))
	mux.HandleFunc("/api/doctor", auth(s.handleDoctor))
	mux.HandleFunc("/api/capabilities", auth(s.handleCapabilities))

	// 统一禁用缓存：避免浏览器继续使用旧版 app.js / index.html
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}

func (s *appServer) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"ok": true, "version": APP_VERSION, "auth": asInt(accountsSummary()["count"], 0) > 0,
		"time": stampStr(), "timezone": displayTimezone(),
	})
}

func (s *appServer) handleSetupStatus(w http.ResponseWriter, r *http.Request) {
	cfg := loadConfig()
	writeJSON(w, http.StatusOK, map[string]interface{}{"need_setup": cfg.PasswordHash == ""})
}

func (s *appServer) handleSetup(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Password string `json:"password"`
	}
	if readJSONBody(r, &body) != nil {
		writeErr(w, http.StatusBadRequest, "invalid_json")
		return
	}
	password := strings.TrimSpace(body.Password)
	if len(password) < 6 {
		writeErr(w, http.StatusBadRequest, "密码至少 6 位")
		return
	}
	cfg := loadConfig()
	if cfg.PasswordHash != "" {
		writeErr(w, http.StatusBadRequest, "密码已设置")
		return
	}
	cfg.PasswordHash = generatePasswordHash(password)
	saveConfig(cfg)
	setSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true})
}

func (s *appServer) handleLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Password string `json:"password"`
	}
	if readJSONBody(r, &body) != nil {
		writeErr(w, http.StatusBadRequest, "invalid_json")
		return
	}
	cfg := loadConfig()
	if cfg.PasswordHash == "" {
		writeErr(w, http.StatusBadRequest, "尚未设置密码")
		return
	}
	if loginBlocked(r) {
		writeErr(w, http.StatusTooManyRequests, "密码错误次数过多，请 5 分钟后再试")
		return
	}
	if !checkPasswordHash(cfg.PasswordHash, body.Password) {
		loginFailed(r)
		writeErr(w, http.StatusForbidden, "密码不正确")
		return
	}
	loginSucceeded(r)
	setSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true})
}

func (s *appServer) handleLogout(w http.ResponseWriter, r *http.Request) {
	clearSessionCookie(w)
	writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true})
}

func (s *appServer) handlePassword(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Old string `json:"old"`
		New string `json:"new"`
	}
	if readJSONBody(r, &body) != nil {
		writeErr(w, http.StatusBadRequest, "invalid_json")
		return
	}
	cfg := loadConfig()
	if !checkPasswordHash(cfg.PasswordHash, body.Old) {
		writeErr(w, http.StatusForbidden, "原密码不正确")
		return
	}
	newPwd := strings.TrimSpace(body.New)
	if len(newPwd) < 6 {
		writeErr(w, http.StatusBadRequest, "新密码至少 6 位")
		return
	}
	cfg.PasswordHash = generatePasswordHash(newPwd)
	saveConfig(cfg)
	writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true})
}

func actionsList() []map[string]string {
	return []map[string]string{
		{"cmd": "auto", "title": "签到 + 成长中心", "desc": "今天的签到、礼物、补登、连登兑换、抽奖、Buddy 一次做完"},
		{"cmd": "silent", "title": "静默签到 + 成长中心", "desc": "同上，结果只写日志，适合定时任务"},
		{"cmd": "growth", "title": "只跑成长中心", "desc": "不动签到，只处理礼物、任务、Buddy、抽奖"},
		{"cmd": "silent-poll", "title": "轮询补签", "desc": "没签才补签，顺带成长中心，空跑不写日志"},
		{"cmd": "silent-growth", "title": "轮询补签（旧命令）", "desc": "与轮询补签行为一致，保留兼容"},
		{"cmd": "status", "title": "查签到状态", "desc": "只看今天签没签，不做任何领取"},
		{"cmd": "doctor", "title": "离线自检", "desc": "检查凭据格式和运行环境，不联网"},
		{"cmd": "claim", "title": "只领签到", "desc": "仅领取今日签到积分，重复执行无副作用"},
		{"cmd": "all", "title": "查状态并领取", "desc": "先查状态，没签就领，跳过成长中心"},
	}
}

func (s *appServer) handleState(w http.ResponseWriter, r *http.Request) {
	cfg := loadConfig()
	st := loadState()
	sch := cfg.Schedule
	var latest map[string]interface{}
	for _, item := range readLogs("", "", 20) {
		if item["summary"] == true {
			continue
		}
		if knownActions[asString(item["action"])] {
			latest = item
			break
		}
	}
	if latest == nil {
		latest = map[string]interface{}{}
	}
	nxt := nextScheduleText(sch, st, localNow())
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"auth": authSummary(), "config_ok": cfg.PasswordHash != "",
		"schedule": sch, "notify_enabled": asBool(cfg.Notify["enabled"]),
		"next_schedule": nxt, "runs": st.Runs, "last_run": st.LastRun,
		"last_result": st.LastResult, "latest": latest,
		"latest_accounts": latestAccountResults(),
		"checkin":         latestCheckin(),
		"growth":          latestGrowth(),
		"growth_accounts": latestGrowthByAccount(),
		"server_time":     stampStr(), "timezone": displayTimezone(), "signin_exists": true, "cli_exists": true,
	})
}

var actionRE = regexp.MustCompile(`^[a-z-]+$`)

func (s *appServer) handleRun(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Action  string `json:"action"`
		Account string `json:"account"`
	}
	if readJSONBody(r, &body) != nil {
		writeErr(w, http.StatusBadRequest, "invalid_json")
		return
	}
	action := strings.TrimSpace(body.Action)
	if action == "" {
		action = "auto"
	}
	if !knownActions[action] || !actionRE.MatchString(action) {
		writeErr(w, http.StatusBadRequest, "不支持的命令: "+action)
		return
	}
	if running, ok := hasRunningTask(); ok {
		writeJSON(w, http.StatusConflict, map[string]interface{}{
			"error": "已有任务在执行中，请稍候", "task_id": running.ID,
		})
		return
	}
	cfg := loadConfig()
	trigger := "manual"
	pushManual := asBool(cfg.Notify["push_manual"])
	_ = pushManual
	tid := runSigninTask(action, strings.TrimSpace(body.Account), trigger)
	writeJSON(w, http.StatusOK, map[string]interface{}{"task_id": tid})
}

func (s *appServer) handleTask(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/task/")
	task := getTask(id)
	if task == nil {
		writeErr(w, http.StatusNotFound, "任务不存在")
		return
	}
	tasksMu.RLock()
	snapshot := *task
	tasksMu.RUnlock()
	writeJSON(w, http.StatusOK, snapshot)
}

func (s *appServer) handleLogs(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		day := r.URL.Query().Get("date")
		if day != "" && !regexDateMatch(day) {
			day = ""
		}
		keyword := r.URL.Query().Get("keyword")
		account := r.URL.Query().Get("account")
		cap := logMaxLines()
		limit := cap
		if v := r.URL.Query().Get("limit"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				limit = n
			}
		}
		if cap > 0 {
			limit = minInt(limit, cap)
		} else if limit > 100000 {
			limit = 100000
		}
		current := day
		if current == "" {
			current = todayStr()
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"items": readLogsFilter(day, keyword, account, limit),
			"days":  listLogDays(), "date": current, "account": account,
			"accounts": logAccountNames(day),
		})
	case http.MethodDelete:
		day := r.URL.Query().Get("date")
		if day == "" || !regexDateMatch(day) {
			day = todayStr()
		}
		_ = os.Remove(logPath(day))
		writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true})
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed")
	}
}

// logAccountNames 给出日志筛选下拉框的账号列表：当前账号清单 + 当日日志里出现过的账号。
func logAccountNames(day string) []string {
	seen := map[string]bool{}
	names := []string{}
	if reg, err := loadRegistry(); err == nil {
		for _, e := range reg.Accounts {
			seen[e.Name] = true
			names = append(names, e.Name)
		}
	}
	extra := []string{}
	for _, item := range readLogsFilter(day, "", "", 1000) {
		if name := asString(item["account"]); name != "" && !seen[name] {
			seen[name] = true
			extra = append(extra, name)
		}
	}
	sort.Strings(extra)
	return append(names, extra...)
}

func (s *appServer) handleLogsDownload(w http.ResponseWriter, r *http.Request) {
	day := r.URL.Query().Get("date")
	if day == "" || !regexDateMatch(day) {
		day = todayStr()
	}
	path := logPath(day)
	raw, err := os.ReadFile(path)
	if err != nil {
		writeErr(w, http.StatusNotFound, "无此日期日志")
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename=signin-"+day+".jsonl")
	_, _ = w.Write(raw)
}

func (s *appServer) handleSchedule(w http.ResponseWriter, r *http.Request) {
	cfg := loadConfig()
	if r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, map[string]interface{}{"schedule": cfg.Schedule, "state": loadState()})
		return
	}
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	var body struct {
		DailyEnabled      interface{} `json:"daily_enabled"`
		PollEnabled       interface{} `json:"poll_enabled"`
		DailyTime         string      `json:"daily_time"`
		PollIntervalHours interface{} `json:"poll_interval_hours"`
	}
	if readJSONBody(r, &body) != nil {
		writeErr(w, http.StatusBadRequest, "invalid_json")
		return
	}
	t := strings.TrimSpace(body.DailyTime)
	if t == "" {
		t = "00:05"
	}
	if !regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`).MatchString(t) {
		writeErr(w, http.StatusBadRequest, "时间格式应为 HH:MM")
		return
	}
	hours := asInt(body.PollIntervalHours, 4)
	if hours < 1 {
		hours = 1
	}
	if hours > 24 {
		hours = 24
	}
	cfg.Schedule = ScheduleConfig{
		DailyEnabled: asBool(body.DailyEnabled), PollEnabled: asBool(body.PollEnabled),
		DailyTime: t, PollIntervalHours: hours,
	}
	saveConfig(cfg)
	writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "schedule": cfg.Schedule})
}

func (s *appServer) handleSettings(w http.ResponseWriter, r *http.Request) {
	cfg := loadConfig()
	if r.Method == http.MethodGet {
		env := map[string]string{}
		for k, v := range cfg.Env {
			env[k] = v
		}
		key := env["WORKBUDDY_SERVERCHAN_SENDKEY"]
		if key != "" {
			masked := ""
			if len(key) > 4 {
				masked = strings.Repeat("*", 4) + key[len(key)-4:]
			} else {
				masked = strings.Repeat("*", len(key))
			}
			env["WORKBUDDY_SERVERCHAN_SENDKEY"] = masked
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"env": env, "timezone": displayTimezone(), "notify_enabled": asBool(cfg.Notify["enabled"]),
			"notify_stage": "本阶段不启用通知，配置仅保存",
		})
		return
	}
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	var body struct {
		Env map[string]interface{} `json:"env"`
	}
	if readJSONBody(r, &body) != nil {
		writeErr(w, http.StatusBadRequest, "invalid_json")
		return
	}
	for _, k := range defaultEnvKeys {
		if v, ok := body.Env[k]; ok {
			value := strings.TrimSpace(asString(v))
			if strings.HasPrefix(value, "*") {
				continue
			}
			cfg.Env[k] = value
		}
	}
	saveConfig(cfg)
	writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "notify_enabled": false})
}

func (s *appServer) handleNotify(w http.ResponseWriter, r *http.Request) {
	cfg := loadConfig()
	if r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, maskedNotify(cfg))
		return
	}
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	var body map[string]interface{}
	if readJSONBody(r, &body) != nil {
		writeErr(w, http.StatusBadRequest, "invalid_json")
		return
	}
	if v, ok := body["enabled"]; ok {
		cfg.Notify["enabled"] = asBool(v)
	}
	if v, ok := body["push_poll"]; ok {
		cfg.Notify["push_poll"] = asBool(v)
	}
	if v, ok := body["push_manual"]; ok {
		cfg.Notify["push_manual"] = asBool(v)
	}
	incoming := asMap(body["channels"])
	channels := asMap(cfg.Notify["channels"])
	defaults := defaultChannels()
	for name, def := range defaults {
		conf := asMap(channels[name])
		if conf == nil {
			conf = map[string]interface{}{}
		}
		src := asMap(incoming[name])
		defMap := asMap(def)
		if v, ok := src["enabled"]; ok {
			conf["enabled"] = asBool(v)
		}
		for key, dv := range defMap {
			if key == "enabled" {
				continue
			}
			value, exists := src[key]
			if !exists {
				continue
			}
			if key == "port" {
				conf["port"] = asInt(value, asInt(dv, 465))
				continue
			}
			if key == "ssl" {
				conf["ssl"] = asBool(value)
				continue
			}
			text := strings.TrimSpace(asString(value))
			if strings.HasPrefix(text, "*") && asString(conf[key]) != "" {
				continue
			}
			conf[key] = text
		}
		channels[name] = conf
	}
	cfg.Notify["channels"] = channels
	saveConfig(cfg)
	writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "notify": maskedNotify(cfg)})
}

func (s *appServer) handleNotifyTest(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Channel string `json:"channel"`
	}
	_ = readJSONBody(r, &body)
	cfg := loadConfig()
	writeJSON(w, http.StatusOK, testNotify(cfg, strings.TrimSpace(body.Channel)))
}

func (s *appServer) handleAccounts(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, listAccounts())
}

func (s *appServer) handleAccountsAction(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Op    string `json:"op"`
		Name  string `json:"name"`
		Value string `json:"value"`
	}
	if readJSONBody(r, &body) != nil {
		writeErr(w, http.StatusBadRequest, "invalid_json")
		return
	}
	op := strings.TrimSpace(body.Op)
	name := strings.TrimSpace(body.Name)
	switch op {
	case "pause", "resume", "delete", "rename", "check":
	default:
		writeErr(w, http.StatusBadRequest, "不支持的账号操作")
		return
	}
	if name == "" {
		writeErr(w, http.StatusBadRequest, "缺少账号名")
		return
	}
	if op == "check" {
		outcome := accountCheck(name)
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"ok": outcome.Code == 0, "output": asString(outcome.Out["report"]),
			"result": outcome.Out["result"], "raw": outcome.Out,
		})
		return
	}
	result, err := accountAction(op, name, body.Value)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "output": asString(result["report"]), "result": result})
}

func (s *appServer) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"auth": authSummary(), "cli_exists": true, "cli_path": "内置扫码登录（无需 CLI）",
		"accounts": accountRows(),
	})
}

var (
	loginSessionsMu sync.Mutex
	loginSessions   = map[string]*qrLoginSession{}
)

func (s *appServer) handleAuthLoginStart(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Target string `json:"target"`
	}
	_ = readJSONBody(r, &body)
	session, err := startQRLogin(body.Target)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	loginSessionsMu.Lock()
	loginSessions[session.ID] = session
	loginSessionsMu.Unlock()
	writeJSON(w, http.StatusOK, session.snapshot(true))
}

func (s *appServer) handleAuthLoginPoll(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	loginSessionsMu.Lock()
	session, ok := loginSessions[id]
	loginSessionsMu.Unlock()
	if !ok {
		writeErr(w, http.StatusNotFound, "登录会话不存在")
		return
	}
	// 只锁当前会话，网络轮询期间不阻塞其他登录会话。
	session.mu.Lock()
	if session.Status == "waiting" && time.Since(session.LastPoll) >= qrPollInterval {
		pollQRLogin(session)
	}
	snapshot := session.snapshot(false)
	session.mu.Unlock()
	writeJSON(w, http.StatusOK, snapshot)
}

func (s *appServer) handleAuthLoginCancel(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	_ = readJSONBody(r, &body)
	loginSessionsMu.Lock()
	session, ok := loginSessions[body.ID]
	loginSessionsMu.Unlock()
	if ok {
		session.mu.Lock()
		if session.Status == "waiting" {
			session.Status = "cancelled"
			session.Message = "已取消登录"
		}
		session.mu.Unlock()
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true})
}

func (s *appServer) handleAuthImport(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Content string `json:"content"`
		Target  string `json:"target"`
	}
	if readJSONBody(r, &body) != nil {
		writeErr(w, http.StatusBadRequest, "invalid_json")
		return
	}
	text := strings.TrimSpace(body.Content)
	if text == "" {
		writeErr(w, http.StatusBadRequest, "凭据内容为空")
		return
	}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var parsed map[string]interface{}
	if dec.Decode(&parsed) != nil {
		writeErr(w, http.StatusBadRequest, "不是合法 JSON")
		return
	}
	if parsed == nil {
		writeErr(w, http.StatusBadRequest, "不是合法 JSON")
		return
	}
	valid := false
	for _, k := range []string{"auth", "accessToken", "account"} {
		if _, ok := parsed[k]; ok {
			valid = true
		}
	}
	if !valid {
		writeErr(w, http.StatusBadRequest, "缺少 auth / accessToken 字段，不像是登录凭据")
		return
	}
	data, _ := json.MarshalIndent(parsed, "", "  ")
	result, err := upsertCredential(append(data, '\n'), body.Target)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"ok": true, "account": result["account"], "report": result["report"],
	})
}

// handleAuthDelete 支持两种用法：带 name 只删除该账号；不带 name 清空全部账号。
func (s *appServer) handleAuthDelete(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name != "" {
		result, err := accountAction("delete", name, "")
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "report": result["report"]})
		return
	}
	adoptLooseCredentials()
	reg, err := loadRegistry()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	removed := []string{}
	for _, e := range reg.Accounts {
		_ = os.Remove(credentialPath(e))
		removed = append(removed, e.Name)
	}
	empty := emptyRegistry()
	_ = saveRegistry(empty)
	for _, p := range looseCredentialPaths() {
		_ = os.Remove(p)
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "removed": removed})
}

func (s *appServer) handleDoctor(w http.ResponseWriter, r *http.Request) {
	outcome := runActionOnce("doctor", "")
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"ok": outcome.Code == 0, "output": asString(outcome.Out["report"]), "result": outcome.Out,
	})
}

func (s *appServer) handleCapabilities(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]interface{}{"actions": actionsList()})
}
