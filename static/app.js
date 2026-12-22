const $ = (id) => document.getElementById(id);
let CURRENT_TAB = 'dashboard';
let LOGIN_TIMER = null;
let AUTH_LOGIN_SID = null;
let TASK_TIMER = null;
let REFRESH_TIMER = null;
let LOG_AUTO = true;
let CAPS = [];
let ENV_KEYS = [];

function esc(s) {
  return String(s == null ? '' : s).replace(/[&<>"']/g, (c) => ({
    '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;'
  })[c]);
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
  el.textContent = text || '';
  el.className = 'hint' + (kind ? ' ' + kind : '');
}

function showLayer(which) {
  $('layer-setup').classList.toggle('hidden', which !== 'setup');
  $('layer-login').classList.toggle('hidden', which !== 'login');
  $('app').classList.toggle('hidden', which !== 'app');
}

function showLogin() {
  stopRefresh();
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
  $('health-dot').className = 'dot ' + (ok ? 'ok' : 'bad');
  $('health-text').textContent = ok ? '容器在线' : '连接失败';
  if (ok) $('server-time').textContent = r.data.time;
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
  $('s-auth').textContent = auth.present ? '已就绪' : '未登录';
  let foot = auth.present ? (auth.format + (auth.uid ? ' / ' + auth.uid : '')) : '请到登录页完成授权';
  if (auth.present && auth.days_left !== null && auth.days_left !== undefined) {
    if (auth.days_left < 0) foot += '｜凭据已过期，请重新登录';
    else if (auth.days_left <= 7) foot += '｜仅剩 ' + auth.days_left + ' 天，请尽快重新登录';
    else foot += '｜有效期至 ' + (auth.expires_at || '').slice(0, 10);
  }
  $('s-auth-foot').textContent = foot;
  if (auth.present && auth.days_left !== null && auth.days_left !== undefined && auth.days_left <= 7) {
    $('s-auth-foot').style.color = 'var(--warn, #e0a33e)';
  } else {
    $('s-auth-foot').style.color = '';
  }
  const pill = $('pill-auth');
  pill.textContent = auth.present ? '凭据正常' : '缺少登录凭据';
  pill.className = 'pill' + (auth.present ? ' ok' : '');
  const latest = d.latest || {};
  const checkin = d.checkin || {};
  $('s-today').textContent = checkin.result ? resultLabel(checkin.result) : (d.last_result ? '已运行' : '尚无记录');
  $('s-today').title = checkin.result || '';
  $('s-today-foot').textContent = checkin.ts || d.last_run || '等待首次执行';
  $('s-next').textContent = d.next_schedule || '未启用';
  $('s-runs').textContent = d.runs || 0;
  $('dash-report').textContent = latest.report || d.last_result || '暂无运行记录';
  $('dash-time').textContent = latest.ts ? ('记录时间 ' + latest.ts) : '';
  renderGrowth(d.growth);
  $('about-kv').innerHTML = kvHtml([
    ['脚本', d.signin_exists ? 'signin.py 已加载' : 'signin.py 缺失'],
    ['登录方式', d.cli_exists ? '容器内扫码登录' : '需导入凭据'],
    ['服务端时间', d.server_time],
    ['通知状态', d.notify_enabled ? '已启用' : '未启用'],
  ]);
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

function renderGrowth(g) {
  const metrics = $('growth-metrics');
  const lines = $('growth-lines');
  const tasks = $('growth-tasks');
  const head = $('growth-task-head');
  if (!g || !g.ts) {
    $('growth-time').textContent = '';
    metrics.innerHTML = '';
    lines.innerHTML = '<li class="muted">还没有成长中心记录，点上面「仅成长中心」跑一次就有数据。</li>';
    head.classList.add('hidden');
    tasks.innerHTML = '';
    return;
  }
  $('growth-time').textContent = '更新于 ' + g.ts;
  metrics.innerHTML = metricHtml([
    ['能量', fmtNum(g.energy)],
    ['连签', g.streak_days === null || g.streak_days === undefined ? '-' : g.streak_days + ' 天'],
    ['积分余额', fmtNum(g.remaining_credits)],
    ['本次获得', g.credits_gained ? '+' + g.credits_gained : ''],
  ]);
  lines.innerHTML = listHtml(splitReport(g.report), '本轮没有需要处理的事项');
  const pending = (g.pending_activities || []).filter((t) => t && t.title);
  if (pending.length) {
    head.classList.remove('hidden');
    head.textContent = '待完成活动（要做完才会自动发奖）';
    tasks.innerHTML = pending
      .map((t) => '<li>' + esc(t.title) + (t.reward ? ' <span class="tag">+' + esc(t.reward) + ' 积分</span>' : '') + '</li>')
      .join('');
  } else {
    head.classList.add('hidden');
    tasks.innerHTML = '';
  }
}

function switchTab(tab) {
  CURRENT_TAB = tab;
  document.querySelectorAll('.nav-item').forEach((b) => b.classList.toggle('active', b.dataset.tab === tab));
  document.querySelectorAll('.page').forEach((p) => p.classList.toggle('hidden', p.id !== 'page-' + tab));
  const titles = {
    dashboard: ['仪表盘', '容器运行状态与最近结果'],
    auth: ['登录与凭据', '扫码登录、全部账号与凭据、离线自检'],
    run: ['立即执行', '全部功能做成按钮，点一下就跑'],
    accounts: ['多账号', '绑定、切换与解绑'],
    logs: ['运行日志', '按日期查看、筛选与导出'],
    schedule: ['定时任务', '每日签到与轮询补签'],
    notify: ['通知', '微信、邮箱、企业微信等多渠道推送'],
    settings: ['设置', '环境变量与访问密码'],
  };
  $('page-title').textContent = titles[tab][0];
  $('page-sub').textContent = titles[tab][1];
  if (tab === 'auth') renderAuthStatus();
  if (tab === 'accounts') renderAccounts();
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

function credListHtml(rows) {
  if (!rows.length) {
    return '<div class="muted small">还没有任何凭据：点下方「发起登录」扫码，或导入凭据文件。</div>';
  }
  const body = rows.map((a) => {
    let color = '';
    if (a.credential_exists === false || (a.days_left !== null && a.days_left !== undefined && a.days_left < 0)) color = 'var(--bad)';
    else if (a.days_left !== null && a.days_left !== undefined && a.days_left <= 7) color = 'var(--warn)';
    return '<tr>' +
      '<td>' + (a.kind === 'account' ? '<b>' + esc(a.name) + '</b>' : '—') + '</td>' +
      '<td>' + esc(a.source) + '</td>' +
      '<td>' + esc(a.uid || '—') + '</td>' +
      '<td' + (color ? ' style="color:' + color + '"' : '') + '>' + esc(credExpiryText(a)) + '</td>' +
      '<td>' + esc(a.status) + '</td>' +
      '<td class="wrap">' + esc(a.file || '—') + '</td>' +
      '</tr>';
  }).join('');
  return '<table class="cred-table"><thead><tr><th>名称</th><th>来源</th><th>UID</th><th>有效期</th><th>状态</th><th>凭据文件</th></tr></thead><tbody>' + body + '</tbody></table>';
}

async function renderAuthStatus() {
  const r = await api('/api/auth/status');
  if (r.status !== 200) return;
  const a = r.data.auth || {};
  const rows = Array.isArray(r.data.credentials) ? r.data.credentials : [];
  $('cred-list').innerHTML = credListHtml(rows) +
    '<div class="muted small" style="margin-top:10px">签到时执行的是「已绑定账号」。新扫码或导入的凭据，要先到「多账号」页绑定，才会参与签到。</div>';
  $('auth-kv').innerHTML = kvHtml([
    ['凭据状态', a.present ? '已写入' : '未找到'],
    ['格式', a.format || '-'],
    ['账号标识', a.uid || '-'],
    ['有效期', a.expires_at ? (a.expires_at + (a.days_left !== null && a.days_left !== undefined ? '（剩 ' + a.days_left + ' 天）' : '')) : '-'],
    ['文件', a.path || '-'],
    ['大小', a.size ? a.size + ' 字节' : '-'],
    ['登录方式', r.data.cli_exists ? '容器内扫码登录' : '需导入凭据'],
  ]);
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
    $('run-output').textContent = JSON.stringify(d.raw || {}, null, 2) || d.stdout || '(无输出)';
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

async function startAuthLogin() {
  $('login-panel').classList.remove('hidden');
  $('qr-wrap').innerHTML = '';
  $('login-url').textContent = '';
  setHint('login-status', '正在生成扫码登录二维码 ...');
  const r = await api('/api/auth/login/start', { method: 'POST', body: {} });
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
    renderLoginInfo(d);
    if (['success', 'error', 'expired', 'cancelled'].includes(d.status)) {
      clearInterval(LOGIN_TIMER);
      LOGIN_TIMER = null;
      AUTH_LOGIN_SID = null;
      if (d.status === 'success') { renderAuthStatus(); loadState(); }
    }
  }, 2000);
}

async function renderAccounts() {
  const r = await api('/api/accounts');
  const out = $('acc-output');
  if (r.status !== 200) {
    out.textContent = r.data.error || '查询失败';
    return;
  }
  // Go 版直接返回结构化对象；同时兼容旧版 { ok, output: "<json>" } 格式。
  let data = r.data;
  if (data && typeof data.output === 'string') {
    try { data = JSON.parse(data.output); } catch (e) { data = null; }
  }
  if (!data || !Array.isArray(data.accounts)) {
    out.textContent = (r.data && r.data.output) || '查询失败';
    return;
  }
  const accounts = data.accounts;
  const active = data.active || '';
  if (!accounts.length) {
    out.textContent = '还没有绑定任何账号。\n当前登录态已经可用，给账号起个名字，点下面「绑定当前登录态」就能存下来。绑定的账号会在签到时一批同时执行。';
    return;
  }
  const rows = [];
  rows.push('已绑定 ' + accounts.length + ' 个账号，当前账号：' + (active || '未指定') + '（签到时全部账号同时执行）');
  accounts.forEach((a) => {
    if (typeof a === 'string') {
      rows.push('· ' + a + (a === active ? '（当前）' : ''));
      return;
    }
    const name = a.name || a.label || '';
    if (!name) return;
    const bits = [];
    if (name === active) bits.push('当前');
    if (a.uid) bits.push('UID ' + a.uid);
    if (a.expires_at) bits.push('有效期至 ' + a.expires_at.slice(0, 10));
    if (a.credential_exists === false) bits.push('凭据文件缺失');
    rows.push('· ' + name + (bits.length ? '（' + bits.join('，') + '）' : ''));
  });
  if (data.report) rows.push('', data.report);
  out.textContent = rows.join('\n');
}

async function accAction(op) {
  const name = $('acc-name').value.trim();
  const r = await api('/api/accounts/action', { method: 'POST', body: { op, name } });
  setHint('acc-msg', r.data.output || r.data.error || '', r.data.ok ? 'ok' : 'err');
  renderAccounts();
}

async function renderLogs() {
  const date = $('log-date').value || '';
  const keyword = $('log-keyword').value.trim();
  const r = await api('/api/logs?date=' + encodeURIComponent(date) + '&keyword=' + encodeURIComponent(keyword) + '&limit=300');
  if (r.status !== 200) return;
  const days = r.data.days || [];
  const sel = $('log-date');
  const keep = sel.value;
  sel.innerHTML = days.map((d) => '<option value="' + esc(d) + '">' + esc(d) + '</option>').join('') || '<option value="">今日</option>';
  if (keep && days.includes(keep)) sel.value = keep;
  const items = r.data.items || [];
  $('log-list').innerHTML = items.length ? items.map((it) => {
    const cls = (it.result === 'ERROR' || it.result === 'NO_AUTH' || it.needs_attention) ? 'bad' :
      (it.result === 'ALREADY' || it.result === 'GROWTH') ? '' : 'ok';
    return '<div class="log-item"><div class="log-top">' +
      '<span class="tag ' + cls + '" title="' + esc(it.result || '') + '">' + esc(it.result ? resultLabel(it.result) : '已运行') + '</span>' +
      '<span class="tag">' + esc(ACTION_LABELS[it.action] || it.action || '') + '</span>' +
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
    ['上次轮询', st.last_poll ? new Date(st.last_poll * 1000).toLocaleString('zh-CN') : '尚未执行'],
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
  };
  ENV_KEYS = ENV_KEYS.filter((k) => k !== 'WORKBUDDY_SERVERCHAN_SENDKEY');
  $('env-grid').innerHTML = ENV_KEYS.map((k) =>
    '<label>' + esc(labels[k] || k) + '<input data-env="' + esc(k) + '" value="' + esc(r.data.env[k]) + '" placeholder="留空为默认"></label>'
  ).join('');
}

async function saveEnv() {
  const env = {};
  document.querySelectorAll('[data-env]').forEach((el) => { env[el.dataset.env] = el.value; });
  const r = await api('/api/settings', { method: 'POST', body: { env } });
  setHint('env-msg', r.status === 200 ? '已保存' : (r.data.error || '保存失败'), r.status === 200 ? 'ok' : 'err');
  loadEnv();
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
  $('auth-start').onclick = startAuthLogin;
  $('auth-cancel').onclick = async () => {
    if (LOGIN_TIMER) { clearInterval(LOGIN_TIMER); LOGIN_TIMER = null; }
    if (AUTH_LOGIN_SID) {
      await api('/api/auth/login/cancel', { method: 'POST', body: { id: AUTH_LOGIN_SID } });
      AUTH_LOGIN_SID = null;
    }
    $('login-panel').classList.add('hidden');
  };
  $('auth-doctor').onclick = async () => {
    const r = await api('/api/doctor');
    $('doctor-out').textContent = r.data.output || r.data.error || '无输出';
  };
  $('auth-clear').onclick = async () => {
    if (!confirm('确定删除当前凭据？删除后需要重新登录。')) return;
    const r = await api('/api/auth', { method: 'DELETE' });
    setHint('login-status', r.data.ok ? ('已删除 ' + (r.data.removed || []).length + ' 个凭据文件') : '删除失败', 'ok');
    renderAuthStatus(); loadState();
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
    setHint('auth-import-msg', r.data.ok ? ('导入成功：' + (r.data.file || '已保存')) : (r.data.error || '导入失败'), r.data.ok ? 'ok' : 'err');
    if (r.data.ok) { renderAuthStatus(); loadState(); }
  };

  $('acc-refresh').onclick = renderAccounts;
  document.querySelectorAll('[data-acc]').forEach((b) => b.addEventListener('click', () => accAction(b.dataset.acc)));

  $('log-refresh').onclick = renderLogs;
  $('log-keyword').oninput = renderLogs;
  $('log-date').onchange = renderLogs;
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
