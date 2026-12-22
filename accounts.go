package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	accountsVersion = 1
	registryName    = "accounts.json"
)

// registryMu 串行化账号清单的“读取-修改-写回”，多个账号并发执行时不会互相覆盖运行记录。
var registryMu sync.Mutex

var accountNameRE = regexp.MustCompile(`^[0-9A-Za-z一-龥][0-9A-Za-z一-龥._-]{0,31}$`)

// accountEntry 一个登录身份 = 一个账号。扫码或导入成功的凭据直接进入这份清单，签到时按清单逐个执行。
type accountEntry struct {
	Name       string `json:"name"`
	UID        string `json:"uid"`
	Endpoint   string `json:"endpoint"`
	Credential string `json:"credential"`
	BoundAt    string `json:"bound_at"`
	LastRunAt  string `json:"last_run_at"`
	LastResult string `json:"last_result"`
	LastCode   int    `json:"last_code"`
	LastReport string `json:"last_report"`
	Paused     bool   `json:"paused"`
}

type registry struct {
	Version  int            `json:"version"`
	Active   string         `json:"active"`
	Accounts []accountEntry `json:"accounts"`
}

type accountsError struct {
	Result string
	Report string
}

func (e *accountsError) Error() string { return e.Report }
func (e *accountsError) output() map[string]interface{} {
	return map[string]interface{}{"result": e.Result, "report": e.Report, "needs_attention": true}
}

func emptyRegistry() *registry {
	return &registry{Version: accountsVersion, Active: "", Accounts: []accountEntry{}}
}

func registryPath() string { return filepath.Join(ACCOUNTS_DIR, registryName) }

func validAccountName(name string) bool {
	return accountNameRE.MatchString(name)
}

func loadRegistry() (*registry, error) {
	raw, err := os.ReadFile(registryPath())
	if err != nil {
		if os.IsNotExist(err) {
			return emptyRegistry(), nil
		}
		return nil, &accountsError{"ERROR", fmt.Sprintf("账号清单读取失败（%s）", err)}
	}
	var data map[string]interface{}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if dec.Decode(&data) != nil {
		return nil, &accountsError{"ERROR", "账号清单格式无效（不是 JSON 对象）"}
	}
	if asInt(data["version"], -1) != accountsVersion {
		return nil, &accountsError{"ERROR", "账号清单版本不受支持"}
	}
	rawAccounts := asSlice(data["accounts"])
	entries := []accountEntry{}
	names := map[string]bool{}
	for _, item := range rawAccounts {
		m := asMap(item)
		if m == nil {
			return nil, &accountsError{"ERROR", "账号清单格式无效（记录不是对象）"}
		}
		name := asString(m["name"])
		if !validAccountName(name) || names[name] {
			return nil, &accountsError{"ERROR", "账号清单里有无效或重复的账号名"}
		}
		cred := asString(m["credential"])
		if cred == "" || filepath.Base(cred) != cred || strings.ContainsAny(cred, "\\:") || cred == "." || cred == ".." {
			return nil, &accountsError{"ERROR", fmt.Sprintf("账号「%s」的凭据文件名无效", name)}
		}
		names[name] = true
		entries = append(entries, accountEntry{
			Name: name, UID: asString(m["uid"]), Endpoint: asString(m["endpoint"]),
			Credential: cred, BoundAt: asString(m["bound_at"]),
			LastRunAt: asString(m["last_run_at"]), LastResult: asString(m["last_result"]),
			LastCode: asInt(m["last_code"], 0), LastReport: asString(m["last_report"]),
			Paused: asBool(m["paused"]),
		})
	}
	active := asString(data["active"])
	if !names[active] {
		if len(entries) > 0 {
			active = entries[0].Name
		} else {
			active = ""
		}
	}
	return &registry{Version: accountsVersion, Active: active, Accounts: entries}, nil
}

func saveRegistry(reg *registry) error {
	if len(reg.Accounts) > 0 {
		reg.Active = reg.Accounts[0].Name
	} else {
		reg.Active = ""
	}
	data, _ := json.MarshalIndent(reg, "", "  ")
	return atomicWrite(registryPath(), append(data, '\n'), 0o600)
}

func credentialPath(entry accountEntry) string {
	return filepath.Join(ACCOUNTS_DIR, entry.Credential)
}

func credentialFilename(name string) string {
	sum := sha256.Sum256([]byte(name + time.Now().Format(time.RFC3339Nano)))
	return fmt.Sprintf("acct-%s-%s.info", hex.EncodeToString(sum[:])[:20], randomHex(16))
}

func uidHint(uid string) string {
	if uid == "" {
		return ""
	}
	if len(uid) > 8 {
		return uid[:8] + "…"
	}
	return uid
}

func sessionExpired(session map[string]interface{}) string {
	auth := asMap(session["auth"])
	if auth == nil {
		return ""
	}
	ms, ok := asFloat(auth["expiresAt"])
	if !ok || ms <= 0 {
		return ""
	}
	if ms <= float64(time.Now().UnixNano()/1e6) {
		t := time.UnixMilli(int64(ms)).In(time.FixedZone("CST", 8*3600))
		return t.Format("2006-01-02 15:04")
	}
	return ""
}

func expiresText(v interface{}) string {
	ms, ok := asFloat(v)
	if !ok || ms <= 0 {
		return ""
	}
	return time.UnixMilli(int64(ms)).In(time.FixedZone("CST", 8*3600)).Format("2006-01-02 15:04")
}

func daysLeftText(v interface{}) (int, bool) {
	ms, ok := asFloat(v)
	if !ok || ms <= 0 {
		return 0, false
	}
	t := time.UnixMilli(int64(ms)).In(time.FixedZone("CST", 8*3600))
	return int(t.Truncate(24*time.Hour).Sub(localNow().Truncate(24*time.Hour)).Hours() / 24), true
}

func snapshotUsable(entry accountEntry) (string, bool) {
	path := credentialPath(entry)
	if st, err := os.Stat(path); err != nil || st.IsDir() {
		return path, false
	}
	session, err := loadSession(path)
	if err != nil {
		return path, false
	}
	if validateSession(session) != nil {
		return path, false
	}
	if _, err := tokenKind(asMap(session["auth"])["accessToken"]); err != nil {
		return path, false
	}
	if entry.UID != "" && asString(asMap(session["account"])["uid"]) != entry.UID {
		return path, false
	}
	return path, sessionExpired(session) == ""
}

// ---------- 凭据即账号 ----------

// parseCredential 校验一份凭据 JSON，返回解码后的会话、uid、昵称和接口域名。
func parseCredential(raw []byte) (map[string]interface{}, string, string, string, error) {
	var session map[string]interface{}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if dec.Decode(&session) != nil || session == nil {
		return nil, "", "", "", &accountsError{"ERROR", "凭据不是合法 JSON"}
	}
	if validateSession(session) != nil {
		return nil, "", "", "", &accountsError{"ERROR", "这份凭据缺少必要的登录信息"}
	}
	if _, err := tokenKind(asMap(session["auth"])["accessToken"]); err != nil {
		return nil, "", "", "", &accountsError{"ERROR", "这份凭据不能用于登录：" + err.Error()}
	}
	acct := asMap(session["account"])
	nickname := ""
	if acct == nil {
		acct = asMap(session["auth"])
	}
	if acct != nil {
		nickname = asString(acct["nickname"])
	}
	return session, asString(asMap(session["account"])["uid"]), strings.TrimSpace(nickname), sessionEndpoint(session), nil
}

// sanitizeAccountName 把昵称整理成合法账号名；整理不出来返回空串。
func sanitizeAccountName(nick string) string {
	var b strings.Builder
	for _, r := range nick {
		ok := r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || unicode.Is(unicode.Han, r) || r == '.' || r == '_' || r == '-'
		if ok {
			b.WriteRune(r)
		}
		if b.Len() >= 32 {
			break
		}
	}
	name := strings.Trim(b.String(), "._-")
	if !validAccountName(name) {
		return ""
	}
	return name
}

func uniqueAccountName(base string, taken map[string]bool) string {
	if base != "" && !taken[base] {
		return base
	}
	if base == "" {
		base = "账号"
	}
	for i := 2; ; i++ {
		candidate := fmt.Sprintf("%s%d", base, i)
		if len(candidate) <= 32 && !taken[candidate] {
			return candidate
		}
	}
}

// looseCredentialPaths 还没进入账号清单的散落凭据：扫码写出的当前登录态、手工导入的文件。
func looseCredentialPaths() []string {
	_, candidates := findAuthFile()
	seen := map[string]bool{}
	out := []string{}
	for _, p := range candidates {
		if p == "" || seen[p] || strings.HasPrefix(filepath.Base(p), "acct-") {
			continue
		}
		seen[p] = true
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			out = append(out, p)
		}
	}
	return out
}

// adoptLooseCredentials 把散落凭据按 uid 收编进账号清单；清单里已有同一 uid 的只保留一份。
// 收编成功的散落文件会被删除，凭据改存为账号自己的副本。
func adoptLooseCredentials() int {
	registryMu.Lock()
	defer registryMu.Unlock()
	reg, err := loadRegistry()
	if err != nil {
		return 0
	}
	changed := false
	for _, path := range looseCredentialPaths() {
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		_, uid, nickname, endpoint, err := parseCredential(raw)
		if err != nil || uid == "" {
			continue
		}
		if findEntry(reg, "", uid) != nil {
			_ = os.Remove(path)
			continue
		}
		if !addAccount(reg, uid, nickname, endpoint, raw) {
			continue
		}
		_ = os.Remove(path)
		changed = true
	}
	if changed {
		_ = saveRegistry(reg)
	}
	return len(reg.Accounts)
}

func findEntry(reg *registry, name, uid string) *accountEntry {
	for i := range reg.Accounts {
		e := &reg.Accounts[i]
		if name != "" && e.Name == name || uid != "" && e.UID == uid {
			return e
		}
	}
	return nil
}

// addAccount 把一份凭据写进清单（调用方持有 registryMu）。
func addAccount(reg *registry, uid, nickname, endpoint string, raw []byte) bool {
	taken := map[string]bool{}
	for _, a := range reg.Accounts {
		taken[a.Name] = true
	}
	name := uniqueAccountName(sanitizeAccountName(nickname), taken)
	cred := credentialFilename(name)
	target := filepath.Join(ACCOUNTS_DIR, cred)
	if err := atomicWrite(target, raw, 0o600); err != nil {
		return false
	}
	reg.Accounts = append(reg.Accounts, accountEntry{
		Name: name, UID: uid, Endpoint: endpoint, Credential: cred,
		BoundAt: time.Now().Format(time.RFC3339),
	})
	return true
}

// removeLooseForUID 删除与某 uid 对应的散落凭据文件，避免“清除账号”后下次启动又被收编回来。
func removeLooseForUID(uid string) {
	if uid == "" {
		return
	}
	for _, path := range looseCredentialPaths() {
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if _, fileUID, _, _, err := parseCredential(raw); err == nil && fileUID == uid {
			_ = os.Remove(path)
		}
	}
}

// upsertCredential 扫码或导入成功后调用：同一 uid 已在清单里就更新它的凭据（重新登录 / 续期），
// 否则新建一个账号。target 是“重新登录”时指定的账号名；扫码结果若不是同一个 uid，则另建账号而不覆盖。
func upsertCredential(raw []byte, target string) (map[string]interface{}, error) {
	_, uid, nickname, endpoint, err := parseCredential(raw)
	if err != nil {
		return nil, err
	}
	if uid == "" {
		return nil, &accountsError{"ERROR", "凭据里缺少账号 uid"}
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	reg, err := loadRegistry()
	if err != nil {
		return nil, err
	}

	// 优先按 uid 找到已有账号
	existing := findEntry(reg, "", uid)
	note := ""
	if existing == nil && target != "" {
		if te := findEntry(reg, target, ""); te != nil {
			note = fmt.Sprintf("扫码的是另一个账号（uid %s），没有覆盖「%s」，已作为新账号加入", uidHint(uid), target)
		}
	}
	if existing != nil {
		old := credentialPath(*existing)
		cred := credentialFilename(existing.Name)
		target2 := filepath.Join(ACCOUNTS_DIR, cred)
		if err := atomicWrite(target2, raw, 0o600); err != nil {
			return nil, &accountsError{"ERROR", "写入凭据副本失败"}
		}
		existing.Credential = cred
		existing.BoundAt = time.Now().Format(time.RFC3339)
		existing.UID = uid
		existing.Endpoint = endpoint
		if err := saveRegistry(reg); err != nil {
			return nil, &accountsError{"ERROR", "账号清单保存失败，原有凭据未更新"}
		}
		if old != target2 {
			_ = os.Remove(old)
		}
		removeLooseForUID(uid)
		return map[string]interface{}{
			"account": existing.Name, "uid": uidHint(uid), "updated": true,
			"report": fmt.Sprintf("已更新账号「%s」的登录凭据（uid %s）", existing.Name, uidHint(uid)),
		}, nil
	}

	name := ""
	if !addAccount(reg, uid, nickname, endpoint, raw) {
		return nil, &accountsError{"ERROR", "写入凭据副本失败"}
	}
	name = reg.Accounts[len(reg.Accounts)-1].Name
	if err := saveRegistry(reg); err != nil {
		_ = os.Remove(filepath.Join(ACCOUNTS_DIR, reg.Accounts[len(reg.Accounts)-1].Credential))
		return nil, &accountsError{"ERROR", "账号清单保存失败，新账号未加入"}
	}
	removeLooseForUID(uid)
	report := fmt.Sprintf("已加入账号「%s」（uid %s），当前共 %d 个账号，默认参与签到", name, uidHint(uid), len(reg.Accounts))
	if note != "" {
		report = note + "。" + report
	}
	return map[string]interface{}{
		"account": name, "uid": uidHint(uid), "updated": false, "report": report,
	}, nil
}

// accountAction 暂停 / 恢复 / 重命名 / 清除单个账号。
func accountAction(op, name, value string) (map[string]interface{}, error) {
	registryMu.Lock()
	defer registryMu.Unlock()
	name = strings.TrimSpace(name)
	op = strings.TrimSpace(op)
	if op == "" || name == "" {
		return nil, &accountsError{"ERROR", "缺少账号名或操作类型"}
	}
	reg, err := loadRegistry()
	if err != nil {
		return nil, err
	}
	entry := findEntry(reg, name, "")
	if entry == nil {
		return nil, &accountsError{"ERROR", fmt.Sprintf("账号「%s」不存在", name)}
	}
	switch op {
	case "pause":
		if entry.Paused {
			return map[string]interface{}{"account": name, "paused": true, "report": "「" + name + "」本来就处于暂停状态"}, nil
		}
		entry.Paused = true
		if err := saveRegistry(reg); err != nil {
			return nil, &accountsError{"ERROR", "保存失败，暂停未生效"}
		}
		return map[string]interface{}{"account": name, "paused": true, "report": "已暂停「" + name + "」的签到"}, nil
	case "resume":
		if !entry.Paused {
			return map[string]interface{}{"account": name, "paused": false, "report": "「" + name + "」本来就处于参与签到状态"}, nil
		}
		entry.Paused = false
		if err := saveRegistry(reg); err != nil {
			return nil, &accountsError{"ERROR", "保存失败，恢复未生效"}
		}
		return map[string]interface{}{"account": name, "paused": false, "report": "已恢复「" + name + "」的签到"}, nil
	case "rename":
		value = strings.TrimSpace(value)
		if !validAccountName(value) {
			return nil, &accountsError{"ERROR", "账号名无效：只能用中英文、数字、点、下划线、短横线，1-32 个字符"}
		}
		if value == name {
			return map[string]interface{}{"account": name, "report": "名称没有变化"}, nil
		}
		if findEntry(reg, value, "") != nil {
			return nil, &accountsError{"ERROR", fmt.Sprintf("账号名「%s」已被使用", value)}
		}
		old := entry.Name
		entry.Name = value
		if err := saveRegistry(reg); err != nil {
			return nil, &accountsError{"ERROR", "保存失败，名称未修改"}
		}
		return map[string]interface{}{"account": value, "report": "已把「" + old + "」改名为「" + value + "」"}, nil
	case "delete":
		remaining := []accountEntry{}
		uid := entry.UID
		for _, e := range reg.Accounts {
			if e.Name != name {
				remaining = append(remaining, e)
			}
		}
		reg.Accounts = remaining
		if err := saveRegistry(reg); err != nil {
			return nil, &accountsError{"ERROR", "保存失败，账号未删除"}
		}
		_ = os.Remove(credentialPath(*entry))
		removeLooseForUID(uid)
		return map[string]interface{}{
			"account": name, "credential_removed": true,
			"report": fmt.Sprintf("已清除账号「%s」及其凭据，还剩 %d 个账号", name, len(remaining)),
		}, nil
	}
	return nil, &accountsError{"ERROR", "不支持的账号操作"}
}

// accountCheck 对单个账号联网查询一次签到状态，用来确认凭据是否仍然有效。
func accountCheck(name string) runOutcome {
	name = strings.TrimSpace(name)
	if name == "" {
		return runOutcome{1, map[string]interface{}{"result": "ERROR", "report": "缺少账号名"}}
	}
	reg, err := loadRegistry()
	if err != nil {
		return runOutcome{1, map[string]interface{}{"result": "ERROR", "report": err.Error()}}
	}
	entry := findEntry(reg, name, "")
	if entry == nil {
		return runOutcome{1, map[string]interface{}{"result": "ERROR", "report": fmt.Sprintf("账号「%s」不存在", name)}}
	}
	e := *entry
	return runOneContext(newBudget("status", 1), "status", e.Name, credentialPath(e), &e)
}

// hasRunnableAccounts 是否有至少一个未暂停的账号，定时任务以它为前提。
func hasRunnableAccounts() bool {
	reg, err := loadRegistry()
	if err != nil {
		path, _ := findAuthFile()
		return path != ""
	}
	if len(reg.Accounts) == 0 {
		path, _ := findAuthFile()
		return path != ""
	}
	for _, e := range reg.Accounts {
		if !e.Paused {
			return true
		}
	}
	return false
}

// ---------- 执行计划 ----------

// credContext 单账号执行上下文
type credContext struct {
	Label string
	Path  string
	Entry *accountEntry
}

// credentialPlan 决定这一轮跑哪些账号：清单里每个未暂停的登录身份各跑一次；指定账号时只跑那一个（暂停的也照跑，属于手动执行）。
func credentialPlan(explicit string) ([]credContext, []string, error) {
	warnings := []string{}
	explicit = strings.TrimSpace(explicit)
	if explicit != "" {
		if strings.EqualFold(explicit, "current") || strings.EqualFold(explicit, "client") {
			path, _ := findAuthFile()
			if path == "" {
				return nil, warnings, &accountsError{"NO_AUTH", "未找到当前登录凭据，请先扫码登录或导入凭据"}
			}
			return []credContext{{Label: "", Path: path, Entry: nil}}, warnings, nil
		}
		reg, err := loadRegistry()
		if err != nil {
			return nil, warnings, err
		}
		for i := range reg.Accounts {
			if reg.Accounts[i].Name == explicit {
				e := reg.Accounts[i]
				path := credentialPath(e)
				if _, statErr := os.Stat(path); statErr != nil {
					path = ""
				}
				if e.Paused {
					warnings = append(warnings, fmt.Sprintf("账号「%s」已暂停自动签到，本次按手动指定执行", e.Name))
				}
				return []credContext{{Label: e.Name, Path: path, Entry: &e}}, warnings, nil
			}
		}
		return nil, warnings, &accountsError{"ERROR", fmt.Sprintf("账号「%s」不在账号清单里", explicit)}
	}

	reg, err := loadRegistry()
	if err != nil {
		path, _ := findAuthFile()
		if path == "" {
			return nil, warnings, &accountsError{"NO_AUTH", fmt.Sprintf("%s；同时未找到客户端登录凭据", err.Error())}
		}
		warnings = append(warnings, fmt.Sprintf("%s；本次只跑客户端当前登录账号", err.Error()))
		return []credContext{{Label: "", Path: path, Entry: nil}}, warnings, nil
	}
	if len(reg.Accounts) == 0 {
		path, _ := findAuthFile()
		if path == "" {
			return nil, warnings, &accountsError{"NO_AUTH", "还没有任何账号，请在「登录与凭据」页扫码登录"}
		}
		return []credContext{{Label: "", Path: path, Entry: nil}}, warnings, nil
	}

	var contexts []credContext
	pausedNames := []string{}
	for i := range reg.Accounts {
		e := reg.Accounts[i]
		if e.Paused {
			pausedNames = append(pausedNames, "「"+e.Name+"」")
			continue
		}
		path := credentialPath(e)
		if _, statErr := os.Stat(path); statErr != nil {
			path = ""
		}
		ce := e
		contexts = append(contexts, credContext{Label: e.Name, Path: path, Entry: &ce})
	}
	if len(pausedNames) > 0 {
		warnings = append(warnings, fmt.Sprintf("已跳过暂停中的账号：%s", strings.Join(pausedNames, "、")))
	}
	if len(contexts) == 0 {
		return nil, warnings, &accountsError{"PAUSED", "所有账号都已暂停签到，本次不执行"}
	}
	return contexts, warnings, nil
}

// ---------- 展示 ----------

func accountRows() []map[string]interface{} {
	adoptLooseCredentials()
	reg, err := loadRegistry()
	if err != nil {
		return []map[string]interface{}{}
	}
	rows := []map[string]interface{}{}
	for _, e := range reg.Accounts {
		path := credentialPath(e)
		exists := true
		expires := ""
		days := interface{}(nil)
		if st, statErr := os.Stat(path); statErr != nil || st.IsDir() {
			exists = false
		} else if session, err := loadSession(path); err == nil {
			expires = expiresText(asMap(session["auth"])["expiresAt"])
			if d, ok := daysLeftText(asMap(session["auth"])["expiresAt"]); ok {
				days = d
			}
		}
		rows = append(rows, map[string]interface{}{
			"name": e.Name, "uid": uidHint(e.UID), "endpoint": e.Endpoint, "paused": e.Paused,
			"credential_exists": exists, "expires_at": expires, "days_left": days,
			"bound_at": e.BoundAt, "last_run_at": e.LastRunAt, "last_result": e.LastResult,
			"last_report": e.LastReport,
		})
	}
	return rows
}

func listAccounts() map[string]interface{} {
	rows := accountRows()
	paused := 0
	names := []string{}
	for _, r := range rows {
		if r["paused"] == true {
			paused++
		}
		names = append(names, asString(r["name"]))
	}
	report := "还没有任何账号；在「登录与凭据」页扫码登录即可加入"
	if len(rows) > 0 {
		report = fmt.Sprintf("共 %d 个账号：%s", len(rows), strings.Join(names, "，"))
		if paused > 0 {
			report += fmt.Sprintf("（其中 %d 个已暂停）", paused)
		}
	}
	return map[string]interface{}{
		"count": len(rows), "paused": paused, "accounts": rows, "report": report,
	}
}

// accountsSummary 概览与通知用的凭据概况：以最早到期的那份凭据为准。
func accountsSummary() map[string]interface{} {
	rows := accountRows()
	if len(rows) == 0 {
		return map[string]interface{}{"present": false, "count": 0, "paused": 0, "names": "", "uid": "", "format": "", "expires_at": "", "days_left": nil}
	}
	names := []string{}
	paused := 0
	minDays, hasMin := 0, false
	minExpires := ""
	anyMissing := false
	for _, r := range rows {
		names = append(names, asString(r["name"]))
		if r["paused"] == true {
			paused++
		}
		if r["credential_exists"] != true {
			anyMissing = true
		}
		if d, ok := asInt64(r["days_left"]); ok {
			if !hasMin || d < minDays {
				minDays, hasMin = d, true
				minExpires = asString(r["expires_at"])
			}
		}
	}
	var days interface{}
	if hasMin {
		days = minDays
	}
	return map[string]interface{}{
		"present": !anyMissing, "count": len(rows), "paused": paused,
		"names": strings.Join(names, "、"), "uid": strings.Join(names, "、"),
		"format":     fmt.Sprintf("%d 个账号", len(rows)),
		"expires_at": minExpires, "days_left": days,
	}
}

func asInt64(v interface{}) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return int(i), true
		}
	}
	return 0, false
}

func recordAccountRun(name string, out map[string]interface{}, code int, expected *accountEntry) {
	if name == "" || expected == nil {
		return
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	reg, err := loadRegistry()
	if err != nil {
		return
	}
	for i := range reg.Accounts {
		e := &reg.Accounts[i]
		if e.Name == name {
			if e.UID != expected.UID || e.Credential != expected.Credential || e.BoundAt != expected.BoundAt {
				return
			}
			e.LastRunAt = time.Now().Format(time.RFC3339)
			e.LastResult = truncate(asString(out["result"]), 64)
			e.LastCode = code
			e.LastReport = truncate(asString(out["report"]), 300)
			break
		}
	}
	_ = saveRegistry(reg)
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// latestAccountResults 每个账号各自的最近一次结果；暂停的账号保留暂停前的结果。
func latestAccountResults() []map[string]interface{} {
	rows := accountRows()
	logs := readLogsFilter("", "", "", 400)
	for _, r := range rows {
		if asString(r["last_report"]) != "" {
			continue
		}
		for _, item := range logs {
			if asString(item["account"]) == asString(r["name"]) {
				r["last_result"] = item["result"]
				r["last_run_at"] = item["ts"]
				r["last_report"] = item["report"]
				break
			}
		}
	}
	return rows
}
