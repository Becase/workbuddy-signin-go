package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const APP_VERSION = "1.7.16"

var (
	DATA_DIR           = envDefault("DATA_DIR", "/app/data")
	APP_DIR            = envDefault("APP_DIR", "/app")
	WEB_PORT           = envDefault("WEB_PORT", "8080")
	CONSOLE_URL        = strings.TrimSpace(os.Getenv("CONSOLE_URL"))
	LOG_RETENTION_DAYS = envInt("LOG_RETENTION_DAYS", 30)
)

func envDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

var (
	CONFIG_PATH     = filepath.Join(DATA_DIR, "config.json")
	STATE_PATH      = filepath.Join(DATA_DIR, "state.json")
	LOG_DIR         = filepath.Join(DATA_DIR, "logs")
	AUTH_DIR        = filepath.Join(DATA_DIR, "auth")
	XDG_DIR         = filepath.Join(DATA_DIR, "xdg")
	ACCOUNTS_DIR    = filepath.Join(DATA_DIR, "accounts")
	CLI_AUTH_DIR    = filepath.Join(XDG_DIR, "CodeBuddyExtension", "Data", "Public", "auth")
	CLI_AUTH_FILE   = filepath.Join(CLI_AUTH_DIR, "Tencent-Cloud.coding-copilot.info")
	CODEBUDDY_DIR   = filepath.Join(DATA_DIR, "codebuddy")
	SIGNIN_LOG_PATH = filepath.Join(DATA_DIR, "signin.log")
)

// ---------- 配置结构 ----------

type ScheduleConfig struct {
	DailyEnabled      bool   `json:"daily_enabled"`
	DailyTime         string `json:"daily_time"`
	PollEnabled       bool   `json:"poll_enabled"`
	PollIntervalHours int    `json:"poll_interval_hours"`
}

type ChannelConfig struct {
	Enabled bool                   `json:"enabled"`
	Extra   map[string]interface{} `json:"-"`
}

// NotifyConfig 用 map 保存，方便与前端字段对齐，避免遗漏。
type Config struct {
	PasswordHash  string                 `json:"password_hash"`
	SecretKey     string                 `json:"secret_key"`
	NotifyEnabled bool                   `json:"notify_enabled"`
	Schedule      ScheduleConfig         `json:"schedule"`
	Env           map[string]string      `json:"env"`
	Notify        map[string]interface{} `json:"notify"`
}

var defaultEnvKeys = []string{
	"WORKBUDDY_SERVERCHAN_SENDKEY",
	"WORKBUDDY_CAMPAIGN_CODES",
	"WORKBUDDY_BUDGET_SECONDS",
	"WORKBUDDY_GROWTH_LOG_EMPTY",
	"WORKBUDDY_AUTH_FILE",
	"WORKBUDDY_CREDIT_EXPIRE_DAYS",
	"WORKBUDDY_LOG_MAX_LINES",
	"WORKBUDDY_TIMEZONE",
}

// creditExpireDays 读取「快到期积分提醒天数」：留空默认 7，0 表示关闭提醒。
func creditExpireDays() int {
	raw := strings.TrimSpace(loadConfig().Env["WORKBUDDY_CREDIT_EXPIRE_DAYS"])
	if raw == "" {
		return 7
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 7
	}
	return minInt(n, 365)
}

// logMaxLines 读取「单日日志条数上限」：留空默认 300，0 表示不限制。
func logMaxLines() int {
	raw := strings.TrimSpace(loadConfig().Env["WORKBUDDY_LOG_MAX_LINES"])
	if raw == "" {
		return 300
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 300
	}
	return n
}

// displayLocation 读取「页面显示时区」：默认 Asia/Shanghai，无效值回退到 UTC+8。
// 仅用于展示，不改动调度与日志归档使用的北京时间基准。
func displayLocation() *time.Location {
	raw := strings.TrimSpace(loadConfig().Env["WORKBUDDY_TIMEZONE"])
	if raw == "" {
		raw = "Asia/Shanghai"
	}
	loc, err := time.LoadLocation(raw)
	if err != nil {
		if raw == "Asia/Shanghai" {
			return time.FixedZone("Asia/Shanghai", 8*3600)
		}
		return time.FixedZone("CST", 8*3600)
	}
	return loc
}

func displayTimezone() string { return displayLocation().String() }

func defaultChannels() map[string]interface{} {
	return map[string]interface{}{
		"wecom":      map[string]interface{}{"enabled": false, "webhook": ""},
		"email":      map[string]interface{}{"enabled": false, "host": "", "port": float64(465), "ssl": true, "user": "", "password": "", "to": ""},
		"serverchan": map[string]interface{}{"enabled": false, "sendkey": ""},
		"dingtalk":   map[string]interface{}{"enabled": false, "webhook": "", "secret": ""},
		"bark":       map[string]interface{}{"enabled": false, "url": "https://api.day.app", "key": ""},
		"telegram":   map[string]interface{}{"enabled": false, "token": "", "chat_id": ""},
		"webhook":    map[string]interface{}{"enabled": false, "url": ""},
	}
}

func defaultConfig() *Config {
	env := map[string]string{}
	for _, k := range defaultEnvKeys {
		env[k] = ""
	}
	env["WORKBUDDY_CREDIT_EXPIRE_DAYS"] = "7"
	env["WORKBUDDY_LOG_MAX_LINES"] = "300"
	env["WORKBUDDY_TIMEZONE"] = "Asia/Shanghai"
	return &Config{
		PasswordHash:  "",
		SecretKey:     "",
		NotifyEnabled: false,
		Schedule: ScheduleConfig{
			DailyEnabled:      true,
			DailyTime:         "00:05",
			PollEnabled:       true,
			PollIntervalHours: 4,
		},
		Env: env,
		Notify: map[string]interface{}{
			"enabled":     false,
			"push_poll":   false,
			"push_manual": false,
			"channels":    defaultChannels(),
		},
	}
}

var cfgLock sync.Mutex

func ensureDirs() {
	for _, d := range []string{DATA_DIR, LOG_DIR, AUTH_DIR, CLI_AUTH_DIR, ACCOUNTS_DIR, CODEBUDDY_DIR} {
		_ = os.MkdirAll(d, 0o755)
	}
}

func loadConfig() *Config {
	cfgLock.Lock()
	defer cfgLock.Unlock()
	return loadConfigUnlocked()
}

func loadConfigUnlocked() *Config {
	merged := defaultConfig()
	raw, err := os.ReadFile(CONFIG_PATH)
	if err != nil {
		merged.SecretKey = randomHex(32)
		saveConfigUnlocked(merged)
		return merged
	}
	var disk map[string]interface{}
	if json.Unmarshal(raw, &disk) != nil {
		merged.SecretKey = randomHex(32)
		return merged
	}
	if v, ok := disk["password_hash"].(string); ok {
		merged.PasswordHash = v
	}
	if v, ok := disk["secret_key"].(string); ok && v != "" {
		merged.SecretKey = v
	} else {
		merged.SecretKey = randomHex(32)
	}
	if v, ok := disk["notify_enabled"].(bool); ok {
		merged.NotifyEnabled = v
	}
	if sch, ok := disk["schedule"].(map[string]interface{}); ok {
		if v, ok := sch["daily_enabled"].(bool); ok {
			merged.Schedule.DailyEnabled = v
		}
		if v, ok := sch["daily_time"].(string); ok && v != "" {
			merged.Schedule.DailyTime = v
		}
		if v, ok := sch["poll_enabled"].(bool); ok {
			merged.Schedule.PollEnabled = v
		}
		if v, ok := sch["poll_interval_hours"].(float64); ok {
			merged.Schedule.PollIntervalHours = int(v)
		}
	}
	if env, ok := disk["env"].(map[string]interface{}); ok {
		for k, v := range env {
			merged.Env[k] = asString(v)
		}
	}
	if n, ok := disk["notify"].(map[string]interface{}); ok {
		for _, k := range []string{"enabled", "push_poll", "push_manual"} {
			if v, ok := n[k].(bool); ok {
				merged.Notify[k] = v
			}
		}
		if ch, ok := n["channels"].(map[string]interface{}); ok {
			defCh := defaultChannels()
			for name, dc := range defCh {
				incoming, _ := ch[name].(map[string]interface{})
				base := dc.(map[string]interface{})
				for key := range base {
					if v, exists := incoming[key]; exists {
						base[key] = v
					}
				}
				defCh[name] = base
			}
			merged.Notify["channels"] = defCh
		}
	}
	return merged
}

func saveConfigUnlocked(cfg *Config) {
	data, _ := json.MarshalIndent(cfg, "", "  ")
	_ = atomicWrite(CONFIG_PATH, data, 0o600)
}

func saveConfig(cfg *Config) {
	cfgLock.Lock()
	defer cfgLock.Unlock()
	saveConfigUnlocked(cfg)
}

// ---------- 运行状态 ----------

type AppState struct {
	LastDaily  string                 `json:"last_daily"`
	LastPoll   float64                `json:"last_poll"`
	Runs       int                    `json:"runs"`
	LastResult string                 `json:"last_result"`
	LastRun    string                 `json:"last_run"`
	LastAlert  map[string]interface{} `json:"last_alert,omitempty"`
	LastNotify map[string]interface{} `json:"last_notify,omitempty"`
	mu         sync.Mutex
}

func loadState() *AppState {
	raw, err := os.ReadFile(STATE_PATH)
	if err != nil {
		return &AppState{LastDaily: "", LastPoll: 0, Runs: 0}
	}
	var st AppState
	if json.Unmarshal(raw, &st) != nil {
		return &AppState{LastDaily: "", LastPoll: 0, Runs: 0}
	}
	return &st
}

func saveState(st *AppState) {
	data, _ := json.MarshalIndent(st, "", "  ")
	_ = atomicWrite(STATE_PATH, data, 0o644)
}

// ---------- 日志 ----------

func logPath(day string) string {
	if day == "" {
		day = todayStr()
	}
	if !regexDate.MatchString(day) {
		day = todayStr()
	}
	return filepath.Join(LOG_DIR, day+".jsonl")
}

var regexDate = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

func regexDateMatch(day string) bool { return regexDate.MatchString(day) }

var logMu sync.Mutex

func appendLog(record map[string]interface{}) {
	rec := make(map[string]interface{}, len(record)+1)
	for k, v := range record {
		rec[k] = v
	}
	if _, ok := rec["ts"]; !ok {
		rec["ts"] = stampStr()
	}
	line, _ := json.Marshal(rec)
	logMu.Lock()
	defer logMu.Unlock()
	path := logPath("")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	_, _ = f.Write(append(line, '\n'))
	_ = f.Close()
	if cap := logMaxLines(); cap > 0 {
		trimLogFile(path, cap)
	}
}

// trimLogFile 只保留最近 cap 行，避免单日日志文件无限累计。
func trimLogFile(path string, cap int) {
	if cap <= 0 {
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) <= cap {
		return
	}
	kept := strings.Join(lines[len(lines)-cap:], "\n") + "\n"
	_ = atomicWrite(path, []byte(kept), 0o644)
}

func readLogs(day, keyword string, limit int) []map[string]interface{} {
	return readLogsFilter(day, keyword, "", limit)
}

// readLogsFilter 读取日志并按关键词、账号名筛选；账号名为空表示不筛选。
func readLogsFilter(day, keyword, account string, limit int) []map[string]interface{} {
	path := logPath(day)
	raw, err := os.ReadFile(path)
	if err != nil {
		return []map[string]interface{}{}
	}
	lines := strings.Split(string(raw), "\n")
	out := []map[string]interface{}{}
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var item map[string]interface{}
		if json.Unmarshal([]byte(line), &item) != nil {
			continue
		}
		if keyword != "" {
			blob, _ := json.Marshal(item)
			if !strings.Contains(string(blob), keyword) {
				continue
			}
		}
		if account != "" && asString(item["account"]) != account {
			continue
		}
		out = append(out, item)
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	// 倒序
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

func cleanupLogs(keepDays int) int {
	if keepDays <= 0 {
		return 0
	}
	cutoff := localNow().AddDate(0, 0, -keepDays)
	entries, err := os.ReadDir(LOG_DIR)
	if err != nil {
		return 0
	}
	removed := 0
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".jsonl") || len(name) != 15 {
			continue
		}
		day := strings.TrimSuffix(name, ".jsonl")
		if !regexDateMatch(day) {
			continue
		}
		t, err := time.ParseInLocation("2006-01-02", day, localNow().Location())
		if err != nil {
			continue
		}
		if t.Before(cutoff) {
			_ = os.Remove(filepath.Join(LOG_DIR, name))
			removed++
		}
	}
	return removed
}

// ---------- 时间格式化辅助 ----------

var timeLayout = "2006-01-02 15:04:05"

func elapsedSeconds(t time.Time) float64 { return time.Since(t).Seconds() }

// 供 scheduler 使用：解析 HH:MM
func parseHHMM(s string) (int, int, bool) {
	parts := strings.Split(s, ":")
	if len(parts) != 2 {
		return 0, 0, false
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, 0, false
	}
	return h, m, true
}
