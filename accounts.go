package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	accountsVersion = 1
	registryName    = "accounts.json"
	lockName        = ".registry.lock"
)

// registryMu 串行化账号清单的“读取-修改-写回”，多个账号并发执行时不会互相覆盖运行记录。
var registryMu sync.Mutex

var accountNameRE = regexp.MustCompile(`^[0-9A-Za-z一-龥][0-9A-Za-z一-龥._-]{0,31}$`)

type accountEntry struct {
	Name       string `json:"name"`
	UID        string `json:"uid"`
	Endpoint   string `json:"endpoint"`
	Credential string `json:"credential"`
	BoundAt    string `json:"bound_at"`
	LastRunAt  string `json:"last_run_at"`
	LastResult string `json:"last_result"`
	LastCode   int    `json:"last_code"`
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
			LastCode: asInt(m["last_code"], 0),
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
	data, _ := json.MarshalIndent(reg, "", "  ")
	return atomicWrite(registryPath(), append(data, '\n'), 0o600)
}

func credentialPath(entry accountEntry) string {
	path := filepath.Join(ACCOUNTS_DIR, entry.Credential)
	staged := unbindStagedPath(entry)
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if st, err := os.Stat(staged); err == nil && !st.IsDir() {
			return staged
		}
	}
	return path
}

func unbindStagedPath(entry accountEntry) string {
	sum := sha256.Sum256([]byte(entry.Credential))
	return filepath.Join(ACCOUNTS_DIR, ".unbind-"+hex.EncodeToString(sum[:])+".info")
}

func credentialFilename(name string) string {
	sum := sha256.Sum256([]byte(name))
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

// credContext 单账号执行上下文
type credContext struct {
	Label string
	Path  string
	Entry *accountEntry
}

// credentialPlan 决定这一轮跑哪些凭据：账号清单里的每个登录身份各跑一次，同一身份的多份快照只取一份。
func credentialPlan(explicit string) ([]credContext, []string, error) {
	warnings := []string{}
	explicit = strings.TrimSpace(explicit)
	if explicit != "" {
		if strings.EqualFold(explicit, "current") || strings.EqualFold(explicit, "client") {
			path, _ := findAuthFile()
			if path == "" {
				return nil, warnings, &accountsError{"NO_AUTH", "未找到当前登录凭据，请先导入凭据文件"}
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
				return []credContext{{Label: e.Name, Path: credentialPath(e), Entry: &e}}, warnings, nil
			}
		}
		return nil, warnings, &accountsError{"ERROR", fmt.Sprintf("未绑定账号「%s」", explicit)}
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
			return nil, warnings, &accountsError{"NO_AUTH", "未找到 WorkBuddy 登录凭据，请在「登录与凭据」页导入"}
		}
		return []credContext{{Label: "", Path: path, Entry: nil}}, warnings, nil
	}

	entries := reg.Accounts

	// 按 uid 分组
	groups := map[string][]accountEntry{}
	order := []string{}
	for _, e := range entries {
		key := "uid:" + e.UID
		if e.UID == "" {
			key = "name:" + e.Name
		}
		if _, exists := groups[key]; !exists {
			order = append(order, key)
		}
		groups[key] = append(groups[key], e)
	}

	var contexts []credContext
	for _, key := range order {
		group := groups[key]
		// 组内：没跑过的当前账号优先，其余按 last_run_at
		sort.SliceStable(group, func(i, j int) bool {
			a, b := group[i], group[j]
			if a.LastRunAt != b.LastRunAt {
				if a.LastRunAt == "" {
					return true
				}
				if b.LastRunAt == "" {
					return false
				}
				return a.LastRunAt < b.LastRunAt
			}
			if a.LastRunAt == "" {
				if a.Name == reg.Active && b.Name != reg.Active {
					return true
				}
			}
			return false
		})
		var chosen *accountEntry
		var chosenPath string
		var fallback *accountEntry
		var fallbackPath string
		for i := range group {
			e := group[i]
			path, usable := snapshotUsable(e)
			if fallback == nil {
				fe := e
				fallback, fallbackPath = &fe, path
			}
			if usable {
				ce := e
				chosen, chosenPath = &ce, path
				break
			}
		}
		if chosen == nil {
			chosen, chosenPath = fallback, fallbackPath
		}
		if len(group) > 1 {
			var skipped []string
			for _, e := range group {
				if e.Name != chosen.Name {
					skipped = append(skipped, "「"+e.Name+"」")
				}
			}
			warnings = append(warnings, fmt.Sprintf("账号「%s」与%s是同一个登录身份，本次只跑「%s」", chosen.Name, strings.Join(skipped, "、"), chosen.Name))
		}
		finalPath := chosenPath
		if _, err := os.Stat(finalPath); err != nil {
			finalPath = ""
		}
		contexts = append(contexts, credContext{Label: chosen.Name, Path: finalPath, Entry: chosen})
	}
	return contexts, warnings, nil
}

func listAccounts() map[string]interface{} {
	reg, err := loadRegistry()
	if err != nil {
		return map[string]interface{}{"count": 0, "accounts": []interface{}{}, "report": err.Error()}
	}
	rows := []interface{}{}
	for _, e := range reg.Accounts {
		path := credentialPath(e)
		expires := ""
		if session, err := loadSession(path); err == nil {
			expires = expiresText(asMap(session["auth"])["expiresAt"])
		}
		_, existsErr := os.Stat(path)
		rows = append(rows, map[string]interface{}{
			"name": e.Name, "uid": uidHint(e.UID), "endpoint": e.Endpoint,
			"active": e.Name == reg.Active, "credential_exists": existsErr == nil,
			"expires_at": expires, "last_run_at": e.LastRunAt, "last_result": e.LastResult,
		})
	}
	report := "还没有绑定任何账号；先导入凭据，再绑定账号"
	if len(rows) > 0 {
		var names []string
		for _, e := range reg.Accounts {
			n := e.Name
			if e.Name == reg.Active {
				n += "（当前）"
			}
			names = append(names, n)
		}
		report = fmt.Sprintf("已绑定 %d 个账号：%s", len(rows), strings.Join(names, "，"))
	}
	return map[string]interface{}{
		"count": len(rows), "active": reg.Active, "accounts": rows,
		"directory": ACCOUNTS_DIR, "report": report,
	}
}

// credentialInventory 列出全部凭据：已绑定账号，加上当前登录态和导入的凭据文件。
func credentialInventory() []map[string]interface{} {
	rows := []map[string]interface{}{}
	reg, regErr := loadRegistry()
	boundByUID := map[string]string{}
	if regErr == nil {
		for _, e := range reg.Accounts {
			if e.UID != "" {
				boundByUID[e.UID] = e.Name
			}
		}
	}

	// 当前登录态 + 导入的凭据文件
	seen := map[string]bool{}
	_, candidates := findAuthFile()
	for _, p := range candidates {
		if p == "" || seen[p] {
			continue
		}
		if st, err := os.Stat(p); err != nil || st.IsDir() {
			continue
		}
		seen[p] = true
		info := credentialInfo(p)
		uid := asString(info["uid"])
		source := "导入"
		if p == CLI_AUTH_FILE {
			source = "当前登录态"
		}
		status := "未绑定，签到时不执行"
		if name := boundByUID[uid]; name != "" {
			status = "已绑定为「" + name + "」"
		}
		rows = append(rows, map[string]interface{}{
			"kind": "file", "name": "-", "source": source, "uid": uidHint(uid),
			"expires_at": info["expires_at"], "days_left": info["days_left"],
			"status": status, "file": filepath.Base(p),
		})
	}

	// 已绑定账号
	if regErr == nil {
		for _, e := range reg.Accounts {
			path := credentialPath(e)
			_, statErr := os.Stat(path)
			exists := statErr == nil
			status := "参与签到"
			switch {
			case !exists:
				status = "凭据文件缺失"
			case e.Name == reg.Active:
				status = "当前账号，参与签到"
			}
			row := map[string]interface{}{
				"kind": "account", "name": e.Name, "source": "已绑定账号", "uid": uidHint(e.UID),
				"expires_at": "", "days_left": nil, "status": status,
				"file": filepath.Base(path), "active": e.Name == reg.Active,
				"credential_exists": exists, "last_run_at": e.LastRunAt, "last_result": e.LastResult,
			}
			if exists {
				info := credentialInfo(path)
				row["expires_at"] = info["expires_at"]
				row["days_left"] = info["days_left"]
			}
			rows = append(rows, row)
		}
	}
	return rows
}

func bindAccount(name, source string, force bool) (map[string]interface{}, error) {
	registryMu.Lock()
	defer registryMu.Unlock()
	if !validAccountName(name) {
		return nil, &accountsError{"ERROR", "账号名无效：只能用中英文、数字、点、下划线、短横线，1-32 个字符"}
	}
	if strings.EqualFold(name, "current") || strings.EqualFold(name, "client") {
		return nil, &accountsError{"ERROR", "「" + name + "」是保留名"}
	}
	path := strings.TrimSpace(source)
	if path == "" {
		path, _ = findAuthFile()
	}
	if path == "" {
		return nil, &accountsError{"NO_AUTH", "未找到当前登录凭据，请先导入凭据文件或用 --from 指定"}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, &accountsError{"ERROR", "读取凭据文件失败"}
	}
	var session map[string]interface{}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if dec.Decode(&session) != nil {
		return nil, &accountsError{"ERROR", "凭据文件不是合法 JSON"}
	}
	if validateSession(session) != nil {
		return nil, &accountsError{"ERROR", "这份凭据不能用来绑定账号"}
	}
	if _, err := tokenKind(asMap(session["auth"])["accessToken"]); err != nil {
		return nil, &accountsError{"ERROR", "这份凭据不能用来绑定账号：" + err.Error()}
	}
	uid := asString(asMap(session["account"])["uid"])
	endpoint := sessionEndpoint(session)

	reg, err := loadRegistry()
	if err != nil {
		return nil, err
	}
	var previous *accountEntry
	for i := range reg.Accounts {
		other := reg.Accounts[i]
		if other.Name == name {
			previous = &other
			if !force {
				return nil, &accountsError{"ERROR", fmt.Sprintf("账号「%s」已绑定；要更新凭据请加 --force", name)}
			}
		} else if other.UID == uid && !force {
			return nil, &accountsError{"ERROR", fmt.Sprintf("该登录账号已绑定为「%s」；如需重复绑定请加 --force", other.Name)}
		}
	}
	cred := credentialFilename(name)
	target := filepath.Join(ACCOUNTS_DIR, cred)
	if err := atomicWrite(target, raw, 0o600); err != nil {
		return nil, &accountsError{"ERROR", "写入凭据副本失败"}
	}
	entry := accountEntry{
		Name: name, UID: uid, Endpoint: endpoint, Credential: cred,
		BoundAt: time.Now().Format(time.RFC3339),
	}
	accounts := []accountEntry{}
	for _, a := range reg.Accounts {
		if a.Name != name {
			accounts = append(accounts, a)
		}
	}
	accounts = append(accounts, entry)
	reg.Accounts = accounts
	if reg.Active == "" {
		reg.Active = name
	}
	if err := saveRegistry(reg); err != nil {
		_ = os.Remove(target)
		return nil, &accountsError{"ERROR", "绑定未提交，原有账号未更新"}
	}
	if previous != nil {
		old := credentialPath(*previous)
		if old != target {
			_ = os.Remove(old)
		}
	}
	return map[string]interface{}{
		"account": name, "uid": uidHint(uid), "endpoint": endpoint,
		"credential": target, "active": reg.Active,
		"report": fmt.Sprintf("已绑定账号「%s」（uid %s），当前共 %d 个账号", name, uidHint(uid), len(accounts)),
	}, nil
}

func useAccount(name string) (map[string]interface{}, error) {
	registryMu.Lock()
	defer registryMu.Unlock()
	reg, err := loadRegistry()
	if err != nil {
		return nil, err
	}
	found := false
	for _, e := range reg.Accounts {
		if e.Name == name {
			found = true
		}
	}
	if !found {
		return nil, &accountsError{"ERROR", fmt.Sprintf("未绑定账号「%s」", name)}
	}
	reg.Active = name
	if err := saveRegistry(reg); err != nil {
		return nil, &accountsError{"ERROR", "切换账号失败"}
	}
	return map[string]interface{}{"account": name, "active": name, "report": "当前账号已切换为「" + name + "」"}, nil
}

func unbindAccount(name string) (map[string]interface{}, error) {
	registryMu.Lock()
	defer registryMu.Unlock()
	reg, err := loadRegistry()
	if err != nil {
		return nil, err
	}
	var target *accountEntry
	for i := range reg.Accounts {
		if reg.Accounts[i].Name == name {
			e := reg.Accounts[i]
			target = &e
			break
		}
	}
	if target == nil {
		return nil, &accountsError{"ERROR", fmt.Sprintf("未绑定账号「%s」", name)}
	}
	remaining := []accountEntry{}
	for _, e := range reg.Accounts {
		if e.Name != name {
			remaining = append(remaining, e)
		}
	}
	reg.Accounts = remaining
	if reg.Active == name {
		if len(remaining) > 0 {
			reg.Active = remaining[0].Name
		} else {
			reg.Active = ""
		}
	}
	if err := saveRegistry(reg); err != nil {
		return nil, &accountsError{"ERROR", "解绑失败"}
	}
	_ = os.Remove(credentialPath(*target))
	_ = os.Remove(unbindStagedPath(*target))
	return map[string]interface{}{
		"account": name, "credential_removed": true, "active": reg.Active,
		"report": fmt.Sprintf("已解绑账号「%s」，还剩 %d 个账号", name, len(remaining)),
	}, nil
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

var _ = errors.New
