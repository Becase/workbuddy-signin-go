const $ = (id) => document.getElementById(id);
let DISPLAY_TZ = 'Asia/Shanghai';
let SERVER_TIME_MS = Date.now();
let CURRENT_TAB = 'dashboard';

// 按设置里的时区统一展示时间；后端日志与上游接口的 naive 时间均按北京时间（UTC+8）解释。
function activeTz() {
  try {
    new Intl.DateTimeFormat('en-US', { timeZone: DISPLAY_TZ });
    return DISPLAY_TZ;
  } catch (e) {
    return 'Asia/Shanghai';
  }
}

function formatInstant(date, withSeconds) {
  const parts = new Intl.DateTimeFormat('en-US', {
    timeZone: activeTz(), year: 'numeric', month: '2-digit', day: '2-digit',
    hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23'
  }).formatToParts(date);
  const m = {};
  for (const p of parts) if (p.type !== 'literal') m[p.type] = p.value;
  if (m.hour === '24') m.hour = '00';
  return m.year + '-' + m.month + '-' + m.day + ' ' + m.hour + ':' + m.minute + (withSeconds ? ':' + m.second : '');
}

const TIME_RE = /(\d{4})[-/](\d{2})[-/](\d{2})[T ](\d{2}):(\d{2})(?::(\d{2})(?:\.\d+)?)?(Z|[+-]\d{2}:?\d{2})?/g;

function fmtTime(s) {
  if (s == null) return '';
  return String(s).replace(TIME_RE, (full, y, mo, d, h, mi, sec, off) => {
    let date;
    if (off) {
      const norm = off.toUpperCase() === 'Z' ? 'Z' : (off.length === 6 ? off : off.slice(0, 3) + ':' + off.slice(3));
      date = new Date(y + '-' + mo + '-' + d + 'T' + h + ':' + mi + ':' + (sec || '00') + norm);
    } else {
      date = new Date(y + '-' + mo + '-' + d + 'T' + h + ':' + mi + ':' + (sec || '00') + '+08:00');
    }
    return isNaN(date.getTime()) ? full : formatInstant(date, true);
  });
}
let LOGIN_TIMER = null;
let AUTH_LOGIN_SID = null;
let TASK_TIMER = null;
let REFRESH_TIMER = null;
let LOG_AUTO = true;
let IMPORT_TARGET = '';
let CAPS = [];
let ENV_KEYS = [];

function esc(s) {
  return fmtTime(s == null ? '' : s).replace(/[&<>"']/g, (c) => ({
    '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;'
  })[c]);
}

// 「下次执行」当天只显示时分秒，跨日才显示年月日（按展示时区判断当日）
function fmtNextSchedule(s) {
  if (!s) return '未启用';
  const text = fmtTime(s);
  const m = text.match(/^(\d{4}-\d{2}-\d{2}) (\d{2}:\d{2}:\d{2})(.*)$/);
  if (!m) return text;
  const today = formatInstant(new Date(SERVER_TIME_MS), false).slice(0, 10);
  return (m[1] === today ? '' : m[1] + ' ') + m[2] + m[3];
}

function parseServerTimeMs(s) {
  const m = String(s || '').match(/^(\d{4})[-/](\d{2})[-/](\d{2})[T ](\d{2}):(\d{2})(?::(\d{2}))?(Z|[+-]\d{2}:?\d{2})?$/);
  if (!m) return Date.now();
  const off = m[8];
  const norm = !off ? '+08:00' : (off.toUpperCase() === 'Z' ? 'Z' : (off.length === 6 ? off : off.slice(0, 3) + ':' + off.slice(3)));
  const d = new Date(m[1] + '-' + m[2] + '-' + m[3] + 'T' + m[4] + ':' + m[5] + ':' + (m[6] || '00') + norm);
  return isNaN(d.getTime()) ? Date.now() : d.getTime();
}

async function api(path, opts = {}) {
  const init = { credentials: 'same-origin', ...opts };
  if (init.body && typeof init.body !== 'string') {
    init.headers = { 'Content-Type': 'application/json', ...(init.headers || {}) };
    init.body = JSON.stringify(init.body);
  }
  let res;
  try {
    res = await fetch(path, init);
  } catch (e) {
    return { status: 0, data: { error: '网络不可达' } };
  }
  let data = {};
  try { data = await res.json(); } catch (e) { data = {}; }
  if (res.status === 401 && !path.includes('/api/login') && !path.includes('/api/setup')) {
    showLogin();
  }
  return { status: res.status, data };
}

function setHint(id, text, kind) {
  const el = $(id);
  if (!el) return;
  el.textContent = fmtTime(text || '');
  el.className = 'hint' + (kind ? ' ' + kind : '');
}

function showLayer(which) {
  $('layer-setup').classList.toggle('hidden', which !== 'setup');
  $('layer-login').classList.toggle('hidden', which !== 'login');
  $('app').classList.toggle('hidden', which !== 'app');
}

function showLogin() {
  stopRefresh();
  if ($('layer-import')) $('layer-import').classList.add('hidden');
  showLayer('login');
  $('login-pass').value = '';
  setHint('login-msg', '');
}

function stopRefresh() {
  if (REFRESH_TIMER) { clearInterval(REFRESH_TIMER); REFRESH_TIMER = null; }
  if (TASK_TIMER) { clearInterval(TASK_TIMER); TASK_TIMER = null; }
  if (LOGIN_TIMER) { clearInterval(LOGIN_TIMER); LOGIN_TIMER = null; }
}

function startRefresh() {
  stopRefresh();
  REFRESH_TIMER = setInterval(() => {
    if (CURRENT_TAB === 'dashboard') loadState();
    if (CURRENT_TAB === 'logs' && LOG_AUTO) renderLogs();
    if (CURRENT_TAB === 'auth') renderAuthStatus();
    healthCheck();
  }, 5000);
}

async function healthCheck() {
  const r = await api('/api/health');
  const ok = r.status === 200 && r.data.ok;
  const tz = (ok && r.data.timezone) || DISPLAY_TZ;
  const prevTz = DISPLAY_TZ;
  DISPLAY_TZ = tz;
  document.querySelectorAll('.health-dot').forEach((el) => { el.className = 'dot health-dot ' + (ok ? 'ok' : 'bad'); });
  document.querySelectorAll('.health-text').forEach((el) => { el.textContent = ok ? '容器在线' : '连接失败'; });
  document.querySelectorAll('.health-tz').forEach((el) => { el.textContent = ok ? ('· ' + tz) : ''; });
  if (ok && r.data.time) {
    $('server-time').textContent = fmtTime(r.data.time);
    SERVER_TIME_MS = parseServerTimeMs(r.data.time);
  }
  if (prevTz !== DISPLAY_TZ) {
    loadState();
    if (CURRENT_TAB === 'logs') renderLogs();
    if (CURRENT_TAB === 'auth') renderAuthStatus();
    if (CURRENT_TAB === 'schedule') loadSchedule();
    if (CURRENT_TAB === 'notify') loadNotify();
  }
}

async function boot() {
  const setup = await api('/api/setup/status');
  if (setup.data.need_setup) { showLayer('setup'); return; }
  const st = await api('/api/state');
  if (st.status === 401) { showLogin(); return; }
  showLayer('app');
  await Promise.all([healthCheck(), loadState(), loadCaps(), loadEnv(), loadSchedule(), loadNotify()]);
  switchTab('dashboard');
  startRefresh();
}

async function loadState() {
  const r = await api('/api/state');
  if (r.status !== 200) return;
  const d = r.data;
  const auth = d.auth || {};
  const count = auth.count || 0;
  $('s-auth').textContent = count ? (count + ' 个账号') : '未登录';
  let foot = count ? (auth.names || '') : '请到「登录与凭据」扫码或导入';
  if (auth.paused) foot += '｜暂停 ' + auth.paused;
  if (auth.days_left !== null && auth.days_left !== undefined) {
    if (auth.days_left < 0) foot += '｜凭据已过期，请重新登录';
    else if (auth.days_left <= 7) foot += '｜最早剩 ' + auth.days_left + ' 天';
    else foot += '｜有效期至 ' + (auth.expires_at || '').slice(0, 10);
  }
  $('s-auth-foot').textContent = foot;
  if (auth.days_left !== null && auth.days_left !== undefined && auth.days_left <= 7) {
    $('s-auth-foot').style.color = 'var(--warn, #e0a33e)';
  } else {
    $('s-auth-foot').style.color = '';
  }
  const pill = $('pill-auth');
  pill.textContent = count ? (count + ' 个账号' + (auth.paused ? ' / 暂停 ' + auth.paused : '')) : '缺少登录凭据';
  pill.className = 'pill' + (count ? ' ok' : '');
  const latest = d.latest || {};
  const checkin = d.checkin || {};
  $('s-today').textContent = checkin.result ? resultLabel(checkin.result) : (d.last_result ? '已运行' : '尚无记录');
  $('s-today').title = checkin.result || '';
  $('s-today-foot').textContent = fmtTime(checkin.ts || d.last_run || '等待首次执行');
  $('s-next').textContent = fmtNextSchedule(d.next_schedule);
  $('s-runs').textContent = d.runs || 0;
  $('dash-report').textContent = fmtTime(latest.report || d.last_result || '暂无运行记录');
  $('dash-time').textContent = latest.ts ? ('记录时间 ' + fmtTime(latest.ts)) : '';
  renderAccountResults(d.latest_accounts);
  renderGrowth(d.growth_accounts || (d.growth && d.growth.ts ? [d.growth] : []));
  $('about-kv').innerHTML = kvHtml([
    ['脚本', d.signin_exists ? 'signin.py 已加载' : 'signin.py 缺失'],
    ['登录方式', d.cli_exists ? '容器内扫码登录' : '需导入凭据'],
    ['服务端时间', d.server_time],
    ['通知状态', d.notify_enabled ? '已启用' : '未启用'],
  ]);
}

function renderAccountResults(rows) {
  const box = $('dash-accounts');
  if (!box) return;
  if (!rows || !rows.length) {
    box.innerHTML = '<div class="muted small">还没有账号，去「登录与凭据」扫码登录即可。</div>';
    return;
  }
  let newest = '';
  box.innerHTML = rows.map((a) => {
    const result = a.last_result ? resultLabel(a.last_result) : '尚无记录';
    const cls = (a.last_result === 'ERROR' || a.last_result === 'NO_AUTH' || a.last_result === 'AUTH_ERROR' || a.last_result === 'EXPIRED') ? 'bad'
      : (a.last_result === 'ALREADY' || a.last_result === 'PENDING' || a.last_result === 'OK') ? 'ok' : '';
    if (a.last_run_at && a.last_run_at > newest) newest = a.last_run_at;
    return '<div class="account-result">' +
      '<div class="account-result-top"><b>' + esc(a.name) + '</b>' +
      (a.paused ? ' <span class="tag warn">已暂停</span>' : '') +
      ' <span class="tag ' + cls + '">' + esc(result) + '</span>' +
      '<span class="muted">' + esc(a.last_run_at || '') + '</span></div>' +
      '<div class="account-result-report">' + esc(a.last_report || '暂无运行记录') + '</div></div>';
  }).join('');
  $('dash-time').textContent = newest ? ('记录时间 ' + fmtTime(newest)) : '';
}

function kvHtml(pairs) {
  return pairs.map(([k, v]) => '<div class="k">' + esc(k) + '</div><div class="v">' + esc(v) + '</div>').join('');
}

const RESULT_LABELS = {
  OK: '签到成功',
  OK_NO_OUTPUT: '执行完成',
  PENDING: '今日未签',
  MISSING: '凭据缺失',
  SUCCESS: '执行成功',
  ALREADY: '今日已签',
  GROWTH: '成长中心完成',
  CLAIMED: '奖励已领',
  INACTIVE: '暂无活动',
  NO_AUTH: '未登录',
  AUTH_ERROR: '登录失效',
  AUTH_REJECTED: '凭据被拒',
  AUTH_READY: '凭据可用',
  FORBIDDEN: '无权限',
  TIMEOUT: '执行超时',
  NETWORK: '网络异常',
  ERROR: '执行失败',
  UNKNOWN: '结果未知',
  ALL: '多账号汇总',
  PAUSED: '已暂停',
  NO_ACCOUNTS: '没有可执行账号',
  ACCOUNTS: '账号列表',
  BOUND: '账号已绑定',
  ACTIVE: '已切换账号',
  UNBOUND: '账号已解绑',
  HELP: '帮助信息',
  RUN: '已运行',
};

const ACTION_LABELS = {
  auto: '签到 + 成长',
  silent: '静默签到',
  growth: '成长中心',
  'silent-poll': '轮询补签',
  'silent-growth': '轮询补签',
  status: '查状态',
  doctor: '自检',
  claim: '领签到',
  all: '查并领',
  notify: '推送',
};

const TRIGGER_LABELS = {
  manual: '手动',
  schedule: '定时',
  'schedule-daily': '每日定时',
  'schedule-poll': '定时轮询',
  poll: '轮询',
  web: '网页',
  cli: '命令行',
};

function resultLabel(code) {
  if (!code) return '尚无记录';
  return RESULT_LABELS[code] || code;
}

function triggerLabel(t) {
  if (!t) return '';
  return TRIGGER_LABELS[t] || t;
}

function splitReport(text) {
  return String(text || '')
    .split(/[；;\n]+/)
    .map((s) => s.trim())
    .filter(Boolean);
}

function fmtNum(v) {
  if (v === null || v === undefined || v === '') return '-';
  return String(v);
}

function metricHtml(pairs) {
  return pairs
    .filter(([, v]) => v !== null && v !== undefined && v !== '' && v !== '-')
    .map(([k, v]) => '<div class="metric"><div class="metric-value">' + esc(v) + '</div><div class="metric-label">' + esc(k) + '</div></div>')
    .join('');
}

function listHtml(lines, emptyText) {
  if (!lines.length) return '<li class="muted">' + esc(emptyText) + '</li>';
  return lines.map((s) => '<li>' + esc(s) + '</li>').join('');
}

function growthCardHtml(g) {
  const name = g.account || '未命名账号';
  const metrics = metricHtml([
    ['能量', fmtNum(g.energy)],
    ['连签', g.streak_days === null || g.streak_days === undefined ? '-' : g.streak_days + ' 天'],
    ['积分余额', fmtNum(g.remaining_credits)],
    ['本次获得', g.credits_gained ? '+' + g.credits_gained : ''],
  ]);
  const lines = listHtml(splitReport(g.report), '本轮没有需要处理的事项');
  const expItems = Array.isArray(g.expiring_credits_items) ? g.expiring_credits_items : [];
  const expDetail = expItems.length
    ? '<div class="expiring-detail">' + expItems.slice(0, 8).map((it) =>
      '<div class="expiring-detail-row"><span>' + esc(it.expire) + (it.name ? ' · ' + esc(it.name) : '') + '</span>' +
      '<b>' + esc(it.credits) + ' 积分</b></div>').join('') +
      (expItems.length > 8 ? '<div class="muted">… 另有 ' + (expItems.length - 8) + ' 笔</div>' : '') + '</div>'
    : '';
  const expiring = (g.expiring_credits !== null && g.expiring_credits !== undefined && g.expiring_credits > 0)
    ? '<div class="expiring-credits">' + esc(g.expiring_credits_days || 7) + ' 天内到期积分 <b>' + esc(g.expiring_credits) + '</b>' +
      expDetail + '</div>'
    : '';
  const pending = (g.pending_activities || []).filter((t) => t && t.title);
  const tasks = pending.length
    ? '<div class="sub-head">待完成活动（要做完才会自动发奖）</div><ul class="plain-list">' +
      pending.map((t) => '<li>' + esc(t.title) + (t.reward ? ' <span class="tag">+' + esc(t.reward) + ' 积分</span>' : '') + '</li>').join('') +
      '</ul>'
    : '';
  return '<div class="card growth-card">' +
    '<div class="card-head"><h3>' + esc(name) + '</h3>' +
    '<span class="muted small">' + (g.ts ? '更新于 ' + esc(g.ts) : '') + '</span></div>' +
    (metrics ? '<div class="metric-row">' + metrics + '</div>' : '') +
    expiring +
    '<ul class="plain-list">' + lines + '</ul>' +
    tasks +
    '</div>';
}

function renderGrowth(rows) {
  const box = $('growth-cards');
  if (!box) return;
  const list = Array.isArray(rows) ? rows : [];
  if (!list.length) {
    box.innerHTML = '<div class="card growth-empty">' +
      '<div class="muted small">还没有成长中心记录，点上面「仅成长中心」跑一次就有数据。</div></div>';
    return;
  }
  box.innerHTML = list.map(growthCardHtml).join('');
}

function switchTab(tab) {
  CURRENT_TAB = tab;
  document.querySelectorAll('.nav-item').forEach((b) => b.classList.toggle('active', b.dataset.tab === tab));
  document.querySelectorAll('.page').forEach((p) => p.classList.toggle('hidden', p.id !== 'page-' + tab));
  const titles = {
    dashboard: ['仪表盘', '容器运行状态与最近结果'],
    auth: ['登录与凭据', '扫码登录、账号清单、离线自检'],
    run: ['立即执行', '全部功能做成按钮，点一下就跑'],
    logs: ['运行日志', '按日期、账号查看与导出'],
    schedule: ['定时任务', '每日签到与轮询补签'],
    notify: ['通知', '微信、邮箱、企业微信等多渠道推送'],
    settings: ['设置', '环境变量与访问密码'],
  };
  $('page-title').textContent = titles[tab][0];
  $('page-sub').textContent = titles[tab][1];
  if (tab === 'auth') renderAuthStatus();
  if (tab === 'logs') renderLogs();
  if (tab === 'schedule') loadSchedule();
  if (tab === 'run') renderCaps();
}

function credExpiryText(a) {
  if (!a.expires_at) return '-';
  let text = '至 ' + String(a.expires_at).slice(0, 10);
  if (a.days_left !== null && a.days_left !== undefined) {
    text += a.days_left < 0 ? '（已过期）' : '（剩 ' + a.days_left + ' 天）';
  }
  return text;
}

function accountStatusText(a) {
  if (a.paused) return '已暂停，不参与签到';
  if (a.credential_exists === false) return '凭据缺失';
  return '参与签到';
}

function credListHtml(rows) {
  if (!rows.length) {
    return '<div class="muted small">还没有任何账号：点下方「发起登录（新账号）」扫码，或导入凭据文件。</div>';
  }
  const body = rows.map((a) => {
    let color = '';
    if (a.credential_exists === false || (a.days_left !== null && a.days_left !== undefined && a.days_left < 0)) color = 'var(--bad)';
    else if (a.days_left !== null && a.days_left !== undefined && a.days_left <= 7) color = 'var(--warn)';
    const action = a.paused ? '恢复' : '暂停';
    const result = a.last_result ? resultLabel(a.last_result) : '尚无记录';
    const reportHtml = esc(result) + (a.last_report ? '<br><span class="muted small">' + esc(a.last_report) + '</span>' : '');
    return '<tr>' +
      '<td class="acc-name-cell"><b>' + esc(a.name) + '</b>' + (a.paused ? ' <span class="tag warn">暂停</span>' : '') +
        '<div class="acc-mobile-report">' + reportHtml + '</div></td>' +
      '<td data-label="UID">' + esc(a.uid || '—') + '</td>' +
      '<td data-label="有效期"' + (color ? ' style="color:' + color + '"' : '') + '>' + esc(credExpiryText(a)) + '</td>' +
      '<td data-label="状态">' + esc(accountStatusText(a)) + '</td>' +
      '<td class="wrap col-result">' + reportHtml + '</td>' +
      '<td class="row-actions">' +
        '<button class="btn ghost small" data-acc-action="relogin" data-name="' + esc(a.name) + '">重新登录</button>' +
        '<button class="btn ghost small" data-acc-action="pause" data-name="' + esc(a.name) + '">' + action + '</button>' +
        '<button class="btn danger small" data-acc-action="delete" data-name="' + esc(a.name) + '">清除</button>' +
        '<select class="row-more" data-acc-more="' + esc(a.name) + '" aria-label="其他操作">' +
          '<option value="" disabled selected hidden>其他</option>' +
          '<option value="import">导入凭据</option>' +
          '<option value="check">自检</option>' +
          '<option value="rename">重命名</option>' +
        '</select>' +
      '</td></tr>';
  }).join('');
  return '<div class="table-scroll"><table class="cred-table"><thead><tr><th>名称</th><th>UID</th><th>有效期</th><th>状态</th><th class="col-result">最近结果</th><th>操作</th></tr></thead><tbody>' + body + '</tbody></table></div>';
}

let ACCOUNTS = [];

function fillAccountSelects() {
  const names = ACCOUNTS.map((a) => a.name);
  const runSel = $('run-account');
  if (runSel) {
    const keep = runSel.value;
    runSel.innerHTML = '<option value="">全部账号（一批同时执行）</option>' +
      names.map((n) => '<option value="' + esc(n) + '">' + esc(n) + '</option>').join('');
    runSel.value = names.includes(keep) ? keep : '';
  }
  const logSel = $('log-account');
  if (logSel) {
    const keep = logSel.value;
    logSel.innerHTML = '<option value="">全部账号</option>' +
      names.map((n) => '<option value="' + esc(n) + '">' + esc(n) + '</option>').join('');
    logSel.value = names.includes(keep) ? keep : '';
  }
}

async function renderAuthStatus() {
  const r = await api('/api/auth/status');
  if (r.status !== 200) return;
  ACCOUNTS = Array.isArray(r.data.accounts) ? r.data.accounts : [];
  $('cred-list').innerHTML = credListHtml(ACCOUNTS);
  const a = r.data.auth || {};
  $('auth-summary').textContent = a.count ? (a.names + (a.paused ? '（暂停 ' + a.paused + '）' : '')) : '还没有账号';
  fillAccountSelects();
  document.querySelectorAll('[data-acc-action]').forEach((b) => b.addEventListener('click', () => accountActionClick(b.dataset.accAction, b.dataset.name)));
  document.querySelectorAll('[data-acc-more]').forEach((sel) => sel.addEventListener('change', () => {
    const op = sel.value;
    if (op) accountActionClick(op, sel.dataset.accMore);
    sel.value = '';
  }));
}

function openImport(name) {
  IMPORT_TARGET = name;
  $('import-target-name').textContent = name;
  $('import-text').value = '';
  $('import-file').value = '';
  setHint('import-msg', '');
  $('layer-import').classList.remove('hidden');
}

function closeImport() {
  $('layer-import').classList.add('hidden');
  IMPORT_TARGET = '';
}

async function confirmImport() {
  const content = $('import-text').value.trim();
  if (!content) {
    setHint('import-msg', '请先粘贴凭据内容或选择文件', 'err');
    return;
  }
  setHint('import-msg', '正在导入 ...');
  const r = await api('/api/auth/import', { method: 'POST', body: { content, target: IMPORT_TARGET } });
  if (r.status !== 200) {
    setHint('import-msg', r.data.error || '导入失败', 'err');
    return;
  }
  setHint('import-msg', r.data.report || '导入成功', 'ok');
  const report = r.data.report || '导入成功';
  closeImport();
  setHint('login-status', report, 'ok');
  renderAuthStatus();
  loadState();
}

async function accountActionClick(op, name) {
  if (op === 'relogin') {
    startAuthLogin(name);
    return;
  }
  if (op === 'import') {
    openImport(name);
    return;
  }
  let value = '';
  if (op === 'delete' && !confirm('确定清除账号「' + name + '」及其凭据？清除后需要重新登录。')) return;
  if (op === 'rename') {
    value = prompt('给账号「' + name + '」起个新名字（中英文、数字、点、下划线、短横线，1-32 字符）', name);
    if (value === null) return;
  }
  const r = await api('/api/accounts/action', { method: 'POST', body: { op, name, value } });
  setHint('login-status', r.data.output || r.data.error || '', r.status === 200 ? 'ok' : 'err');
  renderAuthStatus();
  loadState();
}

async function loadCaps() {
  const r = await api('/api/capabilities');
  CAPS = r.data.actions || [];
  renderCaps();
}

function renderCaps() {
  const grid = $('action-grid');
  if (!grid) return;
  grid.innerHTML = CAPS.map((a) =>
    '<button class="action-btn" data-action="' + esc(a.cmd) + '">' +
    '<div class="action-cmd">' + esc(a.title || a.cmd) + '</div>' +
    '<div class="action-desc">' + esc(a.desc) + '</div></button>'
  ).join('');
  grid.querySelectorAll('[data-action]').forEach((b) => b.addEventListener('click', () => runAction(b.dataset.action)));
}

async function runAction(action) {
  const account = ($('run-account') && $('run-account').value.trim()) || '';
  $('run-summary').textContent = '正在执行，请稍候 ...';
  $('run-lines').innerHTML = '';
  $('run-metrics').innerHTML = '';
  $('run-output').textContent = '';
  $('run-status').textContent = '执行中';
  const r = await api('/api/run', { method: 'POST', body: { action, account } });
  if (r.status !== 200) {
    $('run-summary').textContent = r.data.error || '启动失败';
    $('run-status').textContent = '失败';
    return;
  }
  const tid = r.data.task_id;
  if (TASK_TIMER) clearInterval(TASK_TIMER);
  TASK_TIMER = setInterval(async () => {
    const t = await api('/api/task/' + tid);
    if (t.status !== 200) return;
    const d = t.data;
    if (d.status !== 'done') return;
    clearInterval(TASK_TIMER);
    TASK_TIMER = null;
    $('run-status').textContent = d.exit_code === 0 ? '已完成' : '已结束，退出码 ' + d.exit_code;
    $('run-summary').textContent = resultLabel((d.raw || {}).result);
    $('run-lines').innerHTML = listHtml(splitReport(d.report || (d.raw || {}).report), '这条命令没有输出事项');
    $('run-metrics').innerHTML = metricHtmlFromTask(d.action, d.raw || {});
    $('run-output').textContent = fmtTime(JSON.stringify(d.raw || {}, null, 2) || d.stdout || '(无输出)');
    loadState();
  }, 1200);
}

function metricHtmlFromTask(action, raw) {
  if (!raw || typeof raw !== 'object') return '';
  if (Array.isArray(raw.accounts) && raw.accounts.length) {
    return raw.accounts.map((a) => {
      const who = a.account || '账号';
      return metricHtml([
        [who + ' 积分余额', fmtNum(a.remaining_credits)],
        [who + ' 本次获得', a.credits_gained ? '+' + a.credits_gained : ''],
        [who + ' 能量', fmtNum(a.energy)],
      ]);
    }).join('');
  }
  if (raw.energy !== undefined || raw.streak_days !== undefined || raw.remaining_credits !== undefined) {
    return metricHtml([
      ['能量', fmtNum(raw.energy)],
      ['连签', raw.streak_days === null || raw.streak_days === undefined ? '-' : raw.streak_days + ' 天'],
      ['积分余额', fmtNum(raw.remaining_credits)],
      ['本次获得', raw.credits_gained ? '+' + raw.credits_gained : ''],
    ]);
  }
  return '';
}

function renderLoginInfo(d) {
  if (!d || !d.url) return;
  $('login-url').textContent = d.url;
  if (d.qr && !$('qr-wrap').querySelector('svg')) $('qr-wrap').innerHTML = d.qr;
  $('login-open').onclick = () => window.open(d.url, '_blank');
  $('login-copy').onclick = async () => {
    try { await navigator.clipboard.writeText(d.url); setHint('login-status', '链接已复制', 'ok'); } catch (e) { setHint('login-status', '复制失败，请手动选中链接', 'err'); }
  };
}

async function startAuthLogin(target) {
  $('login-panel').classList.remove('hidden');
  $('login-working').classList.remove('hidden');
  $('auth-cancel').classList.remove('hidden');
  $('qr-wrap').innerHTML = '';
  $('login-url').textContent = '';
  $('login-panel').scrollIntoView({ behavior: 'smooth', block: 'start' });
  const what = target ? ('为账号「' + target + '」重新登录') : '发起登录';
  setHint('login-status', what + '：正在生成扫码登录二维码 ...');
  const r = await api('/api/auth/login/start', { method: 'POST', body: { target: target || '' } });
  if (r.status !== 200) { setHint('login-status', r.data.error || '启动失败', 'err'); return; }
  const sid = r.data.id;
  AUTH_LOGIN_SID = sid;
  setHint('login-status', r.data.message || '等待扫码');
  renderLoginInfo(r.data);
  if (LOGIN_TIMER) clearInterval(LOGIN_TIMER);
  LOGIN_TIMER = setInterval(async () => {
    const p = await api('/api/auth/login/poll?id=' + sid);
    if (p.status !== 200) return;
    const d = p.data;
    setHint('login-status', d.message || d.status, d.status === 'success' ? 'ok' : (d.status === 'error' ? 'err' : ''));
    if (['success', 'error', 'expired', 'cancelled'].includes(d.status)) {
      clearInterval(LOGIN_TIMER);
      LOGIN_TIMER = null;
      AUTH_LOGIN_SID = null;
      // 登录已结束：只保留结果提示，收起二维码、授权链接与按钮区。
      $('login-working').classList.add('hidden');
      $('auth-cancel').classList.add('hidden');
      if (d.status === 'success') { renderAuthStatus(); loadState(); }
      return;
    }
    renderLoginInfo(d);
  }, 2000);
}

async function renderLogs() {
  const date = $('log-date').value || '';
  const keyword = $('log-keyword').value.trim();
  const account = $('log-account').value || '';
  const r = await api('/api/logs?date=' + encodeURIComponent(date) + '&keyword=' + encodeURIComponent(keyword) + '&account=' + encodeURIComponent(account));
  if (r.status !== 200) return;
  const days = r.data.days || [];
  const sel = $('log-date');
  const keep = sel.value;
  sel.innerHTML = days.map((d) => '<option value="' + esc(d) + '">' + esc(d) + '</option>').join('') || '<option value="">今日</option>';
  if (keep && days.includes(keep)) sel.value = keep;
  const accSel = $('log-account');
  const accKeep = accSel.value;
  const accNames = r.data.accounts || [];
  accSel.innerHTML = '<option value="">全部账号</option>' + accNames.map((n) => '<option value="' + esc(n) + '">' + esc(n) + '</option>').join('');
  accSel.value = accNames.includes(accKeep) ? accKeep : '';
  const items = r.data.items || [];
  $('log-list').innerHTML = items.length ? items.map((it) => {
    const cls = (it.result === 'ERROR' || it.result === 'NO_AUTH' || it.needs_attention) ? 'bad' :
      (it.result === 'ALREADY' || it.result === 'GROWTH') ? '' : 'ok';
    return '<div class="log-item"><div class="log-top">' +
      '<span class="tag ' + cls + '" title="' + esc(it.result || '') + '">' + esc(it.result ? resultLabel(it.result) : '已运行') + '</span>' +
      '<span class="tag">' + esc(ACTION_LABELS[it.action] || it.action || '') + '</span>' +
      (it.summary ? '<span class="tag">多账号汇总</span>' : '') +
      '<span class="tag">' + esc(triggerLabel(it.trigger)) + '</span>' +
      '<span class="muted">' + esc(it.ts || '') + '</span></div>' +
      '<div class="log-body">' + esc(it.report || '') + '</div>' +
      '<div class="log-meta">退出码 ' + esc(it.exit_code) + (it.account ? ' / 账号 ' + esc(it.account) : '') + '</div></div>';
  }).join('') : '<div class="muted small">这一天还没有日志记录</div>';
}

async function loadSchedule() {
  const r = await api('/api/schedule');
  if (r.status !== 200) return;
  const s = r.data.schedule || {};
  $('sch-daily').checked = !!s.daily_enabled;
  $('sch-time').value = s.daily_time || '00:05';
  $('sch-poll').checked = !!s.poll_enabled;
  $('sch-interval').value = s.poll_interval_hours || 4;
  const st = r.data.state || {};
  $('sch-state').innerHTML = kvHtml([
    ['每日签到', s.daily_enabled ? ('启用 / ' + (s.daily_time || '')) : '停用'],
    ['轮询补签', s.poll_enabled ? ('启用 / 每 ' + s.poll_interval_hours + ' 小时') : '停用'],
    ['上次每日执行', st.last_daily || '尚未执行'],
    ['上次轮询', st.last_poll ? formatInstant(new Date(st.last_poll * 1000), true) : '尚未执行'],
    ['累计运行次数', st.runs || 0],
  ]);
}

async function saveSchedule() {
  const body = {
    daily_enabled: $('sch-daily').checked,
    daily_time: $('sch-time').value,
    poll_enabled: $('sch-poll').checked,
    poll_interval_hours: parseInt($('sch-interval').value || '4', 10),
  };
  const r = await api('/api/schedule', { method: 'POST', body });
  setHint('sch-msg', r.status === 200 ? '已保存，调度线程会在 20 秒内采用新配置' : (r.data.error || '保存失败'), r.status === 200 ? 'ok' : 'err');
  loadSchedule();
  loadState();
}

async function loadEnv() {
  const r = await api('/api/settings');
  if (r.status !== 200) return;
  ENV_KEYS = Object.keys(r.data.env || {});
  const labels = {
    WORKBUDDY_SERVERCHAN_SENDKEY: 'Server酱 SendKey',
    WORKBUDDY_CAMPAIGN_CODES: '活动码（逗号分隔）',
    WORKBUDDY_BUDGET_SECONDS: '单次时间预算（秒）',
    WORKBUDDY_GROWTH_LOG_EMPTY: '轮询空跑也写日志（1 开启）',
    WORKBUDDY_AUTH_FILE: '手动指定凭据路径',
    WORKBUDDY_CREDIT_EXPIRE_DAYS: '快到期积分提醒天数',
    WORKBUDDY_LOG_MAX_LINES: '单日日志条数上限',
    WORKBUDDY_TIMEZONE: '页面显示时区',
  };
  const placeholders = {
    WORKBUDDY_CREDIT_EXPIRE_DAYS: '默认 7，0 关闭提醒',
    WORKBUDDY_LOG_MAX_LINES: '默认 300，0 不限制',
    WORKBUDDY_TIMEZONE: '默认 Asia/Shanghai，如 America/New_York',
  };
  ENV_KEYS = ENV_KEYS.filter((k) => k !== 'WORKBUDDY_SERVERCHAN_SENDKEY');
  $('env-grid').innerHTML = ENV_KEYS.map((k) =>
    '<label>' + esc(labels[k] || k) + '<input data-env="' + esc(k) + '" value="' + esc(r.data.env[k]) +
    '" placeholder="' + esc(placeholders[k] || '留空为默认') + '"></label>'
  ).join('');
}

async function saveEnv() {
  const env = {};
  document.querySelectorAll('[data-env]').forEach((el) => { env[el.dataset.env] = el.value; });
  const r = await api('/api/settings', { method: 'POST', body: { env } });
  setHint('env-msg', r.status === 200 ? '已保存' : (r.data.error || '保存失败'), r.status === 200 ? 'ok' : 'err');
  loadEnv();
  healthCheck();
}

const NOTIFY_SCHEMA = [
  {
    key: 'wecom', title: '企业微信群机器人', desc: '群聊右上角添加机器人，复制 Webhook 地址',
    fields: [{ k: 'webhook', label: 'Webhook 地址', ph: 'https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=...' }],
  },
  {
    key: 'email', title: '邮箱', desc: 'QQ、163、Gmail 都支持，密码填授权码不是登录密码',
    fields: [
      { k: 'host', label: 'SMTP 服务器', ph: 'smtp.qq.com' },
      { k: 'port', label: '端口', ph: '465', type: 'number' },
      { k: 'user', label: '发件邮箱', ph: 'you@qq.com' },
      { k: 'password', label: '授权码', ph: 'SMTP 授权码', type: 'password' },
      { k: 'to', label: '收件邮箱', ph: '多个用逗号分隔' },
      { k: 'ssl', label: '使用 SSL', type: 'checkbox' },
    ],
  },
  {
    key: 'serverchan', title: 'Server酱（微信）', desc: '推送到微信服务号，SendKey 形如 SCT 或 sctp 开头',
    fields: [{ k: 'sendkey', label: 'SendKey', ph: 'SCT... 或 sctp...' }],
  },
  {
    key: 'dingtalk', title: '钉钉群机器人', desc: '安全设置选加签时把密钥一并填上',
    fields: [
      { k: 'webhook', label: 'Webhook 地址', ph: 'https://oapi.dingtalk.com/robot/send?access_token=...' },
      { k: 'secret', label: '加签密钥（可留空）', ph: 'SEC...' , type: 'password' },
    ],
  },
  {
    key: 'bark', title: 'Bark（iPhone）', desc: '装 Bark App，复制设备 Key',
    fields: [
      { k: 'url', label: '服务地址', ph: 'https://api.day.app' },
      { k: 'key', label: '设备 Key', ph: 'App 首页那串 Key' },
    ],
  },
  {
    key: 'telegram', title: 'Telegram', desc: '找 BotFather 建机器人，再把 Chat ID 填上',
    fields: [
      { k: 'token', label: 'Bot Token', ph: '123456:ABC...', type: 'password' },
      { k: 'chat_id', label: 'Chat ID', ph: '你的用户或群 ID' },
    ],
  },
  {
    key: 'webhook', title: '自定义 Webhook', desc: 'POST JSON，字段为 title 和 content，可接自建机器人',
    fields: [{ k: 'url', label: '地址', ph: 'https://example.com/hook' }],
  },
];

let NOTIFY_DATA = null;

async function loadNotify() {
  const r = await api('/api/notify');
  if (r.status !== 200) return;
  NOTIFY_DATA = r.data;
  renderNotify(r.data);
}

function channelCard(schema, conf) {
  const fields = schema.fields.map((f) => {
    const val = conf[f.k] === undefined || conf[f.k] === null ? '' : String(conf[f.k]);
    if (f.type === 'checkbox') {
      return '<label class="switch-row"><input type="checkbox" data-ch="' + schema.key + '" data-field="' + f.k + '"' +
        (conf[f.k] ? ' checked' : '') + '> ' + esc(f.label) + '</label>';
    }
    return '<label>' + esc(f.label) +
      '<input data-ch="' + schema.key + '" data-field="' + f.k + '"' +
      (f.type === 'password' ? ' type="password"' : (f.type === 'number' ? ' type="number"' : '')) +
      ' value="' + esc(val) + '" placeholder="' + esc(f.ph || '') + '" autocomplete="off"></label>';
  }).join('');
  return '<div class="card channel-card">' +
    '<div class="card-head"><h3>' + esc(schema.title) + '</h3>' +
    '<label class="switch-row"><input type="checkbox" data-ch="' + schema.key + '" data-field="enabled"' +
    (conf.enabled ? ' checked' : '') + '> 启用</label></div>' +
    '<p class="muted small">' + esc(schema.desc) + '</p>' +
    '<div class="channel-fields">' + fields + '</div>' +
    '<div class="btn-row"><button class="btn small" data-ch-test="' + schema.key + '">发测试消息</button></div>' +
    '<div class="hint" id="ch-hint-' + schema.key + '"></div>' +
    '</div>';
}

function renderNotify(d) {
  $('notify-enabled').checked = !!d.enabled;
  $('notify-poll').checked = !!d.push_poll;
  $('notify-manual').checked = !!d.push_manual;
  const ch = d.channels || {};
  const on = NOTIFY_SCHEMA.filter((s) => (ch[s.key] || {}).enabled).length;
  $('notify-summary').textContent = on ? (on + ' 个通道已启用') : '还没有启用任何通道';
  $('notify-grid').innerHTML = NOTIFY_SCHEMA.map((s) => channelCard(s, ch[s.key] || {})).join('');
  document.querySelectorAll('[data-ch-test]').forEach((btn) => {
    btn.addEventListener('click', () => testChannel(btn.dataset.chTest));
  });
}

function collectNotify() {
  const channels = {};
  NOTIFY_SCHEMA.forEach((s) => { channels[s.key] = { enabled: false }; });
  document.querySelectorAll('[data-ch]').forEach((el) => {
    const key = el.dataset.ch;
    const field = el.dataset.field;
    if (!channels[key]) channels[key] = {};
    if (el.type === 'checkbox') channels[key][field] = el.checked;
    else channels[key][field] = el.value;
  });
  return {
    enabled: $('notify-enabled').checked,
    push_poll: $('notify-poll').checked,
    push_manual: $('notify-manual').checked,
    channels,
  };
}

async function saveNotify(silent) {
  const r = await api('/api/notify', { method: 'POST', body: collectNotify() });
  if (!silent) {
    setHint('notify-msg', r.status === 200 ? '已保存，新一轮执行后按规则推送' : (r.data.error || '保存失败'),
      r.status === 200 ? 'ok' : 'err');
  }
  if (r.status === 200 && r.data.notify) {
    NOTIFY_DATA = r.data.notify;
    const on = NOTIFY_SCHEMA.filter((s) => (r.data.notify.channels[s.key] || {}).enabled).length;
    $('notify-summary').textContent = on ? (on + ' 个通道已启用') : '还没有启用任何通道';
  }
  return r;
}

async function testChannel(key) {
  const hint = document.getElementById('ch-hint-' + key);
  if (hint) hint.textContent = '正在发送 ...';
  await saveNotify(true);
  const r = await api('/api/notify/test', { method: 'POST', body: { channel: key } });
  const item = (r.data.items || [])[0];
  if (hint) {
    hint.textContent = item ? (item.ok ? '测试消息已发出，去手机或邮箱看看' : ('发送失败：' + item.message)) : (r.data.message || '没有可用的通道');
    hint.className = 'hint' + (item && item.ok ? ' ok' : ' err');
  }
}

async function testAllNotify() {
  await saveNotify(true);
  const r = await api('/api/notify/test', { method: 'POST', body: {} });
  const items = r.data.items || [];
  const text = items.length
    ? items.map((x) => x.name + '：' + (x.ok ? '成功' : '失败 ' + x.message)).join('；')
    : (r.data.message || '没有启用的通道');
  setHint('notify-msg', text, r.data.ok ? 'ok' : 'err');
}

function bindEvents() {
  $('setup-btn').onclick = async () => {
    const p1 = $('setup-pass').value, p2 = $('setup-pass2').value;
    if (p1.length < 6) { setHint('setup-msg', '密码至少 6 位', 'err'); return; }
    if (p1 !== p2) { setHint('setup-msg', '两次输入不一致', 'err'); return; }
    const r = await api('/api/setup', { method: 'POST', body: { password: p1 } });
    if (r.status !== 200) { setHint('setup-msg', r.data.error || '设置失败', 'err'); return; }
    showLayer('app');
    await Promise.all([healthCheck(), loadState(), loadCaps(), loadEnv(), loadSchedule()]);
    switchTab('dashboard');
    startRefresh();
  };
  $('setup-pass2').onkeydown = (e) => { if (e.key === 'Enter') $('setup-btn').click(); };
  $('login-btn').onclick = async () => {
    const r = await api('/api/login', { method: 'POST', body: { password: $('login-pass').value } });
    if (r.status !== 200) { setHint('login-msg', r.data.error || '登录失败', 'err'); return; }
    showLayer('app');
    await Promise.all([healthCheck(), loadState(), loadCaps(), loadEnv(), loadSchedule()]);
    switchTab('dashboard');
    startRefresh();
  };
  $('login-pass').onkeydown = (e) => { if (e.key === 'Enter') $('login-btn').click(); };
  $('logout-btn').onclick = async () => { await api('/api/logout', { method: 'POST', body: {} }); showLogin(); };
  document.querySelectorAll('.nav-item').forEach((b) => b.addEventListener('click', () => switchTab(b.dataset.tab)));

  $('dash-refresh').onclick = loadState;
  document.querySelectorAll('[data-quick]').forEach((b) => b.addEventListener('click', () => {
    switchTab('run');
    runAction(b.dataset.quick);
  }));

  $('auth-refresh').onclick = renderAuthStatus;
  $('auth-start').onclick = () => startAuthLogin('');
  $('import-confirm').onclick = confirmImport;
  $('import-cancel').onclick = closeImport;
  $('import-file').onchange = (e) => {
    const f = e.target.files[0];
    if (!f) return;
    const reader = new FileReader();
    reader.onload = () => { $('import-text').value = reader.result || ''; };
    reader.readAsText(f);
  };
  $('auth-cancel').onclick = async () => {
    if (LOGIN_TIMER) { clearInterval(LOGIN_TIMER); LOGIN_TIMER = null; }
    if (AUTH_LOGIN_SID) {
      await api('/api/auth/login/cancel', { method: 'POST', body: { id: AUTH_LOGIN_SID } });
      AUTH_LOGIN_SID = null;
    }
    $('qr-wrap').innerHTML = '';
    $('login-url').textContent = '';
    $('login-working').classList.add('hidden');
    $('auth-cancel').classList.add('hidden');
    setHint('login-status', '已取消，可以重新发起登录');
  };
  $('auth-doctor').onclick = async () => {
    const r = await api('/api/doctor');
    $('doctor-out').textContent = fmtTime(r.data.output || r.data.error || '无输出');
  };
  $('auth-file').onchange = (e) => {
    const f = e.target.files[0];
    if (!f) return;
    const reader = new FileReader();
    reader.onload = () => { $('auth-import-text').value = reader.result; };
    reader.readAsText(f);
  };
  $('auth-import-btn').onclick = async () => {
    const r = await api('/api/auth/import', { method: 'POST', body: { content: $('auth-import-text').value } });
    setHint('auth-import-msg', r.data.ok ? ('导入成功：' + (r.data.report || r.data.account || '已保存')) : (r.data.error || '导入失败'), r.data.ok ? 'ok' : 'err');
    if (r.data.ok) { renderAuthStatus(); loadState(); }
  };

  $('log-refresh').onclick = renderLogs;
  $('log-keyword').oninput = renderLogs;
  $('log-date').onchange = renderLogs;
  $('log-account').onchange = renderLogs;
  $('log-auto').onclick = () => {
    LOG_AUTO = !LOG_AUTO;
    $('log-auto').textContent = '自动刷新：' + (LOG_AUTO ? '开' : '关');
  };
  $('log-download').onclick = () => {
    const d = $('log-date').value || '';
    window.open('/api/logs/download?date=' + encodeURIComponent(d), '_blank');
  };
  $('log-clear').onclick = async () => {
    if (!confirm('确定清空这一天的日志？')) return;
    await api('/api/logs?date=' + encodeURIComponent($('log-date').value || ''), { method: 'DELETE' });
    renderLogs();
  };

  $('sch-save').onclick = saveSchedule;
  $('notify-save').onclick = saveNotify;
  $('notify-test').onclick = testAllNotify;
  $('env-save').onclick = saveEnv;
  $('pw-save').onclick = async () => {
    const r = await api('/api/password', { method: 'POST', body: { old: $('pw-old').value, new: $('pw-new').value } });
    setHint('pw-msg', r.status === 200 ? '密码已修改' : (r.data.error || '修改失败'), r.status === 200 ? 'ok' : 'err');
    if (r.status === 200) { $('pw-old').value = ''; $('pw-new').value = ''; }
  };
}

bindEvents();
boot();
