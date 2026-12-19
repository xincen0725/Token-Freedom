let DATA = null;
let ACTIVE = null;
let METRICS = null;
let EGRESS = null;
let LOGS = null;
let SETTINGS = null;
//: Which settings group is visible.  "" = every card.  Persisted across the
//: 15 s poll by being a global: renderSettings() rebuilds the DOM from scratch
//: and reapplies the filter, so the operator's choice survives a repaint.
let SETTINGS_GROUP = "";
let REQUESTS = [];
let OVERVIEW_SIG = "";
let METRICS_SIG = "";
let USAGE = null;
let USAGE_SIG = "";
let USAGE_RANGE = "today";
let USAGE_ACCOUNTS = {};
let USAGE_ACCOUNTS_LOADED = false;
// When USAGE_ACCOUNTS was filled. The account board polls, so the map needs a
// TTL of its own -- but a *separate* one from the usage page's range selector.
let USAGE_ACCOUNTS_AT = 0;
// Which platform the limit board is filtered to; "" means every platform.
let LIMITS_PLATFORM = "";
// Which platform the egress board's account table is filtered to.
let EGRESS_PLATFORM = "";





const REALM_LABELS = { intl: "国际版", cn: "国内版", unknown: "未标注" };

const PLATFORM_LABELS = {
  qoder: "Qoder", orca: "OrcaTerm", trae: "Trae",
  workbuddy: "WorkBuddy", zcode: "ZCode", kiro: "Kiro",
  cursor: "Cursor", minimax: "MiniMax",
};

//: Platforms that keep memory in files the client reads back, so a maintenance
//: instruction has somewhere to land.  Mirrors `MEMORY_LAYOUTS` on the backend
//: -- and unlike a hand-kept list it can only disagree by being edited here,
//: which is why the panel also prints what the backend actually resolved.
//:
//: Trae and MiniMax sit in the no-memory list on purpose: Trae injects chat
//: memory server-side and MiniMax keeps runtime state in SQLite, so neither has
//: an AGENTS.md/MEMORY.md a model could append to.  Telling them to write
//: `.workbuddy/memory` is the concrete form of "every client's memory ends up in
//: WorkBuddy's folder".
const MEMORY_PLATFORMS = ["workbuddy", "zcode", "qoder"];
const NO_MEMORY_PLATFORMS = ["cursor", "kiro", "orca", "trae", "minimax"];

//: Which routes a setting actually reaches.
//:
//: The four rows sat side by side with no scope label, so an operator reading
//: the page had no way to tell that 工具名大小写 only touches OrcaTerm while
//: 行为规则 touches every route.  Two of them silently did nothing on an
//: external route, which reads as a broken switch rather than as a scope.
//:
//: ``external`` means "reaches console-owned routes too".  Everything else is
//: adapter-side and therefore native-only.










// ---------------------------------------------------------------------------
// 搜索服务（Tavily key 池）
//
// 数据来源两个，**故意并排而不是合并**：
//   官方 GET https://api.tavily.com/usage —— 账号级真实用量（2026-12-14 实测，
//     探过的 /v1/usage、/account、/limits 全 404，POST 是 405）
//   本地 data/tavily-usage.json —— 我们这一侧发出去的请求数
// 官方比本地多，说明这个 key 还在别处被用，池子的「剩余」会算得过于乐观。
// 这个差异本身就是信号，归一化掉就看不见了。
// ---------------------------------------------------------------------------

let TAVILY = null;



function tavilyBar(row) {
  const official = row.official || {};
  if (!official.ok) {
    return '<span class="bad">' + esc(official.error || "未读到") + "</span>";
  }
  const limit = Number(official.limit) || 0;
  const used = Number(official.usage) || 0;
  const pct = limit > 0 ? Math.min(100, Math.round((used / limit) * 100)) : 0;
  // 用到 80% 以上标黄，100% 标红 —— 提前换 key 比等它 429 好。
  // 这里用内联色是因为 .quota-bar i 的默认色写死了 var(--blue)，而本条要按
  // 用量分档；不想为一个页面往全局样式里加三档类。
  const tone = pct >= 100 ? "var(--red)" : pct >= 80 ? "#c77700" : "var(--green)";
  return '<div class="quota-bar" title="' + used + " / " + limit + '">' +
    '<i style="width:' + pct + "%;background:" + tone + '"></i></div>' +
    '<span class="hint">' + used + " / " + limit + "</span>";
}



async function addTavilyKey() {
  const input = document.getElementById("tavily-new-key");
  const key = (input && input.value || "").trim();
  if (!key) { alert("先粘贴一个 key"); return; }
  if (!confirm("添加这个 key？会先验证它是否可用。")) return;
  try {
    const response = await fetch("/api/console/tavily/keys", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ key: key }),
    });
    const data = await response.json().catch(() => ({}));
    if (!response.ok) { alert("添加失败：" + (data.detail || ("HTTP " + response.status))); return; }
    alert("已添加。当前 " + data.count + " 个 key，" +
      "这个 key 已用 " + (data.usage === null ? "?" : data.usage) + " / " +
      (data.limit === null ? "?" : data.limit));
    await loadTavily();
    renderBody();
  } catch (error) {
    alert("请求失败：" + error);
  }
}

async function removeTavilyKey(masked) {
  if (!confirm("从池子里移除 " + masked + "？\n\n只改 data/tavily.json，不会撤销上游的 key 本身。")) return;
  try {
    const response = await fetch(
      "/api/console/tavily/keys?masked=" + encodeURIComponent(masked),
      { method: "DELETE" }
    );
    const data = await response.json().catch(() => ({}));
    if (!response.ok) { alert("移除失败：" + (data.detail || ("HTTP " + response.status))); return; }
    await loadTavily();
    renderBody();
  } catch (error) {
    alert("请求失败：" + error);
  }
}



const LOG_FILTER = { level: "", module: "", keyword: "" };
const LOG_LEVELS = [["", "全部级别"], ["INFO", "INFO"], ["WARN", "WARN"], ["ERROR", "ERROR"]];
const LOG_MODULES = [["", "全部模块"], ["对话", "对话"], ["模型", "模型"],
                     ["用量", "用量"], ["系统", "系统"]];

// One taxonomy over the logger names we actually emit; anything unknown is
// "系统" rather than inventing a fifth bucket.
// ``apihub.ledger`` writes both the per-turn chat line and the usage line, so
// the message decides which bucket it lands in -- matching on the logger name
// alone put every conversation under 「用量」 and left 「对话」 empty.
function logModule(name, message) {
  const n = String(name || "").toLowerCase();
  const m = String(message || "").toLowerCase();
  if (/^apihub\.(route|retry|sidecar)\b/.test(n)) return "对话";
  if (/^apihub\.ledger\b/.test(n)) return m.startsWith("chat ") ? "对话" : "用量";
  if (/^apihub\.guards\b/.test(n)) return "用量";
  if (/^apihub\.(workbuddy|qoder|trae|orca|zcode|kiro|minimax)\b/.test(n)) return "模型";
  return "系统";
}

function logMatches(row) {
  if (LOG_FILTER.level) {
    const level = row.level === "WARNING" ? "WARN" : row.level;
    if (level !== LOG_FILTER.level) return false;
  }
  if (LOG_FILTER.module && logModule(row.name, row.message) !== LOG_FILTER.module) return false;
  const kw = LOG_FILTER.keyword.trim().toLowerCase();
  if (kw) {
    const hay = (String(row.message || "") + " " + String(row.name || "")).toLowerCase();
    if (!hay.includes(kw)) return false;
  }
  return true;
}

function logChipGroup(group, options, current) {
  return options.map(([value, label]) =>
    `<button class="chip${current === value ? " on" : ""}"
      onclick="setLogFilter('${group}', '${value}')">${esc(label)}</button>`).join("");
}

function logRowsHtml() {
  const all = LOGS || [];
  if (!all.length) {
    return '<tr><td colspan="4" class="empty">还没有日志</td></tr>';
  }
  const rows = all.filter(logMatches).slice(0, ROW_LIMIT.logs);
  if (!rows.length) {
    return '<tr><td colspan="4" class="empty">没有匹配的日志</td></tr>';
  }
  return rows.map((row) => {
    const cls = row.level === "ERROR" || row.level === "CRITICAL" ? "bad"
      : row.level === "WARNING" ? "warn" : "";
    return `<tr><td>${esc(row.at)}</td><td class="${cls}">${esc(row.level)}</td>
      <td>${esc(row.name)}</td><td class="log-msg">${esc(row.message)}</td></tr>`;
  }).join("");
}

function setLogFilter(group, value) {
  LOG_FILTER[group] = value;
  renderLogs();
}

function onLogKeyword(input) {
  LOG_FILTER.keyword = input.value;
  const tbody = document.querySelector("#logs-card table.logs tbody");
  if (tbody) tbody.innerHTML = logRowsHtml();
}







const ROW_LIMIT = { requests: 10, logs: 10, credits: 10 };

function setLimitPlatform(key) {
  LIMITS_PLATFORM = key;
  renderMetrics();
}

function limitPicker(kind) {
  const options = [10, 20, 50, 100].map((n) =>
    `<button class="chip${ROW_LIMIT[kind] === n ? " on" : ""}"
       onclick="event.stopPropagation();setLimit('${kind}', ${n})">${n}</button>`).join("");
  return `<span class="limiter">显示 ${options}</span>`;
}

async function setLimit(kind, value) {
  ROW_LIMIT[kind] = value;
  if (kind === "requests") { await loadRequests(); return; }
  // The credit ledger lives in the usage tab and is already fully loaded;
  // re-rendering is enough, no refetch.
  if (kind === "credits") { renderUsage(); return; }
  await loadLogs();
  renderBody();
}



const RESULT_LABELS = {
  transport: "上游中断",
  upstream_error: "上游错误",
  upstream_timeout: "上游超时",
  protocol_error: "协议错误",
  rate_limited: "限流",
  request_rate_limited: "限流",
  quota_exhausted: "额度不足",
  model_daily_limit: "模型日限额",
  risk_control: "风控",
  auth_expired: "凭证过期",
  invalid_request: "请求错误",
  model_error: "模型错误",
  model_unavailable: "模型不可用",
  too_many_sessions: "会话超限",
  channel_blocked: "渠道校验",
  egress_unavailable: "出口不可用",
};

function resultLabel(r) {
  const extra = r.extra || {};
  const code = r.error_class || extra.error_class || "";
  return RESULT_LABELS[code] || (code ? code : "失败");
}

let REQUEST_PAYLOAD = "";

function tokenText(r) {
  const extra = r.extra || {};
  const source = r.usage_source || extra.usage_source || "upstream";
  if (source === "none") {
    return r.outcome === "completed" ? "上游未提供" : "失败回合未计数";
  }
  return "输入 " + fmtNum(r.prompt_tokens) + " · 输出 "
    + fmtNum(r.completion_tokens) + " · 总 " + fmtNum(r.total_tokens);
}

function openRequest(index) {
  const r = REQUESTS[index];
  if (!r) return;
  const extra = r.extra || {};
  const ok = (r.outcome || "") === "completed";
  const who = r.account_label || extra.account_label || r.account || "-";
  const status = r.http_status || extra.http_status || "";
  const detail = r.error_detail || extra.error_detail || "";
  const rows = [
    ["时间", r.at_local || r.iso || "-"],
    ["平台 / 区域", (r.platform || "-") + " / " + (r.realm || "-")],
    ["模型", (r.model || "-") + (r.upstream_model && r.upstream_model !== r.model ? " → " + r.upstream_model : "")],
    ["账号", who + (r.account && r.account !== who ? "（" + String(r.account).slice(0, 8) + "…）" : "")],
    ["API Key", r.key_label || extra.key_label || maskKey(r.key)],
    ["HTTP 状态", status || "-"],
    ["结果", ok ? "成功" : resultLabel(r) + (r.error_class ? "（" + r.error_class + "）" : "")],
    ["耗时 / 首字", fmtSeconds(r.elapsed_ms) + " / " + (r.stream ? fmtSeconds(r.ttft_ms) : "-")],
    ["模式", r.stream ? "流式" : "非流式"],
    ["token", tokenText(r)],
    ["请求类型", r.kind || "chat"],
    ["请求 ID", r.request_id || "-"],
  ];
  const table = rows.map(([key, value]) =>
    "<tr><th>" + esc(key) + "</th><td>" + esc(String(value)) + "</td></tr>").join("");
  const payload = [
    "HTTP " + (status || "-"),
    "outcome: " + (r.outcome || "-"),
    r.error_class ? "error: " + r.error_class : "",
    "",
    detail || "(无上游返回记录)",
  ].filter((line, i) => line !== "" || i === 3).join("\n");
  REQUEST_PAYLOAD = payload;
  document.getElementById("request-title").textContent = ok ? "请求详情" : "请求失败详情";
  document.getElementById("request-body").innerHTML =
    "<div class='detail-wrap'><table class='detail-table'>" + table + "</table></div>" +
    "<div class='detail-hint'>上游返回 / 网关记录</div>" +
    "<pre class='detail-pre'>" + esc(payload) + "</pre>" +
    "<div class='detail-actions'><button class='btn' onclick='copyRequest()'>复制</button>" +
    "<button class='btn' onclick='closeRequest()'>关闭</button></div>";
  document.getElementById("request-mask").style.display = "flex";
}

let ACTIVITY = null;
let ACTIVITY_PROVIDER = "";
const ACTIVITY_FILTER = { range: "7d", account: "", task: "", result: "" };
const ACTIVITY_RANGES = [["1d", "今日"], ["7d", "近 7 天"], ["30d", "近 30 天"]];
const ACTIVITY_TASKS = [["", "全部任务"], ["cn_checkin", "国内签到"],
                        ["intl_activity", "国际活跃"]];
const ACTIVITY_RESULTS = [["", "全部结果"], ["ok", "成功"], ["fail", "失败"]];

function openActivity(providerId) {
  ACTIVITY_PROVIDER = providerId;
  ACTIVITY_FILTER.range = "7d";
  ACTIVITY_FILTER.account = "";
  ACTIVITY_FILTER.task = "";
  ACTIVITY_FILTER.result = "";
  document.getElementById("activity-mask").style.display = "flex";
  loadActivity();
}

function closeActivity() {
  document.getElementById("activity-mask").style.display = "none";
}

function activityAccounts() {
  const provider = (DATA.providers || []).find(
    (item) => item.provider_id === ACTIVITY_PROVIDER
  );
  return ((provider || {}).panel || {}).accounts || [];
}

function activitySelect(key, options, current) {
  return `<select onchange="setActivityFilter('${key}', this.value)">` +
    options.map(([value, label]) =>
      `<option value="${esc(value)}"${value === current ? " selected" : ""}>${esc(label)}</option>`
    ).join("") + "</select>";
}

function setActivityFilter(key, value) {
  ACTIVITY_FILTER[key] = value;
  loadActivity();
}





function closeRequest() {
  document.getElementById("request-mask").style.display = "none";
}

async function copyRequest() {
  const text = REQUEST_PAYLOAD || "";
  try {
    await navigator.clipboard.writeText(text);
    alert("已复制");
  } catch (error) {
    const area = document.createElement("textarea");
    area.value = text;
    document.body.appendChild(area);
    area.select();
    document.execCommand("copy");
    area.remove();
    alert("已复制");
  }
}


function fmtCompact(value) {
  const num = Number(value || 0);
  if (!Number.isFinite(num)) return "-";
  if (Math.abs(num) >= 1e9) return (num / 1e9).toFixed(2) + "B";
  if (Math.abs(num) >= 1e6) return (num / 1e6).toFixed(2) + "M";
  if (Math.abs(num) >= 1e3) return (num / 1e3).toFixed(1) + "K";
  return String(Math.round(num * 100) / 100);
}

function pctText(value, digits) {
  if (value === null || value === undefined) return "-";
  return (Number(value) * 100).toFixed(digits === undefined ? 1 : digits) + "%";
}

const USAGE_RANGES = [
  ["today", "今日"], ["3d", "近 3 日"], ["week", "本周"],
  ["month", "本月"], ["30d", "近 30 天"], ["all", "全部"],
];





function usageChips() {
  return USAGE_RANGES.map(([key, label]) =>
    '<button class="chip' + (USAGE_RANGE === key ? " on" : "") +
    '" onclick="setUsageRange(\'' + key + '\')">' + label + "</button>").join("");
}

async function setUsageRange(key) {
  USAGE_RANGE = key;
  USAGE = null;
  await loadUsage();
  USAGE_SIG = signature(USAGE);
  renderBody();
}

function usageChart(series) {
  const rows = series || [];
  if (!rows.length) return '<div class="empty">这个区间没有请求</div>';
  const width = 920, height = 210, padL = 44, padR = 10, padT = 12, padB = 24;
  const innerW = width - padL - padR, innerH = height - padT - padB;
  const maxTokens = Math.max(1, ...rows.map((row) => row.tokens));
  const maxReq = Math.max(1, ...rows.map((row) => row.requests));
  const step = innerW / rows.length;
  const barW = Math.max(1, Math.min(10, step - 2));
  const bars = rows.map((row, index) => {
    const h = (row.tokens / maxTokens) * innerH;
    const x = padL + index * step + (step - barW) / 2;
    const y = padT + innerH - h;
    return '<rect x="' + x.toFixed(1) + '" y="' + y.toFixed(1) + '" width="' + barW.toFixed(1) +
      '" height="' + h.toFixed(1) + '" rx="1" fill="#3f7fe0"><title>' +
      esc(row.label + " · " + fmtCompact(row.tokens) + " tokens · " + row.requests + " 次") +
      "</title></rect>";
  }).join("");
  const points = rows.map((row, index) => {
    const x = padL + index * step + step / 2;
    const y = padT + innerH - (row.requests / maxReq) * innerH;
    return x.toFixed(1) + "," + y.toFixed(1);
  }).join(" ");
  const labelEvery = Math.max(1, Math.ceil(rows.length / 8));
  const labels = rows.map((row, index) => index % labelEvery === 0
    ? '<text x="' + (padL + index * step + step / 2).toFixed(1) + '" y="' + (height - 6) +
      '" font-size="10" fill="#8a8a8e" text-anchor="middle">' + esc(row.label) + "</text>"
    : "").join("");
  const grid = [0, 0.25, 0.5, 0.75, 1].map((frac) => {
    const y = padT + innerH * frac;
    return '<line x1="' + padL + '" y1="' + y + '" x2="' + (width - padR) + '" y2="' + y +
      '" stroke="#f0f0f3" stroke-width="1"></line>' +
      '<text x="' + (padL - 6) + '" y="' + (y + 3) + '" font-size="10" fill="#8a8a8e" text-anchor="end">' +
      fmtCompact(maxTokens * (1 - frac)) + "</text>";
  }).join("");
  return '<svg viewBox="0 0 ' + width + " " + height + '" style="width:100%;height:auto">' +
    grid + bars +
    '<polyline points="' + points + '" fill="none" stroke="#1d8f4e" stroke-width="1.6"></polyline>' +
    labels + "</svg>" +
    '<div class="hint" style="margin-top:6px"><span class="tag" style="background:#e6efff;color:#3f7fe0">■</span> Token 总量 ' +
    '<span class="tag" style="background:#e7f6ec;color:#1d8f4e;margin-left:12px">—</span> 请求数</div>';
}

function usageHeatmap(days) {
  const rows = days || [];
  if (!rows.length) return "";
  const cell = 11, gap = 3;
  const cols = Math.ceil(rows.length / 7);
  const width = cols * (cell + gap) + 24;
  const height = 7 * (cell + gap) + 18;
  const max = Math.max(1, ...rows.map((row) => row.requests));
  const color = (value) => {
    if (!value) return "#f2f2f5";
    const ratio = value / max;
    if (ratio <= 0.15) return "#dbe8fb";
    if (ratio <= 0.35) return "#a9c7f2";
    if (ratio <= 0.6) return "#6f9fe6";
    if (ratio <= 0.85) return "#3f7fe0";
    return "#1d4ed8";
  };
  const cells = rows.map((row, index) => {
    const col = Math.floor(index / 7);
    const rowIndex = index % 7;
    const x = col * (cell + gap);
    const y = rowIndex * (cell + gap);
    return '<rect x="' + x + '" y="' + y + '" width="' + cell + '" height="' + cell +
      '" rx="2" fill="' + color(row.requests) + '"><title>' +
      esc(row.date + " · " + row.requests + " 次 · " + fmtCompact(row.tokens) + " tokens") +
      "</title></rect>";
  }).join("");
  return '<svg viewBox="0 0 ' + width + " " + height + '" style="width:100%;height:auto;max-height:150px">' +
    '<g transform="translate(24,6)">' + cells + "</g></svg>";
}

// 剩余额度：上游只给百分比，绝对额度靠撞线反推。
// 预算来源必须标出来——撞线反推是实测值，24h 估算是兜底，两者可信度差一个量级。
function quotaCard(quota) {
  if (!quota || !(quota.models || []).length) return "";
  const rows = quota.models.map((m) => {
    const left = m.remaining_percent;
    const tone = left == null ? "" : left <= 0 ? "bad" : left < 30 ? "warn" : "ok";
    const badge = m.budget_source === "known"
      ? "<span class='tag' title='该模型的额度是确定的，直接按标称值计'>固定额度 5000 万</span>"
      : m.estimated
        ? "<span class='tag' title='没有撞线记录，按最近 24 小时用量保守估计'>按 24h 估算</span>"
        : "<span class='tag' title='该模型有账号撞过线，预算取撞线账号窗口内用量的平均值'>撞线反推 · " +
          m.hit_accounts + " 个样本</span>";
    const inactive = m.active ? "" : " <span class='tag' title='昨天和今天都没消耗过，不参与合计'>未参与</span>";
    const accounts = (m.accounts || []).map((a) => {
      const state = a.usable
        ? (a.percent == null ? "-" : a.percent + "%")
        : "<span class='bad'>" + esc(a.reason || "不可用") + "</span>";
      return "<tr><td>" + esc(a.label) + "</td><td class='mono'>" +
        fmtCompact(a.tokens) + "</td><td class='" + (a.usable ? "" : "bad") + "'>" + state +
        "</td><td class='mono'>" + esc(a.reset_at || "-") + "</td></tr>";
    }).join("");
    return "<tr><td>" + esc(m.model) + "<div class='hint'>" + badge + inactive + "</div></td>" +
      "<td class='mono'>" + fmtCompact(m.budget) + "</td>" +
      "<td class='mono " + tone + "'>" + fmtCompact(m.remaining) +
        (left == null ? "" : " <span class='hint'>(" + left + "%)</span>") + "</td>" +
      "<td>" + (accounts
        ? "<details data-open-key='quota:" + esc(m.model) + "'><summary class='hint'>" +
          m.accounts.length + " 个账号</summary>" +
          "<table class='wide'><thead><tr><th>账号</th><th>窗口内用量</th><th>上游已用</th><th>重置</th></tr></thead>" +
          "<tbody>" + accounts + "</tbody></table></details>"
        : "<span class='hint'>-</span>") + "</td></tr>";
  }).join("");
  return '<div class="card"><div class="label">剩余额度 · 按 ' + quota.window_hours + ' 小时窗口</div>' +
    '<div class="hint">上游不给绝对额度，只给百分比。预算 = 撞线账号在窗口内用量的平均值（撞线才反推得出来）；' +
    '没有撞线记录的模型按最近 24 小时用量保守估算，标「按 24h 估算」。' +
    'flash 与 flash-sg 是<b>两个独立的额度池</b>，各算各的，互不占用。' +
    '窗口从各账号自己的重置时刻起算：已过重置时刻的账号，窗口从那一刻重新开始，' +
    '上一窗口的用量不计入；撞线后旧窗口用量同样不计入新窗口。' +
    '冷却/用完的账号记 0，不拉低别的账号。' +
    '只统计 WorkBuddy 的账本行——同名模型别的平台也在用，混进来会出现不属于本池的账号。' +
    '合计剩余 <b>' + fmtCompact(quota.total_remaining) + '</b> tokens。</div>' +
    '<div class="table-wrap"><table class="wide"><thead><tr><th>模型</th><th>预算</th><th>剩余</th><th>账号</th></tr></thead>' +
    '<tbody>' + rows + '</tbody></table></div></div>';
}



//: One collapsible usage section.  The first sections come expanded (charts
//: and the detail table are what the operator came to see); the heavy tails
//: (heatmap, percentiles, credit history) stay folded until asked.
//: ``title`` arrives pre-rendered: plain text is escaped by the caller, and
//: titles that embed controls (the credit row-limit picker) stay raw HTML.
function usageFold(key, title, body, open) {
  return '<details class="card usage-fold" data-open-key="usage:' + key + '"' +
    (open ? " open" : "") + '><summary class="label">' + title +
    "</summary>" + body + "</details>";
}

function egressSlotOptions(selected) {
  // "直连" is first and is a real choice, not a placeholder: an account with
  // no slot leaves through the host, and that is the normal state.
  const parts = ['<option value=""' + (selected ? "" : " selected") + ">直连</option>"];
  // EGRESS is null until the egress panel has been fetched, and the account
  // board is reachable without ever visiting that panel -- so reading
  // EGRESS.egress here threw, aborted renderBody, and left the platform page
  // showing the previous screen.  A missing slot list means "no slots known
  // yet", which is exactly one option: 直连.
  for (const slot of ((EGRESS && EGRESS.egress) || [])) {
    if (slot.direct) continue;
    const on = slot.id === selected ? " selected" : "";
    const off = slot.enabled ? "" : "（停用）";
    parts.push('<option value="' + esc(slot.id) + '"' + on + ">" +
      esc(slot.id) + off + "</option>");
  }
  return parts.join("");
}



function setEgressPlatform(key) {
  EGRESS_PLATFORM = key;
  renderBody();
}

async function setAccountEgress(el) {
  const provider = el.dataset.provider;
  const account = el.dataset.account;
  el.disabled = true;
  try {
    const response = await fetch(
      "/api/console/accounts/" + encodeURIComponent(provider) + "/egress",
      {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ account_id: account, egress_id: el.value }),
      }
    );
    const data = await response.json().catch(() => ({}));
    if (!response.ok) { alert("保存失败：" + (data.detail || response.status)); }
    await loadEgress(false);
    renderBody();
  } catch (error) {
    alert("请求失败：" + error);
  } finally {
    el.disabled = false;
  }
}

async function setExternalKeyEgress(el) {
  const provider = el.dataset.provider;
  const index = Number(el.dataset.index);
  el.disabled = true;
  try {
    const response = await fetch(
      "/api/console/ext/providers/" + encodeURIComponent(provider) + "/keys",
      {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ index: index, egress_id: el.value }),
      }
    );
    const data = await response.json().catch(() => ({}));
    if (!response.ok) { alert("保存失败：" + (data.detail || response.status)); }
    await loadEgress(false);
    renderBody();
  } catch (error) {
    alert("请求失败：" + error);
  } finally {
    el.disabled = false;
  }
}

async function addSlot() {
  openSlot(null);
}

async function openSlot(id) {
  // Edit surface for one exit slot.  Runtime slots only: a config one refuses
  // server-side, and offering the form for it would invite a doomed edit.
  const slot = id
    ? ((EGRESS && EGRESS.egress) || []).find((item) => item.id === id) || {}
    : { id: "", label: "", proxy: "", local_address: "", subscription: [], enabled: true };
  const children = id
    ? ((EGRESS && EGRESS.egress) || []).filter((item) => item.parent === id && !item.direct)
    : [];
  const sub = (slot.subscription || []).join("\n");
  const nodeRows = children.map((child) => `
    <div class="ext-ladder-row" style="grid-template-columns:1fr 2.4fr auto">
      <span class="mono">${esc(child.id)}</span>
      <input type="text" value="${esc(child.label || "")}" placeholder="节点名（只影响展示）"
        data-node="${esc(child.id)}" data-field="label" onchange="saveNodeField(this)">
      <button class="op ${child.enabled ? "" : "danger"}" data-node="${esc(child.id)}"
        data-now="${child.enabled ? 1 : 0}" onclick="toggleNode(this)">
        ${child.enabled ? "停用" : "启用"}</button>
    </div>`).join("");
  document.getElementById("slot-title").textContent = id
    ? "编辑出口槽 " + id
    : "新建出口槽";
  document.getElementById("slot-body").innerHTML = `
    <div class="quota-usage" style="display:flex;flex-direction:column;gap:14px">
      <div class="ext-pair">
        <div class="ext-field">
          <label>槽 id（字母数字，如 hk-02）</label>
          <input id="slot-id" type="text" value="${esc(slot.id)}"
            ${id ? "disabled" : ""} placeholder="hk-02"
            oninput="document.getElementById('slot-save-btn').disabled = !this.value.trim()">
        </div>
        <div class="ext-field">
          <label>代理地址（直连代理 http:// / socks5:// / socks5h://）</label>
          <input id="slot-proxy" type="text" value="${esc(slot.proxy || "")}"
            placeholder="socks5://127.0.0.1:10808">
          <span class="msg">${id ? "留空 = 保持原值（只会看到掩码）" : "订阅槽必须留空，展开出的每个节点自己带地址。"}</span>
        </div>
      </div>
      <div class="ext-field">
        <label>订阅地址（一行一个：URL / 订阅明文 base64 / 分享链接；有订阅时本槽只作容器，不直拨）</label>
        <textarea id="slot-sub" rows="4" spellcheck="false"
          placeholder="https://example.com/sub?token=… 或 vmess://… 或 base64 订阅">${esc(sub || "")}</textarea>
      </div>
      ${nodeRows
        ? `<div class="ext-field"><label>展开节点（改地址后按顺序从 1 重新展开；仅停用/启用的状态会保留）</label>
           <div class="ext-ladder">${nodeRows}</div></div>`
        : ""}
      <div class="ext-field">
        <label>备注</label>
        <input id="slot-label" type="text" value="${esc(slot.label || "")}" placeholder="可选">
      </div>
      <div class="ext-actions">
        <span class="grow msg" id="slot-msg"></span>
        <button class="op" onclick="closeSlot()">取消</button>
        <button class="btn" id="slot-save-btn" ${id ? "" : "disabled"} onclick="saveSlotForm(this)">保存</button>
      </div>
    </div>`;
  document.getElementById("slot-mask").style.display = "flex";
}

function closeSlot() {
  document.getElementById("slot-mask").style.display = "none";
}

async function saveSlotForm(button) {
  const id = document.getElementById("slot-id").value.trim();
  const sub = document.getElementById("slot-sub").value.trim();
  // A blank subscription box means "no subscription lines"; a box the user
  // never touched still carries the stored lines, which is exactly what the
  // backend wants (it replaces wholesale).
  const payload = {
    id: id,
    label: document.getElementById("slot-label").value.trim(),
    // Editing an existing slot: the page only saw a redacted proxy.  Sending
    // it back would overwrite the real address with "***" -- keep_proxy makes
    // the backend ignore the field and use what the pool already holds.
    keep_proxy: true,
    subscription: sub ? sub.split("\n").map((line) => line.trim()).filter((line) => line) : [],
  };
  const proxyInput = document.getElementById("slot-proxy");
  if (proxyInput && proxyInput.value.trim()) {
    payload.proxy = proxyInput.value.trim();
    payload.keep_proxy = false;
  }
  button.disabled = true;
  const message = await saveSlot(payload);
  if (message === null) {
    button.disabled = false;
    return;
  }
  closeSlot();
  document.getElementById("slot-msg").textContent = "";
}

async function saveNodeField(el) {
  const node = el.dataset.node;
  const ok = await saveSlot({ id: node, label: el.value.trim(), keep_proxy: true });
  if (!ok) { await loadEgress(false); renderBody(); }
}

async function toggleNode(el) {
  const node = el.dataset.node;
  const enabled = el.dataset.now !== "1";
  const ok = await saveSlot({ id: node, enabled: enabled, keep_proxy: true });
  if (ok) {
    el.dataset.now = enabled ? "1" : "0";
    el.textContent = enabled ? "停用" : "启用";
    el.classList.toggle("danger", !enabled);
  }
}

async function saveSlot(payload) {
  // Returns the expanded report on success (truthy) or null on failure, so
  // callers can distinguish a saved slot from a refused one without alerting.
  try {
    const response = await fetch("/api/console/egress/slots", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(payload),
    });
    const data = await response.json().catch(() => ({}));
    if (!response.ok) { alert("保存失败：" + (data.detail || response.status)); return null; }
    await loadEgress(false);
    renderBody();
    return data.expanded || {};
  } catch (error) {
    alert("请求失败：" + error);
    return null;
  }
}

async function deleteSlot(id) {
  if (!confirm("删除出口槽 " + id + "？绑在它上面的账号会立刻报错，不会退回直连。")) return;
  try {
    const response = await fetch(
      "/api/console/egress/slots/" + encodeURIComponent(id),
      { method: "DELETE" }
    );
    const data = await response.json().catch(() => ({}));
    if (!response.ok) { alert("删除失败：" + (data.detail || response.status)); return; }
    await loadEgress(false);
    renderBody();
  } catch (error) {
    alert("请求失败：" + error);
  }
}

async function probeEgress() {
  await loadEgress(true);
  renderBody();
}




function workbuddyModelOptions(key) {
  const current = (SETTINGS.runtime || {})[key] || "";
  const seen = new Set();
  const names = [];
  for (const provider of (SETTINGS.providers || [])) {
    if (provider.platform !== "workbuddy") continue;
    for (const model of (provider.models || [])) {
      if (seen.has(model)) continue;
      seen.add(model);
      names.push(model);
    }
  }
  names.sort();
  return names.map(function (name) {
    const selected = name === current ? " selected" : "";
    return '<option value="' + esc(name) + '"' + selected + ">" + esc(name) + "</option>";
  }).join("");
}

function dailyActivityModelOptions() {
  return workbuddyModelOptions("daily_activity_model");
}

function workbuddyTestModelOptions() {
  return workbuddyModelOptions("workbuddy_test_model");
}

function agentRulePlatforms() {
  const seen = new Set();
  for (const provider of (SETTINGS.providers || [])) {
    if (provider.platform) seen.add(provider.platform);
  }
  return Array.from(seen).sort();
}

function agentRulePlatformChips() {
  const selected = (SETTINGS.runtime || {}).agent_rules_platforms || [];
  const parts = [
    '<button class="chip' + (selected.length ? "" : " on") +
      '" onclick="clearAgentRulePlatforms()">全部</button>',
  ];
  for (const platform of agentRulePlatforms()) {
    const on = selected.indexOf(platform) >= 0 ? " on" : "";
    parts.push(
      '<button class="chip' + on + '" onclick="toggleAgentRulePlatform(\'' +
        esc(platform) + '\')">' +
        esc(PLATFORM_LABELS[platform] || platform) + "</button>"
    );
  }
  return parts.join("");
}

async function setDailyActivityModel(value) {
  await fetch("/api/console/settings/runtime?daily_activity_model=" + encodeURIComponent(value), { method: "POST" });
  await loadSettings();
  renderBody();
}

async function setWorkbuddyTestModel(value) {
  await fetch("/api/console/settings/runtime?workbuddy_test_model=" + encodeURIComponent(value), { method: "POST" });
  await loadSettings();
  renderBody();
}

async function setDailyActivityEnabled(enabled) {
  await fetch("/api/console/settings/runtime?daily_activity_enabled=" + (enabled ? "true" : "false"), { method: "POST" });
  await loadSettings();
  renderBody();
}

async function setDailyActivityHour(value) {
  const hour = Number(value);
  if (!Number.isInteger(hour) || hour < 0 || hour > 23) {
    alert("请输入 0-23 的整数");
    return;
  }
  await fetch("/api/console/settings/runtime?daily_activity_hour=" + hour, { method: "POST" });
  await loadSettings();
  renderBody();
}

async function createKey() {
  const label = prompt("给这个密钥起个名字（例如：家里电脑 / 公司 / Claude Code）", "");
  if (label === null) return;
  try {
    const response = await fetch(
      "/api/console/keys?label=" + encodeURIComponent(label),
      { method: "POST" }
    );
    const data = await response.json().catch(() => ({}));
    if (!response.ok) { alert("失败：" + (data.detail || response.status)); return; }
    const key = (data.key || {}).key || "";
    await navigator.clipboard?.writeText(key).catch(() => {});
    alert("已生成并复制到剪贴板（只显示这一次）：" + key);
    await loadSettings();
    renderBody();
  } catch (error) {
    alert("请求失败：" + error);
  }
}

async function revokeKey(id) {
  if (!confirm("删除这个密钥？使用它的客户端会立刻失效。")) return;
  try {
    const response = await fetch("/api/console/keys/" + encodeURIComponent(id), { method: "DELETE" });
    if (!response.ok) {
      const data = await response.json().catch(() => ({}));
      alert("失败：" + (data.detail || response.status));
      return;
    }
    await loadSettings();
    renderBody();
  } catch (error) {
    alert("请求失败：" + error);
  }
}

// One row per platform, not per provider: a platform may have several realms
// (provider rows) but the switch is per platform -- the operator thinks in
// platforms, and flipping one realm off while another serves would be a state
// nobody asked for.
//
// ``only`` splits the table in two.  A built-in adapter and a console-created
// route are different things to operate: the first has accounts, renewal and a
// quota panel; the second is an endpoint plus a key.  Listing them in one
// alphabetical run buried the handful of routes the operator actually edits
// among eight platforms that never change, so the caller renders two tables
// and passes "native" / "external".
function platformSwitchRows(only) {
  const providers = SETTINGS.providers || [];
  const byPlatform = new Map();
  for (const p of providers) {
    if (!p.platform) continue;
    // ``origin === "runtime"`` is the one flag that means "created here";
    // config.toml platforms and built-in adapters both carry a real origin.
    const external = p.origin === "runtime";
    if (only === "external" && !external) continue;
    if (only === "native" && external) continue;
    const row = byPlatform.get(p.platform) || {
      platform: p.platform,
      realms: new Set(),
      models: 0,
      enabled: true,
    };
    if (p.realm) row.realms.add(p.realm);
    row.models += (p.models || []).length;
    // A platform counts as on only when every one of its providers is on.
    //
    // Two flags decide that for a console-created route: the platform switch
    // and the route's own ``enabled``.  Reading only the platform one made this
    // table disagree with the 外接模型 page -- a route switched off there kept
    // reading 已开启 here, because nothing had touched the platform switch.
    if (p.platform_enabled === false) row.enabled = false;
    if (p.enabled === false) row.enabled = false;
    byPlatform.set(p.platform, row);
  }
  const rows = [...byPlatform.values()].sort((a, b) =>
    a.platform.localeCompare(b.platform)
  );
  if (!rows.length) {
    return `<tr><td colspan="5" class="empty">${only === "external"
      ? "还没有外接平台" : "没有原生平台"}</td></tr>`;
  }
  return rows.map((row) => `
    <tr>
      <td class="mono">${esc(row.platform)}</td>
      <td>${esc([...row.realms].join(" / ") || "-")}</td>
      <td>${row.models}</td>
      <td>${row.enabled
        ? '<span class="tag ok">已开启</span>'
        : '<span class="tag bad">已关闭</span>'}</td>
      <td><button class="op ${row.enabled ? "danger" : ""}"
        onclick="setPlatformEnabled('${esc(row.platform)}', ${row.enabled ? "false" : "true"})">
        ${row.enabled ? "关闭平台" : "开启平台"}</button></td>
    </tr>`).join("");
}

//: The two-column shell.  Each side keeps its own header row so a long list on
//: one side does not stretch the other's column widths.
function platformSwitchTable(only, title) {
  return `
    <div class="platform-col">
      <div class="platform-col-head">${esc(title)}</div>
      <table>
        <thead><tr><th>平台</th><th>区域</th><th>模型数</th><th>状态</th><th></th></tr></thead>
        <tbody>${platformSwitchRows(only)}</tbody>
      </table>
    </div>`;
}

async function setPlatformEnabled(platform, enabled) {
  // Turning a platform off is a visible, gateway-wide change: every client that
  // names one of its models starts failing.  Ask before doing it, but do not
  // ask when turning one back on -- that direction only restores service.
  if (!enabled && !confirm(
    "关闭平台「" + platform + "」？\n\n" +
    "关闭后：\n" +
    "· 该平台所有模型从 /v1/models 消失\n" +
    "· 指向它的请求会解析失败\n" +
    "· 续期 / 签到 / 额度轮询 / 自动活跃全部停止\n\n" +
    "等同于网关里没有这个平台。随时可以再打开。"
  )) return;
  try {
    const response = await fetch(
      "/api/console/platforms/" + encodeURIComponent(platform) + "/enabled",
      {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ enabled: enabled }),
      }
    );
    if (!response.ok) {
      const data = await response.json().catch(() => ({}));
      alert("失败：" + (data.detail || response.status));
      return;
    }
    await loadSettings();
    renderBody();
  } catch (error) {
    alert("请求失败：" + error);
  }
}

async function setSearchPrefetch(on) {  try {
    const response = await fetch(
      "/api/console/settings/runtime?search_prefetch_enabled=" + (on ? "true" : "false"),
      { method: "POST" }
    );
    if (!response.ok) {
      const data = await response.json().catch(() => ({}));
      alert("失败：" + (data.detail || response.status));
      return;
    }
    await loadSettings();
    renderBody();
  } catch (error) {
    alert("请求失败：" + error);
  }
}

async function setRequireStream(on) {  try {
    const response = await fetch(
      "/api/console/settings/runtime?require_stream=" + (on ? "true" : "false"),
      { method: "POST" }
    );
    if (!response.ok) {
      const data = await response.json().catch(() => ({}));
      alert("失败：" + (data.detail || response.status));
      return;
    }
    await loadSettings();
    renderBody();
  } catch (error) {
    alert("请求失败：" + error);
  }
}

async function setContextCompress(on) {
  try {
    const response = await fetch(
      "/api/console/settings/runtime?context_compress_enabled=" + (on ? "true" : "false"),
      { method: "POST" }
    );
    if (!response.ok) {
      const data = await response.json().catch(() => ({}));
      alert("失败：" + (data.detail || response.status));
      return;
    }
    await loadSettings();
    renderBody();
  } catch (error) {
    alert("请求失败：" + error);
  }
}

async function setToolOutputArchive(on) {
  try {
    const response = await fetch(
      "/api/console/settings/runtime?tool_output_archive_enabled=" + (on ? "true" : "false"),
      { method: "POST" }
    );
    if (!response.ok) {
      const data = await response.json().catch(() => ({}));
      alert("失败：" + (data.detail || response.status));
      return;
    }
    await loadSettings();
    renderBody();
  } catch (error) {
    alert("请求失败：" + error);
  }
}

async function setToolOutputCompress(on) {
  try {
    const response = await fetch(
      "/api/console/settings/runtime?tool_output_compress_enabled=" + (on ? "true" : "false"),
      { method: "POST" }
    );
    if (!response.ok) {
      const data = await response.json().catch(() => ({}));
      alert("失败：" + (data.detail || response.status));
      return;
    }
    await loadSettings();
    renderBody();
  } catch (error) {
    alert("请求失败：" + error);
  }
}

async function setCompressMode(mode) {
  try {
    const response = await fetch(
      "/api/console/settings/runtime?context_compress_mode=" + encodeURIComponent(mode),
      { method: "POST" }
    );
    if (!response.ok) {
      const data = await response.json().catch(() => ({}));
      alert("失败：" + (data.detail || response.status));
      return;
    }
    await loadSettings();
    renderBody();
  } catch (error) {
    alert("请求失败：" + error);
  }
}

async function setAgentRules(on) {
  try {
    const response = await fetch(
      "/api/console/settings/runtime?agent_rules_enabled=" + (on ? "true" : "false"),
      { method: "POST" }
    );
    if (!response.ok) {
      const data = await response.json().catch(() => ({}));
      alert("失败：" + (data.detail || response.status));
      return;
    }
    await loadSettings();
    renderBody();
  } catch (error) {
    alert("请求失败：" + error);
  }
}

async function toggleAgentRulePlatform(platform) {
  const current = ((SETTINGS.runtime || {}).agent_rules_platforms || []).slice();
  const index = current.indexOf(platform);
  if (index >= 0) current.splice(index, 1); else current.push(platform);
  await saveAgentRulePlatforms(current);
}

async function clearAgentRulePlatforms() {
  await saveAgentRulePlatforms([]);
}

async function saveAgentRulePlatforms(platforms) {
  try {
    const response = await fetch(
      "/api/console/settings/runtime?agent_rules_platforms=" +
        encodeURIComponent(platforms.join(",")),
      { method: "POST" }
    );
    if (!response.ok) {
      const data = await response.json().catch(() => ({}));
      alert("失败：" + (data.detail || response.status));
      return;
    }
    await loadSettings();
    renderBody();
  } catch (error) {
    alert("请求失败：" + error);
  }
}

// --------------------------------------------------------------------------
// Memory maintenance
//
// The panel does two things the settings table cannot: it shows the three
// paths the model will be told about (so the operator can see that they exist,
// or do not), and it writes the client's own memory file -- the one the client
// reads back on the next turn.
// --------------------------------------------------------------------------

let MEMORY_STATE = null;
//: Which client the write-back box is pointed at.  Paths and file format belong
//: to the client, so the panel has to remember the choice across re-renders.
let MEMORY_PLATFORM = "workbuddy";







async function archiveMemory(target, platform) {
  const label = target === "system" ? "系统级记忆" : "项目记忆";
  const who = platform ? "（" + platform + "）" : "";
  if (!confirm("归档" + who + label + "？\n\n会原样另存一份 .archive.md 并生成 INDEX.md，原文件不删不改。")) return;
  try {
    const response = await fetch("/api/console/memory/archive", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ target: target, platform: platform || "" }),
    });
    const data = await response.json().catch(function () { return {}; });
    if (!response.ok) throw new Error(data.detail || response.status);
    if (!data.ok) {
      alert(data.reason || "未归档");
      return;
    }
    alert("已归档到：\n" + data.archived + "\n索引：" + (data.index || "（无）"));
    await loadMemoryState();
  } catch (error) {
    alert("归档失败：" + error);
  }
}



async function writeMemory(mode) {
  const area = document.getElementById("memory-text");
  if (!area) return;
  const picker = document.getElementById("memory-platform");
  const platform = picker ? picker.value : "";
  const text = area.value.trim();
  if (!text) {
    alert("先写点内容");
    return;
  }
  if (mode === "replace" && !confirm("覆盖会丢掉该平台记忆段里原有的全部内容，确定？")) {
    return;
  }
  try {
    const response = await fetch("/api/console/memory/write", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ text: text, mode: mode, platform: platform }),
    });
    const data = await response.json().catch(() => ({}));
    if (!response.ok) {
      alert("失败：" + (data.detail || response.status));
      return;
    }
    area.value = "";
    await loadMemoryState();
  } catch (error) {
    alert("请求失败：" + error);
  }
}

async function setMemoryPrompt(on) {
  try {
    const response = await fetch(
      "/api/console/settings/runtime?memory_prompt_enabled=" + (on ? "true" : "false"),
      { method: "POST" }
    );
    if (!response.ok) {
      const data = await response.json().catch(() => ({}));
      alert("失败：" + (data.detail || response.status));
      return;
    }
    await loadSettings();
    renderBody();
  } catch (error) {
    alert("请求失败：" + error);
  }
}

async function toggleMemoryPlatform(platform) {
  const current = ((SETTINGS.runtime || {}).memory_prompt_platforms || []).slice();
  const index = current.indexOf(platform);
  if (index >= 0) current.splice(index, 1); else current.push(platform);
  await saveMemoryPlatforms(current);
}

async function clearMemoryPlatforms() {
  await saveMemoryPlatforms([]);
}

async function saveMemoryPlatforms(platforms) {
  try {
    const response = await fetch(
      "/api/console/settings/runtime?memory_prompt_platforms=" +
        encodeURIComponent(platforms.join(",")),
      { method: "POST" }
    );
    if (!response.ok) {
      const data = await response.json().catch(() => ({}));
      alert("失败：" + (data.detail || response.status));
      return;
    }
    await loadSettings();
    renderBody();
  } catch (error) {
    alert("请求失败：" + error);
  }
}

function memoryPlatformChips() {
  const selected = (SETTINGS.runtime || {}).memory_prompt_platforms || [];
  // Only platforms that actually have a memory subsystem: offering the others
  // would let an operator select them and then wonder why nothing happened.
  const capable = MEMORY_PLATFORMS;
  const parts = [
    '<button class="chip' + (selected.length ? "" : " on") +
      '" onclick="clearMemoryPlatforms()">全部</button>',
  ];
  for (const platform of capable) {
    const on = selected.indexOf(platform) >= 0 ? " on" : "";
    parts.push(
      '<button class="chip' + on + '" onclick="toggleMemoryPlatform(\'' +
        esc(platform) + '\')">' +
        esc(PLATFORM_LABELS[platform] || platform) + "</button>"
    );
  }
  return parts.join("");
}

async function setToolsNameCase(mode) {
  try {
    const response = await fetch(
      "/api/console/settings/runtime?tools_name_case=" + encodeURIComponent(mode),
      { method: "POST" }
    );
    if (!response.ok) {
      const data = await response.json().catch(() => ({}));
      alert("失败：" + (data.detail || response.status));
      return;
    }
    await loadSettings();
    renderBody();
  } catch (error) {
    alert("请求失败：" + error);
  }
}

async function setRetainRounds(value) {
  const num = Number(value);
  if (!Number.isFinite(num) || num < 0 || num > 99) {
    alert("请输入 0-99 之间的整数（0 = 不裁剪）");
    return;
  }
  try {
    const response = await fetch(
      "/api/console/settings/runtime?image_retain_rounds=" + encodeURIComponent(num),
      { method: "POST" }
    );
    if (!response.ok) {
      const data = await response.json().catch(() => ({}));
      alert("失败：" + (data.detail || response.status));
      return;
    }
    await loadSettings();
    renderBody();
  } catch (error) {
    alert("请求失败：" + error);
  }
}

async function setCommitGuardContinuations(value) {
  const num = Number(value);
  if (!Number.isInteger(num) || num < 0 || num > 3) {
    alert("请输入 0-3 之间的整数（0 = 关闭护栏）");
    return;
  }
  try {
    const response = await fetch(
      "/api/console/settings/runtime?commit_guard_continuations=" + encodeURIComponent(num),
      { method: "POST" }
    );
    if (!response.ok) {
      const data = await response.json().catch(() => ({}));
      alert("失败：" + (data.detail || response.status));
      return;
    }
    await loadSettings();
    renderBody();
  } catch (error) {
    alert("请求失败：" + error);
  }
}

async function setCompressNum(field, value) {
  const num = Number(value);
  if (!Number.isFinite(num) || num <= 0) {
    alert("请输入正数");
    return;
  }
  try {
    const response = await fetch(
      "/api/console/settings/runtime?" + field + "=" + encodeURIComponent(num),
      { method: "POST" }
    );
    if (!response.ok) {
      const data = await response.json().catch(() => ({}));
      alert("失败：" + (data.detail || response.status));
      return;
    }
    await loadSettings();
    renderBody();
  } catch (error) {
    alert("请求失败：" + error);
  }
}

function copyText(text) {
  navigator.clipboard?.writeText(text).then(
    () => alert("已复制"),
    () => alert("复制失败，请手动选中")
  );
}



// --------------------------------------------------------------------------
// Prompt injection editor
//
// Left pane: the assembled output -- what the upstream model actually reads.
// Right pane: the blocks that produce it.
//
// The split is not cosmetic.  An earlier draft put the block list on the left
// and a preview on the right, which reads as "these are two views of the same
// thing".  They are not: the left side is the *result* and the right side is
// the *source*.  Seeing the result first is what lets an operator notice that
// their three paragraphs run together into one wall of text before saving.
// --------------------------------------------------------------------------

let INJECT = null;          // server state: blocks, examples, slots, choices
let INJECT_DRAFT = [];      // editable copy; the server sees this only on save
let INJECT_PLATFORM = "";   // preview scope
let INJECT_KEY = "";        // preview scope
let INJECT_PREVIEW = null;  // last assembled output
let INJECT_SAVING = false;
let INJECT_TIMER = null;
// Which blocks have their scope chips expanded.  Keyed by block id so the
// state follows the block when another one above it is deleted.
let INJECT_SCOPE_OPEN = new Set();



function mountInjection() {
  const root = document.getElementById("inject-root");
  if (!root) return;
  if (!INJECT) {
    root.innerHTML = '<div class="empty">加载中…</div>';
    loadInjection().then(() => {
      if (ACTIVE !== "__settings__") return;
      renderInjection();
      injectPreview();
    });
    return;
  }
  renderInjection();
  // Repainting the card (a save, a scope change) leaves the pane empty until
  // the next keystroke; the operator would see "预览生成中…" and no reason for
  // it.  One extra assembly costs a round trip and keeps the pane honest.
  if (!INJECT_PREVIEW) injectPreview();
}



function injectPlatformOptions() {
  const choices = (INJECT.choices || {}).platforms || [];
  const parts = ['<option value="">全部平台</option>'];
  for (const platform of choices) {
    parts.push(
      '<option value="' + esc(platform) + '"' +
      (platform === INJECT_PLATFORM ? " selected" : "") + ">" +
      esc(PLATFORM_LABELS[platform] || platform) + "</option>"
    );
  }
  return parts.join("");
}

function injectKeyOptions() {
  const choices = (INJECT.choices || {}).keys || [];
  const parts = ['<option value="">全部密钥</option>'];
  for (const key of choices) {
    parts.push(
      '<option value="' + esc(key.id) + '"' +
      (key.id === INJECT_KEY ? " selected" : "") + ">" +
      esc(key.label || key.id) + "</option>"
    );
  }
  return parts.join("");
}

function injectSlotOptions(current) {
  const slots = (INJECT.slots || []);
  return slots.map((slot) =>
    '<option value="' + esc(slot.id) + '"' +
    (slot.id === current ? " selected" : "") + ">" + esc(slot.label) + "</option>"
  ).join("");
}

function injectBlocksHtml() {
  if (!INJECT_DRAFT.length) {
    return '<div class="empty">还没有块。点「新增块」写一条，或「从示例新增」抄一条改。</div>';
  }
  return INJECT_DRAFT.map((block, index) => {
    const limit = Math.round(((INJECT.limits || {}).max_body_chars || 16384));
    const size = (block.body || "").length;
    return `
    <div class="inj-block${block.enabled ? "" : " off"}">
      <div class="inj-block-head">
        <input type="text" class="inj-select" style="flex:1 1 150px"
               value="${esc(block.title || "")}" placeholder="块标题（只给自己看）"
               oninput="injectEdit(${index}, 'title', this.value)">
        <select class="inj-select" onchange="injectEdit(${index}, 'slot', this.value)">
          ${injectSlotOptions(block.slot)}
        </select>
        <button class="op" onclick="injectToggle(${index})">
          ${block.enabled ? "停用" : "启用"}</button>
        <button class="op danger" onclick="injectRemove(${index})">删除</button>
      </div>
      <textarea class="inj-area" rows="5" placeholder="要注入的正文"
                oninput="injectEdit(${index}, 'body', this.value)">${esc(block.body || "")}</textarea>
      <div class="inj-block-foot">
        <span class="inj-count${size > limit ? " over" : ""}">${size} / ${limit}</span>
        ${injectScopeLine(index, block)}
      </div>
    </div>`;
  }).join("");
}

// Scope is collapsed to one summary line by default.  Every block listing all
// eight platforms and every key turns the right pane into a wall of chips, and
// the common case is "applies everywhere" -- the wide case is the exception
// and can afford one click.
function injectScopeLine(index, block) {
  const platforms = block.platforms || [];
  const keys = block.keys || [];
  const open = INJECT_SCOPE_OPEN.has(block.id);
  const platformText = platforms.length
    ? platforms.map((p) => PLATFORM_LABELS[p] || p).join("、")
    : "全部平台";
  const keyText = keys.length
    ? keys.map((id) => {
        const hit = ((INJECT.choices || {}).keys || []).find((k) => k.id === id);
        return (hit && hit.label) || id;
      }).join("、")
    : "全部密钥";
  if (!open) {
    const narrowed = platforms.length || keys.length;
    return `
      <span class="inj-scope-sum${narrowed ? " narrowed" : ""}">
        作用域：${esc(platformText)} · ${esc(keyText)}</span>
      <button class="op" onclick="injectScopeOpen('${esc(block.id)}')">限定</button>`;
  }
  return `
    <div class="inj-scope-edit">
      <div><span>平台</span>${injectScopeChips(index, "platforms", (INJECT.choices || {}).platforms || [])}</div>
      <div><span>密钥</span>${injectScopeChips(index, "keys",
        ((INJECT.choices || {}).keys || []).map((k) => k.id),
        (INJECT.choices || {}).keys || [])}</div>
      <button class="op" onclick="injectScopeClose('${esc(block.id)}')">收起</button>
    </div>`;
}

function injectScopeOpen(id) {
  INJECT_SCOPE_OPEN.add(id);
  injectRepaintBlocks();
}

function injectScopeClose(id) {
  INJECT_SCOPE_OPEN.delete(id);
  injectRepaintBlocks();
}

function injectScopeChips(index, field, values, labels) {
  const block = INJECT_DRAFT[index] || {};
  const chosen = block[field] || [];
  const parts = [
    '<button class="chip' + (chosen.length ? "" : " on") +
    '" onclick="injectScopeAll(' + index + ', \'' + field + '\')">全部</button>',
  ];
  for (const value of values) {
    const label = labels
      ? ((labels.find((item) => item.id === value) || {}).label || value)
      : (PLATFORM_LABELS[value] || value);
    const on = chosen.indexOf(value) >= 0 ? " on" : "";
    parts.push(
      '<button class="chip' + on + '" onclick="injectScopeToggle(' + index +
      ", '" + field + "', '" + esc(value) + "')\">" + esc(label) + "</button>"
    );
  }
  return parts.join("");
}

function injectOutputHtml() {
  if (!INJECT_PREVIEW) {
    return '<div class="empty">预览生成中…</div>';
  }
  const parts = INJECT_PREVIEW.parts || [];
  if (!parts.length) {
    return '<div class="empty">当前作用域下没有生效的块。' +
      '新增一块，或把块的作用域改回「全部」。</div>';
  }
  const body = parts.map((part) => `
    <div class="inj-part${part.own ? " own" : ""}">
      <div class="inj-part-head">
        <span>${esc(part.label)}</span>
        ${part.own ? '<span class="tag blue">注入</span>' : '<span class="tag">客户端自带</span>'}
      </div>
      <div class="inj-part-body">${esc(part.text)}</div>
    </div>`).join("");
  const counts = INJECT_PREVIEW.counts || {};
  return body + `
    <div class="inj-count" style="margin-top:10px">
      system 合计 ${INJECT_PREVIEW.chars || 0} 字符 ·
      生效 ${counts.total || 0} 块（前 ${counts.prefix || 0} / 后 ${counts.suffix || 0} /
      消息前 ${counts.before_user || 0} / 消息后 ${counts.after_user || 0}）
    </div>`;
}

// True while the operator has a hand in the injection editor: a focused field,
// or a save in flight.  The settings poll consults this before rebuilding.
function injectBusy() {
  if (INJECT_SAVING) return true;
  const node = document.activeElement;
  if (!node) return false;
  return !!(node.closest && node.closest("#inject-card"));
}

function injectSignature() {  return JSON.stringify({
    blocks: INJECT_DRAFT.map((b) => [b.id, b.title, b.body, b.slot, b.enabled, b.platforms, b.keys]),
    platform: INJECT_PLATFORM,
    key: INJECT_KEY,
  });
}

let INJECT_SIG = "";

function injectSchedulePreview() {
  if (INJECT_TIMER) clearTimeout(INJECT_TIMER);
  INJECT_TIMER = setTimeout(injectPreview, 260);
}

async function injectPreview() {
  INJECT_SIG = injectSignature();
  const mine = INJECT_SIG;
  try {
    const response = await fetch("/api/console/injection/preview", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        blocks: INJECT_DRAFT,
        platform: INJECT_PLATFORM,
        key_id: INJECT_KEY,
        client_sample: "(客户端自带提示词，此处略)",
      }),
    });
    const data = await response.json().catch(() => ({}));
    // A slower request must not overwrite a newer result.
    if (mine !== INJECT_SIG) return;
    INJECT_PREVIEW = response.ok ? data : { parts: [], counts: {}, chars: 0 };
  } catch (error) {
    if (mine !== INJECT_SIG) return;
    INJECT_PREVIEW = { parts: [], counts: {}, chars: 0 };
  }
  const out = document.getElementById("inject-out");
  if (out && ACTIVE === "__settings__") {
    out.innerHTML =
      '<div class="inj-head"><b>成品</b>' +
      '<span class="sub">上游模型实际读到的顺序</span></div>' + injectOutputHtml();
  }
}

function injectRepaintBlocks() {
  const box = document.getElementById("inject-blocks");
  if (box) box.innerHTML = injectBlocksHtml();
}

function injectEdit(index, field, value) {
  const block = INJECT_DRAFT[index];
  if (!block) return;
  block[field] = value;
  if (field === "body") {
    const limit = (INJECT.limits || {}).max_body_chars || 16384;
    const counter = document.querySelectorAll("#inject-blocks .inj-count")[index];
    if (counter) {
      counter.textContent = value.length + " / " + limit;
      counter.classList.toggle("over", value.length > limit);
    }
  }
  injectSchedulePreview();
}

function injectToggle(index) {
  const block = INJECT_DRAFT[index];
  if (!block) return;
  block.enabled = !block.enabled;
  injectRepaintBlocks();
  injectSchedulePreview();
}

function injectRemove(index) {
  INJECT_DRAFT.splice(index, 1);
  injectRepaintBlocks();
  injectSchedulePreview();
}

function injectAdd() {
  const limit = (INJECT.limits || {}).max_blocks || 32;
  if (INJECT_DRAFT.length >= limit) {
    alert("最多 " + limit + " 块。先删掉不用的再新增。");
    return;
  }
  INJECT_DRAFT.push({
    id: "b" + Math.random().toString(36).slice(2, 12),
    title: "",
    body: "",
    slot: "prefix",
    enabled: true,
    platforms: [],
    keys: [],
  });
  injectRepaintBlocks();
  injectSchedulePreview();
}

function injectAddExample() {
  const examples = INJECT.examples || [];
  if (!examples.length) return;
  const menu = examples.map((item, i) =>
    (i + 1) + ". " + item.title + "（" + item.summary + "）").join("\n");
  const raw = prompt("抄哪一条？输入序号：\n\n" + menu, "1");
  if (raw === null) return;
  const pick = examples[Number(raw) - 1];
  if (!pick) { alert("没有这个序号"); return; }
  const limit = (INJECT.limits || {}).max_blocks || 32;
  if (INJECT_DRAFT.length >= limit) {
    alert("最多 " + limit + " 块。先删掉不用的再新增。");
    return;
  }
  INJECT_DRAFT.push({
    id: "b" + Math.random().toString(36).slice(2, 12),
    title: pick.title,
    body: pick.body,
    slot: pick.slot,
    enabled: true,
    platforms: [],
    keys: [],
  });
  injectRepaintBlocks();
  injectSchedulePreview();
}

function injectScopeAll(index, field) {
  const block = INJECT_DRAFT[index];
  if (!block) return;
  block[field] = [];
  injectRepaintBlocks();
  injectSchedulePreview();
}

function injectScopeToggle(index, field, value) {
  const block = INJECT_DRAFT[index];
  if (!block) return;
  const list = block[field] || [];
  const at = list.indexOf(value);
  if (at >= 0) list.splice(at, 1);
  else list.push(value);
  block[field] = list;
  injectRepaintBlocks();
  injectSchedulePreview();
}

function injectSetPlatform(value) {
  INJECT_PLATFORM = value;
  injectSchedulePreview();
}

function injectSetKey(value) {
  INJECT_KEY = value;
  injectSchedulePreview();
}

async function injectSave() {
  if (INJECT_SAVING) return;
  INJECT_SAVING = true;
  renderInjection();
  try {
    const response = await fetch("/api/console/injection/save", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ blocks: INJECT_DRAFT }),
    });
    const data = await response.json().catch(() => ({}));
    if (!response.ok) {
      alert("保存失败：" + (data.detail || response.status));
      return;
    }
    INJECT.blocks = data.blocks || [];
    INJECT_DRAFT = (data.blocks || []).map((block) => ({ ...block }));
  } catch (error) {
    alert("保存失败：" + error);
  } finally {
    INJECT_SAVING = false;
    if (ACTIVE === "__settings__") {
      renderInjection();
      injectPreview();
    }
  }
}

// Which platform the account-guard card is editing. "" = the global column.
let LIMITS_SCOPE = "";
// One pending edit, so typing in an input does not fire a save per keystroke.
let LIMITS_DRAFT = null;

const LIMIT_ROWS = [
  {
    key: "reserve_credits",
    name: "保留积分",
    unit: "积分",
    help: "账号余额低于该值时不再接单，避免余额被用尽后触发上游的短信提醒。"
      + "只挡收费模型：限免模型不花积分，余额见底也照常接单。"
      + "填 0 = 不保留。",
  },
  {
    key: "expiring_window_days",
    name: "临期积分优先",
    unit: "天",
    help: "账号「最早到期的积分包」（仍有剩余、且到期会真正作废）距今不超过该天数时，"
      + "分派会明显偏向它：权重在每次派发时按真实到期时间实时重算，不依赖积分刷新快照，"
      + "越接近到期越高——窗口 1 天时，剩 1 小时的权重约为剩 20 小时的 20 倍；"
      + "包里剩的积分越多还会略高（对数压缩）。为避免把单个账号打到上游限流，仍保留少量分摊："
      + "到期时间与剩余量都相同的账号等权轮换，较晚到期的账号也会分到少量流量；"
      + "这些账号都不可用时其他账号照常顶上。计算只在真正需要选号时进行，"
      + "已被会话粘滞固定的账号不会被重排。窗口外再留 10%~20%（每个账号固定、均值 15%）"
      + "的缓冲带，带内权重由 2 线性降到 1，避免到点突变；只有状态正常的积分包（status=0）"
      + "参与判定，已用尽/作废的包不计。填 0 = 关闭。",
  },
  {
    key: "expiring_share_cap",
    name: "临期优先份额上限",
    unit: "%",
    help: "在「临期积分优先」这一层里，同一账号在最近 60 秒的选择中最多占该百分比；"
      + "吃满后由窗口内其他账号接单。填 0 = 不限制。只影响临期优先层，"
      + "普通轮询与其他账号限额都不变。",
  },
  {
    key: "daily_token_limit",
    name: "每日 Token 限额",
    unit: "token",
    help: "账号当日消耗的 token 达到该值后暂停接单，次日零点（本地时区）恢复。"
      + "限免模型也计入：它不花积分，但仍消耗 token 与上游的限流窗口。"
      + "填 0 = 不限。",
  },
  {
    key: "daily_credit_limit",
    name: "每日积分限额",
    unit: "积分",
    help: "账号当日消耗的积分达到该值后暂停接单，次日零点（本地时区）恢复。"
      + "只挡收费模型：限免模型不扣积分，不受此限。"
      + "填 0 = 不限。",
  },
  {
    key: "model_daily_token_limit",
    name: "按模型每日 Token 限额",
    unit: "token",
    help: "单个模型在一个账号上的当日 token 上限，用于防止某个热门模型吃光整个账号的额度。"
      + "填 0 = 不限。目前只记录与展示，请求路径尚未按此拦截。",
  },
];

function limitPlatforms() {
  const seen = new Set();
  for (const provider of (SETTINGS.providers || [])) {
    if (provider.platform) seen.add(provider.platform);
  }
  return Array.from(seen).sort();
}

// The balance unit this platform actually reports.  Trae bills in usd, Kiro in
// invocations, ZCode in tokens -- labelling every column "积分" was how a
// credit floor ended up being compared against a dollar balance.
const CREDIT_UNITS = ["", "credit", "credits", "积分", "points"];

function platformBalanceUnit(scope) {
  for (const provider of (SETTINGS.providers || [])) {
    if (provider.platform === scope) return provider.balance_unit || "";
  }
  return "";
}

// True when this column's number cannot be read as credits.
function unitIsForeign(scope, key) {
  if (!scope) return false;
  if (key !== "reserve_credits" && key !== "daily_credit_limit") return false;
  const unit = platformBalanceUnit(scope);
  return !!unit && CREDIT_UNITS.indexOf(unit) < 0;
}

// The stored number: null means "inherit the global value", 0 means "off here".
function limitValue(key, scope) {
  const block = ((SETTINGS.account_limits || {}).limits || {})[key] || {};
  if (!scope) return Number(block.global || 0);
  const raw = (block.platforms || {})[scope];
  return raw == null ? null : Number(raw);
}

function limitDraftValue(key, scope) {
  if (LIMITS_DRAFT && LIMITS_DRAFT.key === key && LIMITS_DRAFT.scope === scope) {
    return LIMITS_DRAFT.value;
  }
  const value = limitValue(key, scope);
  return value == null ? "" : String(value);
}

function setLimitsScope(scope) {
  LIMITS_SCOPE = scope;
  LIMITS_DRAFT = null;
  renderBody();
}

function limitInput(row, scope) {
  const value = limitDraftValue(row.key, scope);
  return `<input class="limit-input mono" type="number" min="0" step="1"
    value="${esc(value)}"
    placeholder="${scope ? "继承全局 " + limitValue(row.key, "") : "0"}"
    data-key="${esc(row.key)}" data-scope="${esc(scope)}"
    oninput="limitDraft(this)" onchange="limitDraft(this)">`;
}

function limitDraft(el) {
  LIMITS_DRAFT = {
    key: el.dataset.key,
    scope: el.dataset.scope || "",
    value: String(el.value == null ? "" : el.value).trim(),
  };
}

async function postLimits(patch) {
  const response = await fetch("/api/console/settings/limits", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(patch),
  });
  if (!response.ok) throw new Error("HTTP " + response.status);
  await loadSettings();
}

async function saveLimits() {
  if (!LIMITS_DRAFT) { alert("没有改动"); return; }
  const { key, scope, value } = LIMITS_DRAFT;
  const patch = { limits: {} };
  patch.limits[key] = scope
    ? { platforms: { [scope]: value === "" ? null : Number(value) } }
    : { global: Number(value || 0) };
  try {
    await postLimits(patch);
    LIMITS_DRAFT = null;
    renderBody();
  } catch (error) {
    alert("保存失败：" + error.message);
  }
}

async function setCreditsRefreshHours(value) {
  try {
    await postLimits({ credits_refresh_hours: Number(value) });
    renderBody();
  } catch (error) {
    alert("保存失败：" + error.message);
  }
}

function accountLimitsCard() {
  const store = SETTINGS.account_limits || {};
  const platforms = limitPlatforms();
  if (LIMITS_SCOPE && platforms.indexOf(LIMITS_SCOPE) < 0) LIMITS_SCOPE = "";
  const scope = LIMITS_SCOPE;
  const chips = [["", "全局默认"]]
    .concat(platforms.map((p) => [p, PLATFORM_LABELS[p] || p]))
    .map(([key, label]) =>
      `<button class="chip${scope === key ? " on" : ""}"
        onclick="setLimitsScope('${esc(key)}')">${esc(label)}</button>`).join("");
  const rows = LIMIT_ROWS.map((row) => {
    const effective = limitValue(row.key, scope);
    // Show the unit this platform really uses, and say so plainly when the
    // field cannot apply -- an operator must not think "30" means 30 dollars
    // on Trae, or 30 invocations on Kiro.
    const foreign = unitIsForeign(scope, row.key);
    const realUnit = foreign ? (platformBalanceUnit(scope) || "其他单位") : row.unit;
    const shown = effective == null
      ? '<span class="sub">继承 ' + limitValue(row.key, "") + "</span>"
      : (effective > 0
          ? effective + " " + esc(realUnit)
          : '<span class="tag">关闭</span>');
    const unitHint = foreign
      ? `<div class="hint" style="margin:4px 0 0;color:#b45309">`
        + `该平台按 ${esc(realUnit)} 计费，积分限额不适用</div>`
      : `<div class="hint" style="margin:4px 0 0">${esc(row.unit)}</div>`;
    return `<tr>
      <td style="width:170px">${esc(row.name)}${unitHint}</td>
      <td style="width:180px">${limitInput(row, scope)}</td>
      <td class="mono" style="width:130px">${shown}</td>
      <td class="hint" style="margin:0">${esc(row.help)}</td>
    </tr>`;
  }).join("");
  const hours = store.credits_refresh_hours;
  return `
    <div class="card" data-group="limits"${SETTINGS_GROUP && SETTINGS_GROUP !== "limits" ? ' style="display:none"' : ""}>
      <div class="label">账号限额
        <span class="hint" style="margin:0">
          ${scope ? "正在编辑 " + esc(PLATFORM_LABELS[scope] || scope) : "全局默认，作用于所有平台"}
        </span></div>
      <div class="chipbar">${chips}</div>
      <table>
        <thead><tr>
          <th>护栏</th>
          <th>${scope ? esc(PLATFORM_LABELS[scope] || scope) : "全局默认"}</th>
          <th>实际生效</th>
          <th>说明</th>
        </tr></thead>
        <tbody>${rows}</tbody>
      </table>
      <p><button class="btn" onclick="saveLimits()">保存限额</button>
        <span class="hint" style="margin-left:8px">每次只存改动的那一条，保存后立即生效，不用重启。</span></p>
      <table style="margin-top:10px">
        <tr>
          <th style="width:170px">积分数据刷新间隔</th>
          <td style="width:180px">
            <input class="limit-input mono" type="number" min="0" step="1"
              value="${hours == null ? 12 : hours}" id="creditsRefreshHours">
            <span class="hint" style="margin:0">小时</span>
          </td>
          <td colspan="2" class="hint" style="margin:0">
            分派读的是账号上缓存的积分余额，只有签到 / 每日活跃会刷新它；这里给一个 TTL，
            超时的账号由后台挑最旧的刷一次。填 0 = 关闭后台刷新。
            <button class="op" onclick="setCreditsRefreshHours(document.getElementById('creditsRefreshHours').value)">保存</button>
          </td>
        </tr>
      </table>
      <div class="hint">
        ${scope
          ? "留空 = 继承全局默认值；填 0 = 只在这个平台关闭该项。"
          : "全局默认作用于所有平台；某个平台要不同数值时，切到它的标签单独设。"}
        存于 <code>data/account_limits.json</code>，每次选号都重新读取，改完下一个请求即生效。
      </div>
    </div>`;
}

// Which <details> rows the operator has opened. Keyed by a stable attribute
// rather than by position, so a row that moves or disappears cannot transfer
// its open state to a different one.
function openDetailsKeys(root) {
  const keys = [];
  (root || document).querySelectorAll("details[data-open-key]").forEach((node) => {
    if (node.open) keys.push(node.dataset.openKey);
  });
  return keys;
}

function restoreDetailsKeys(root, keys) {
  if (!keys || !keys.length) return;
  const wanted = new Set(keys);
  (root || document).querySelectorAll("details[data-open-key]").forEach((node) => {
    if (wanted.has(node.dataset.openKey)) node.open = true;
  });
}

function renderBody() {
  const root = document.getElementById("content");
  // Which rows the operator opened is *their* state, not the data's. Every
  // re-render rewrites innerHTML, and a plain rewrite collapses every
  // <details> on the page -- so capture the open keys first and put them back.
  const open = openDetailsKeys(root);
  renderBodyInner();
  restoreDetailsKeys(root, open);
}

function renderBodyInner() {
  if (ACTIVE === "__overview__") { renderMetrics(); return; }
  if (ACTIVE === "__usage__") { renderUsage(); return; }
  if (ACTIVE === "__logs__") { renderLogs(); return; }
  if (ACTIVE === "__settings__") { renderSettings(); return; }
  if (ACTIVE === "__egress__") { renderEgress(); return; }
  if (ACTIVE === "__tavily__") { renderTavily(); return; }
  if (ACTIVE === "__agents__") { renderAgents(); return; }
  if (ACTIVE === "__external__") { renderExternal(); return; }
  const provider = DATA.providers.find((item) => item.provider_id === ACTIVE);
  const root = document.getElementById("content");
  if (!provider) { root.innerHTML = '<div class="empty">没有平台</div>'; return; }
  const health = provider.health || {};
  const panel = provider.panel || {};
  const accounts = panel.accounts || [];
  const canManage = String(provider.kind || "").endsWith("-native");
  // Which buttons this adapter can honour, as the backend probed it.  This used
  // to be a platform name written into the template, so a platform gained the
  // button only by editing the HTML here.
  const actions = provider.actions || {};
  pickReset(provider.provider_id, accounts);
  const rows = accounts.map((account) => {
    const stats = USAGE_ACCOUNTS[account.account_id] || {};
    return `
    <tr>
      ${canManage ? `<td class="pickcol"><input type="checkbox" class="pick"
        data-provider="${esc(provider.provider_id)}" data-account="${esc(account.account_id)}"
        ${ACCOUNT_PICK.has(pickKey(provider.provider_id, account.account_id)) ? "checked" : ""}
        onclick="pickToggle('${esc(provider.provider_id)}','${esc(account.account_id)}')"></td>` : ""}
      <td class="mono acct-cell" title="${esc(account.account_id)}">${esc(account.account_id)}</td>
      <td class="name-cell">${canManage ? `
        <span class="name-edit">
          <input class="name-input" type="text" value="${esc(account.label || "")}"
            placeholder="${esc(account.account_id)}" title="填登录邮箱或任意备注，回车保存"
            data-saved="${esc(account.label || "")}"
            data-provider="${esc(provider.provider_id)}" data-account="${esc(account.account_id)}"
            onkeydown="nameKey(event)" onchange="saveName(this)">
          <button class="op" data-provider="${esc(provider.provider_id)}"
            data-account="${esc(account.account_id)}" onclick="saveNameBtn(this)">保存</button>
        </span>` : esc(account.label)}</td>
      <td class="${account.enabled ? "ok" : "bad"}">${account.enabled ? "启用" : "停用"}</td>
      <td>${esc(account.status)}${credentialBadge(account)}</td>
      <td class="clip-cell" title="${esc(account.detail || "")}">${esc(account.detail)}</td>
      <td>${egressCell(account, provider.provider_id)}</td>
      <td>${reserveCell(account, provider.provider_id)}</td>
      <td class="quota-cell">${quotaText(account.quota, account.account_id)}</td>
      <td class="mono">${stats.requests == null ? "-" : fmtNum(stats.requests)}</td>
      <td class="mono">${stats.total_tokens == null ? "-" : fmtCompact(stats.total_tokens)}</td>
      <td class="mono">${stats.cached_tokens == null ? "-" : fmtCompact(stats.cached_tokens)}</td>
      <td class="ops">${canManage ? `
        <button class="op" data-provider="${esc(provider.provider_id)}" data-account="${esc(account.account_id)}"
          data-label="${esc(account.label || account.account_id)}" data-action="toggle"
          data-enabled="${account.enabled ? 0 : 1}" onclick="accountAction(this)">${account.enabled ? "停用" : "启用"}</button>
        <button class="op" data-provider="${esc(provider.provider_id)}" data-account="${esc(account.account_id)}"
          data-label="${esc(account.label || account.account_id)}" data-action="test"
          onclick="accountAction(this)">测试</button>
        ${actions.refresh ? `<button class="op"
          data-provider="${esc(provider.provider_id)}" data-account="${esc(account.account_id)}"
          data-label="${esc(account.label || account.account_id)}" data-action="refresh"
          onclick="accountAction(this)">刷新凭据</button>` : ""}
        ${provider.platform === "workbuddy" ? `<button class="op"
          data-provider="${esc(provider.provider_id)}"
          onclick="openActivity('${esc(provider.provider_id)}')">活动记录</button>` : ""}
        ${CHECKIN_PLATFORMS.has(provider.platform) ? `<button class="op"
          data-provider="${esc(provider.provider_id)}" data-account="${esc(account.account_id)}"
          data-label="${esc(account.label || account.account_id)}"
          onclick="runAccountCheckin(this)">签到</button>` : ""}
        <button class="op" data-provider="${esc(provider.provider_id)}"
          onclick="exportAccount('${esc(provider.provider_id)}','${esc(account.account_id)}')">导出</button>
        <button class="op danger" data-provider="${esc(provider.provider_id)}" data-account="${esc(account.account_id)}"
          data-label="${esc(account.label || account.account_id)}" data-action="trash"
          onclick="accountAction(this)">删除</button>` : '<span class="hint">由网关管理</span>'}</td>
    </tr>`;
  }).join("");
  const modelRows = (provider.models || []).map((model) => `
    <tr>
      <td>${esc(model.id)}</td>
      <td>${esc(model.display_name || "-")}${model.note ? '<div class="sub">' + esc(model.note) + "</div>" : ""}</td>
      <td>${esc(model.upstream_model || "-")}</td>
      <td>${priceCell(model)}
          ${freeTag(model)}</td>
      <td>${model.context_window == null ? "-" : Number(model.context_window).toLocaleString()}
          ${(model.context_options || []).length ? "<br><span class='hint'>" + model.context_options.map(esc).join(" / ") + "</span>" : ""}
          ${inputCap(model) ? "<br><span class='hint'>输入上限 " + fmtNum(inputCap(model)) + "</span>" : ""}</td>
      <td>${model.max_output_tokens == null ? "-" : Number(model.max_output_tokens).toLocaleString()}</td>
      <td>${capabilityTags(model)}</td>
      <td>${effortCell(model)}</td>
      <td>${offPeakCell(model)}</td>
      <td>${defaultEffortCell(model)}</td>
    </tr>`).join("");
  root.innerHTML = `
    <div class="card">
      <div class="row">
        <div class="metric"><div class="label">健康</div>
          <div class="value ${health.ok ? "ok" : "bad"}">${health.ok ? "正常" : "异常"}</div></div>
        <div class="metric"><div class="label">延迟</div>
          <div class="value">${health.latency_ms == null ? "-" : health.latency_ms + " ms"}</div></div>
        <div class="metric"><div class="label">模型</div>
          <div class="value">${provider.model_count}</div></div>
        <div class="metric"><div class="label">账号</div>
          <div class="value">${accounts.length}</div></div>
        <div class="metric"><div class="label">托管</div>
          <div class="value">${provider.managed ? "是" : "否"}</div></div>
      </div>
      ${health.error ? `<div class="err">健康检查：${esc(health.error)}</div>` : ""}
      ${panel.error ? `<div class="err">账号读取：${esc(panel.error)}</div>` : ""}
      <div class="label">账号（${accounts.length}）
        <span class="hint" style="margin:0">${esc(PLATFORM_LABELS[provider.platform] || provider.platform)}
          · ${esc(REALM_LABELS[provider.realm] || provider.realm)}</span></div>
      <div class="chipbar">${providerPlatformChips(provider)}</div>
      ${rows ? `<table><thead><tr>${canManage ? `<th class="pickcol"><input
               type="checkbox" id="pick-all" title="全选 / 取消全选"
               onclick="pickAll('${esc(provider.provider_id)}', this.checked)"></th>` : ""}<th>账号</th><th>名称</th><th>状态</th><th>上游状态</th><th>备注</th><th>出口槽</th><th>保留额度</th><th>额度</th><th>请求</th><th>TOKEN</th><th>缓存</th><th>操作</th></tr></thead><tbody>${rows}</tbody></table>`
             : '<div class="empty">没有读到账号（可能未登录，或未配置面板密码）</div>'}
      ${provider.checkin ? `<div class="hint">每日签到 · ${esc(checkinText(provider.checkin))}
        <button class="op" onclick="runCheckin('${esc(provider.provider_id)}')">立即签到</button>
        <button class="op" onclick="captureIdentity('${esc(provider.provider_id)}')">重新采集机器身份</button></div>` : ""}
      ${canManage
        ? `<div class="hint">账号目录：<code>${esc(provider.account_dir || "-")}</code>。可以直接在控制台添加账号，或用官方客户端导出后点「重载账号」。</div>
           <p><button class="btn" onclick="openLogin('${esc(provider.provider_id)}','${esc(provider.platform)}')">添加账号</button>
              ${provider.panel && provider.panel.supports_pat
                ? `<button class="btn" onclick="openPat('${esc(provider.provider_id)}','${esc(provider.platform)}')">粘贴 PAT</button>`
                : ""}
              <button class="btn" onclick="reloadAccounts('${esc(provider.provider_id)}')">重载账号</button>
              <button class="btn" onclick="exportAccounts('${esc(provider.provider_id)}')">导出账号</button>
              <button class="btn" onclick="importAccounts('${esc(provider.provider_id)}')">导入账号</button>
              <button class="btn" onclick="refreshQuota('${esc(provider.provider_id)}', this)">刷新额度</button></p>
           <p>
              <button class="btn" id="test-all" onclick="testAllAccounts('${esc(provider.provider_id)}')">一键测试（${accounts.length}）</button>
              <button class="btn danger" id="pick-delete" disabled onclick="deletePicked('${esc(provider.provider_id)}')">删除选中</button>
              <span class="hint">一键测试逐个真实出词，串行执行，每个账号消耗一点额度；删除只移入回收站，可在 trash/ 找回。</span>
           </p>`
        : `<div class="hint">添加账号仍需打开该平台自己的登录页完成 OAuth/扫码：</div>
           <p><a class="btn" href="${esc(panel.login_url)}" target="_blank" rel="noreferrer">打开 ${esc(provider.platform)} 面板</a></p>`}
    </div>
    <div class="card">
      <div class="label">模型清单（${provider.model_count}）
        <button class="op" onclick="refreshCatalog('${esc(provider.provider_id)}')">刷新模型目录</button>
        <span class="hint">来源：${esc((provider.catalog || {}).label || "-")}${catalogAge(provider.catalog)}</span>
      </div>
      ${modelRows
        ? `<table><thead><tr><th>对外模型</th><th>显示名</th><th>上游模型</th><th>倍率</th><th>上下文</th><th>最大输出</th><th>模型能力</th><th>思考档位</th><th>错峰</th><th>默认思考档位</th></tr></thead><tbody>${modelRows}</tbody></table>
           <div class="hint">对外模型是客户端填的名字，上游模型是该平台协议真正收到的名字；字段来自上游目录，没提供的显示 -，不做推测。</div>`
        : '<div class="empty">该平台没有返回模型目录</div>'}
    </div>`;
  // The header checkbox and the delete button are painted from the live
  // selection; the table was just rebuilt, so both elements are new.
  if (canManage) syncPick(provider.provider_id);
}

// Platform switcher for the account board: the same chip row the limit board
// uses, so "which platform am I looking at" is answered the same way twice.
// External routes are skipped: they have no account board, so a chip for one
// switched to a page that could only report "0 账号" and a health check that
// never ran.
function providerPlatformChips(current) {
  const platforms = [];
  for (const provider of (DATA.providers || [])) {
    if (provider.origin === "runtime") continue;
    if (provider.platform && platforms.indexOf(provider.platform) < 0) {
      platforms.push(provider.platform);
    }
  }
  platforms.sort();
  return platforms.map((platform) => {
    const on = platform === current.platform ? " on" : "";
    return `<button class="chip${on}" onclick="switchPlatform('${esc(platform)}')">`
      + esc(PLATFORM_LABELS[platform] || platform) + "</button>";
  }).join("");
}



// One account's exit, as a picker. Replaces the old read-only 代理 column: the
// operator was shown an exit they could not change.
function reserveCell(account, providerId) {
  // 三种状态必须一眼分得清：继承平台值、显式 0（放到 0）、显式自有值。
  // 把 0 混进"继承"是最危险的错：操作员说"这个账号放开用"，界面却仍按
  // 平台下限把它停掉。
  const own = account.reserve_credits_override;
  const inherited = own == null;
  const shown = inherited ? account.reserve_credits : own;
  const label = inherited
    ? `继承 ${fmtNum(shown || 0)}`
    : (Number(own) === 0 ? "不限（放到 0）" : fmtNum(own));
  return `<span class="reserve-edit">
    <input class="reserve-input" type="number" step="0.01" min="0"
      value="${inherited ? "" : esc(String(own))}"
      data-saved="${inherited ? "" : esc(String(own))}"
      placeholder="${esc(label)}"
      title="留空=继承平台下限；0=不限；正数=本账号下限"
      data-provider="${esc(providerId)}" data-account="${esc(account.account_id)}"
      onkeydown="reserveKey(event)" onchange="saveReserve(this)">
    <button class="op" data-provider="${esc(providerId)}"
      data-account="${esc(account.account_id)}"
      onclick="saveReserveBtn(this)">保存</button>
  </span>`;
}

async function setAccountReserve(providerId, accountId, raw) {
  const response = await fetch(
    "/api/console/accounts/" + encodeURIComponent(providerId) + "/reserve",
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        account_id: accountId,
        reserve_credits_override: raw,
      }),
    }
  );
  const data = await response.json().catch(() => ({}));
  if (!response.ok) throw new Error(data.detail || response.status);
  await load();
  renderBody();
}

function reserveKey(event) {
  if (event.key !== "Enter") return;
  event.preventDefault();
  event.target.blur();
}

async function saveReserve(el) {
  const saved = el.dataset.saved;
  const raw = el.value.trim();
  if (raw === (saved == null ? "" : saved)) return;
  try {
    await setAccountReserve(
      el.dataset.provider,
      el.dataset.account,
      raw === "" ? null : Number(raw)
    );
  } catch (error) {
    alert("保存失败：" + error.message);
  }
}

async function saveReserveBtn(button) {
  const input = button.parentElement.querySelector(".reserve-input");
  if (input) await saveReserve(input);
}

function egressCell(account, providerId) {
  const bound = account.egress_id || "";
  if (bound === "inline") {
    return '<span class="hint">账号文件里的内联代理</span>';
  }
  return `<select class="egress-select" data-provider="${esc(providerId)}"
    data-account="${esc(account.account_id)}" onchange="setAccountEgress(this)">
    ${egressSlotOptions(bound)}</select>`;
}

function inputCap(model) {  // The real input ceiling, shown only when it actually governs: strictly
  // below the advertised window.  Equal values would just repeat the window.
  if (inBetween(model.max_input_tokens, 0, model.context_window)) {
    return Number(model.max_input_tokens);
  }
  if (model.context_window) {
    const extra = (model.extra || {}).max_input_tokens;
    if (inBetween(extra, 0, model.context_window)) return Number(extra);
  }
  return null;
}

function inBetween(value, low, high) {
  return value != null && value > Number(low) && value < Number(high);
}

function freeTag(model) {
  // Three different things hide behind "0×": a permanent free model, a
  // limited-time promotion, and a subscription-only model the account may not
  // be able to call at all.
  const access = model.access || (model.extra || {}).access || "";
  if (access === "trial") return '<span class="tag warn" title="限时免费，到期后按原价计费">限免</span>';
  if (access === "free") return '<span class="tag ok">免费</span>';
  if (access === "subscription") {
    const label = model.tier_label || "订阅专属";
    return '<span class="tag bad" title="仅订阅用户可用">' + esc(label) + "</span>";
  }
  if (access === "credits") return '<span class="tag">积分可用</span>';
  const value = model.is_free != null ? model.is_free : (model.extra || {}).is_free;
  if (value === true) return '<span class="tag ok">免费</span>';
  if (value === false) return '<span class="tag">付费</span>';
  return "";
}

function priceCell(model) {
  const base = model.price_factor;
  const effective = model.effective_price_factor != null
    ? model.effective_price_factor : base;
  if (effective == null) return "-";
  const head = Number(effective).toFixed(2) + "×";
  const struck = base != null && Number(base) !== Number(effective)
    ? ' <s class="hint">' + Number(base).toFixed(2) + "×</s>" : "";
  return "<b>" + head + "</b>" + struck;
}

function offPeakNow(promotion) {
  if (!promotion || !promotion.window_start || !promotion.window_end) return null;
  const now = new Date();
  // The window is declared in UTC+8; work in minutes since midnight there.
  const utc8 = new Date(now.getTime() + (now.getTimezoneOffset() + 480) * 60000);
  const minutes = utc8.getHours() * 60 + utc8.getMinutes();
  const [sh, sm] = String(promotion.window_start).split(":").map(Number);
  const [eh, em] = String(promotion.window_end).split(":").map(Number);
  const start = sh * 60 + (sm || 0);
  const end = eh * 60 + (em || 0);
  const inside = start <= end
    ? minutes >= start && minutes < end
    : minutes >= start || minutes < end;   // crosses midnight
  return { inside, start: promotion.window_start, end: promotion.window_end };
}

function offPeakCell(model) {
  const promo = model.promotion;
  if (!promo || !promo.badge) return "-";
  const badge = (promo.badge && (promo.badge.zh || promo.badge.en)) || "错峰";
  const state = offPeakNow(promo);
  const window = state ? ` ${state.start}-${state.end}` : "";
  const flag = state && state.inside
    ? '<span class="tag ok">进行中</span>'
    : '<span class="tag">未开始</span>';
  return `${esc(badge)}<div class="sub">${esc(window)} ${flag}</div>`;
}

// Capability chips.  One vocabulary for every native platform: whatever the
// upstream calls its flags, the console shows the same six words.
function capabilityTags(model) {
  const caps = model.capabilities || {};
  const vision = caps.vision != null ? caps.vision : model.supports_image;
  const tags = [];
  if (vision) {
    tags.push(["视觉", "cap-vision"]);
  } else {
    // "text-only" is a fact worth stating: a caller planning an image turn
    // needs to know this model will never see it.
    tags.push(["文本（实测无视觉）", "cap-text"]);
  }
  if (caps.tools != null ? caps.tools : model.supports_tools) tags.push(["工具", "cap-tools"]);
  if (caps.reasoning) tags.push(["推理", "cap-reason"]);
  if (caps.video) tags.push(["视频", "cap-media"]);
  if (caps.audio) tags.push(["音频", "cap-media"]);
  if (!tags.length) return "-";
  return tags.map(([label, cls]) => `<span class="cap ${cls}">${esc(label)}</span>`).join(" ");
}

// Default tier in the operator's own words, e.g. 「默认 high · 不可关闭思考」.
//: The default rung is declared inside the ladder (``default: true``) rather
//: than in a separate field, so reading only ``default_reasoning_effort``
//: printed "-" while the ladder itself said which one it was.
function defaultEffortCell(model) {
  const canDisable = model.can_disable_thinking;
  const parts = [];
  const declared = model.default_reasoning_effort
    || defaultFromLadder(model.reasoning_efforts);
  if (declared) parts.push("默认 " + declared);
  if (canDisable === true) parts.push("可关闭思考");
  else if (canDisable === false) parts.push("不可关闭思考");
  return parts.length ? esc(parts.join(" · ")) : "-";
}

function defaultFromLadder(rows) {
  for (const entry of rows || []) {
    if (entry && typeof entry === "object" && entry.default === true) {
      // Same identifier the ladder column prints, so the two read together.
      return entry.id || entry.value || entry.label || "";
    }
  }
  return "";
}

//: The ladder is a list of rungs, and the upstream describes each one as an
//: object: ``{id, value, label, description, default}``.  Printing the array
//: with ``join`` stringifies every object, which is why the column showed raw
//: JSON.  Only the value a client would send belongs here -- the human label
//: and the default are decoration, and repeating them made the cell unreadable.
function effortCell(model) {
  const rows = model.reasoning_efforts || [];
  if (!rows.length) return "-";
  const parts = rows.map((entry) => {
    if (Array.isArray(entry)) {
      // Older payloads carried ``[level, wire]`` pairs.
      const [level, wire] = entry;
      return !wire || wire === level
        ? String(level)
        : String(level) + " → " + String(wire);
    }
    if (entry && typeof entry === "object") {
      return String(entry.id || entry.value || entry.label || "-");
    }
    return String(entry);
  });
  return parts.map(esc).join(" / ");
}

function extraSummary(extra) {
  if (!extra) return "-";
  const parts = Object.entries(extra)
    .filter(([, value]) => value !== null && value !== undefined && value !== "")
    .slice(0, 4)
    .map(([key, value]) => key + "=" + (typeof value === "object" ? JSON.stringify(value) : String(value)));
  return parts.length ? parts.join(" · ") : "-";
}

function catalogAge(info) {
  if (!info || !info.at) return "";
  const seconds = Math.max(0, Math.round(Date.now() / 1000 - Number(info.at)));
  if (seconds < 60) return "（刚刚）";
  if (seconds < 3600) return "（" + Math.round(seconds / 60) + " 分钟前）";
  if (seconds < 86400) return "（" + Math.round(seconds / 3600) + " 小时前）";
  return "（" + Math.round(seconds / 86400) + " 天前）";
}

async function refreshCatalog(providerId) {
  try {
    const response = await fetch(
      "/api/console/catalog/" + encodeURIComponent(providerId) + "/refresh",
      { method: "POST" }
    );
    const data = await response.json().catch(() => ({}));
    alert(response.ok ? (data.message || "已刷新") : ("失败：" + (data.detail || ("HTTP " + response.status))));
    await load();
  } catch (error) {
    alert("请求失败：" + error);
  }
}

// Platforms whose check-in can be run one account at a time.
//
// The per-row 签到 button only exists here because these two accept a `uid`:
// minimax gained it 2026-12-12, workbuddy always had it. Qoder's scheduler
// drives an external component for the whole machine, so a per-account button
// there would be a lie -- it is deliberately absent from this set.
const CHECKIN_PLATFORMS = new Set(["minimax", "workbuddy"]);

async function runAccountCheckin(button) {
  const providerId = button.dataset.provider || "";
  const uid = button.dataset.account || "";
  const label = button.dataset.label || uid;
  if (!confirm("给这个账号签一次到？\n\n" + label +
               "\n\n只跑这一个账号，不动同平台的其他账号。")) return;
  button.disabled = true;
  try {
    const response = await fetch(
      "/api/console/checkin/" + encodeURIComponent(providerId) + "/run" +
      "?uid=" + encodeURIComponent(uid),
      { method: "POST" }
    );
    const data = await response.json().catch(() => ({}));
    if (!response.ok) {
      alert("失败：" + (data.detail || ("HTTP " + response.status)));
      return;
    }
    // The two platforms answer in different shapes and both are correct:
    // workbuddy returns {ok, results:[{uid,ok,message}]}, minimax returns
    // {ok, message, claimed[], already[], failed[]}. Reading only `results`
    // made minimax always fall through to "(没有可签的账号)" even when it had
    // just claimed the credits.
    const rows = data.results || [];
    let detail;
    if (rows.length) {
      const row = rows[0] || {};
      detail = (row.ok ? "成功" : "失败") + (row.message ? " · " + row.message : "");
    } else if (Array.isArray(data.claimed) || Array.isArray(data.failed)) {
      const bits = [];
      if ((data.claimed || []).length) bits.push("已领 " + data.earned + " 积分");
      if ((data.already || []).length) bits.push("今日已领");
      if ((data.failed || []).length) bits.push("失败 " + data.failed.length + " 个");
      detail = bits.join(" · ") || (data.message || "无结果");
    } else {
      detail = data.message || "无结果";
    }
    alert((data.ok ? "签到成功：" : "签到未成功：") + label + " · " + detail);
    await load();
  } catch (error) {
    alert("请求失败：" + error);
  } finally {
    button.disabled = false;
  }
}

async function runCheckin(providerId) {
  if (!confirm("立即执行一次签到？会绕过「每天一次」的标记强制跑一遍：失败不标记当天，成功则标记当天已完成。")) return;
  try {
    const response = await fetch(
      "/api/console/checkin/" + encodeURIComponent(providerId) + "/run",
      { method: "POST" }
    );
    const data = await response.json().catch(() => ({}));
    if (!response.ok) {
      alert("失败：" + (data.detail || ("HTTP " + response.status)));
      return;
    }
    // The server sends both a message and per-account results. Showing only the
    // results meant "没有账号可签" was invisible -- the dialog said "签到未成功：
    // (没有账号可签)", which reads like a bug rather than a reason.
    const lines = (data.results || []).map((row) =>
      (row.uid ? row.uid.slice(0, 8) + " · " : "") +
      (row.realm === "intl" ? "国际签到" : "国内签到") + " · " +
      (row.ok ? "成功" : "失败")
    ).join(" ｜ ");
    const detail = lines || data.message || "(没有账号可签)";
    alert((data.ok ? "签到成功：" : "签到未成功：") + detail);
    await load();
  } catch (error) {
    alert("请求失败：" + error);
  }
}

async function captureIdentity(providerId) {
  if (!confirm("重新采集机器身份？\n\n会运行一次 Qoder 客户端的 runtime-info 组件并覆盖本地缓存。换机/重装后用这个恢复签到。")) return;
  try {
    const response = await fetch(
      "/api/console/checkin/" + encodeURIComponent(providerId) + "/capture",
      { method: "POST" }
    );
    const data = await response.json().catch(() => ({}));
    alert(response.ok ? (data.message || "已采集") : ("失败：" + (data.detail || ("HTTP " + response.status))));
    await load();
  } catch (error) {
    alert("请求失败：" + error);
  }
}

function checkinText(checkin) {
  if (!checkin) return "";
  // The API answers {ok, results:[{uid, ...}]}; reading it as a single record
  // made every field undefined and the line render as "身份来源：缺失".
  const rows = Array.isArray(checkin.results) ? checkin.results : [checkin];
  if (!rows.length) return "没有账号";
  const parts = [];
  const intl = rows.filter((r) => r.realm === "intl");
  const cn = rows.filter((r) => r.realm !== "intl");
  if (cn.length) {
    const first = cn[0];
    const identity = first.identity || {};
    const sourceText = {
      env: "环境变量",
      file: "本地缓存",
      component: "官方组件（尚未采集）",
      absent: "缺失",
    }[identity.source || "?"] || (identity.source || "?");
    parts.push("国内 " + cn.length + " 个 · 身份来源：" + sourceText);
    if (identity.machine_code) parts.push("机器码 " + identity.machine_code);
  }
  if (intl.length) {
    const done = intl.filter((r) => r.state === "already" || r.state === "checked").length;
    parts.push("国际签到 " + done + "/" + intl.length + " 今日已完成");
  }
  return parts.join(" · ");
}

// PAT accounts live on a short pair: the access token rotates, the refresh
// token cannot be renewed at all. A row that only says "ready" hides the one
// deadline that needs acting on, so it gets a badge of its own.
function credentialBadge(account) {
  const hours = account.credential_hours_left;
  if (hours === null || hours === undefined) return "";
  if (hours <= 0) {
    return " <span class='tag bad' title='refresh token 已过期，只能重新生成 PAT'>需重发 PAT</span>";
  }
  if (hours <= 12) {
    return " <span class='tag warn' title='refresh token 即将过期'>凭证剩 " + hours + "h</span>";
  }
  return " <span class='tag' title='refresh token 剩余有效期'>凭证剩 " + hours + "h</span>";
}

function quotaText(quota, accountId) {  if (!quota) return "-";
  if (!quota.available) {
    const link = quota.detail_url
      ? " <a class='btn' href='" + esc(quota.detail_url) + "' target='_blank' rel='noreferrer'>查看</a>"
      : "";
    return "<span class='hint'>" + esc(quota.reason || "不可用") + "</span>" + link;
  }
  const remainingText = quota.remaining < 0 ? "不限" : quota.remaining;
  const detail = (quota.parts || []).length
    ? " <a class='op' onclick=\"openQuota('" + esc(accountId || "") + "')\">明细</a>"
    : "";
  const exceeded = quota.exceeded ? " <span class='bad'>已超限</span>" : "";
  // Served from the last good reading because the refresh did not answer.
  // The number is still true, only older, so it is shown with its age rather
  // than replaced by "quota timed out".
  const stale = quota.stale_seconds
    ? " <span class='hint'>· " + ageText(quota.stale_seconds) + "前</span>"
    : "";
  const total = quota.total === null || quota.total === undefined
    ? "-" : quota.total;
  return "<b>" + remainingText + "</b> / " + total + detail + exceeded + stale;
}

function ageText(seconds) {
  const value = Number(seconds) || 0;
  if (value < 90) return Math.round(value) + " 秒";
  if (value < 5400) return Math.round(value / 60) + " 分钟";
  return Math.round(value / 3600) + " 小时";
}

const QUOTA_STATUS = {
  active: "生效中",
  expiring: "即将到期",
  used_up: "已用完",
  expired: "已过期",
};

function quotaStatusTag(status) {
  const label = QUOTA_STATUS[status] || status || "-";
  const cls = status === "used_up" || status === "expired" ? "bad"
    : status === "expiring" ? "warn" : "ok";
  return "<span class='tag " + cls + "'>" + esc(label) + "</span>";
}

function quotaExpiryText(part) {
  if (!part.expires_at) return "<span class='hint'>长期有效</span>";
  const days = part.expires_in_days;
  const left = days === null || days === undefined ? ""
    : days > 0 ? "<span class='tag " + (days <= 3 ? "warn" : "") + "'>剩 " + days + " 天</span>"
    : "<span class='bad'>已到期</span>";
  return left + "<div class='hint'>" + esc(part.expires_at) + "</div>";
}

function openQuota(accountId) {
  let quota = null;
  let label = "";
  for (const provider of ((DATA && DATA.providers) || [])) {
    for (const account of ((provider.panel || {}).accounts || [])) {
      if (account.account_id === accountId) {
        quota = account.quota;
        label = account.label || accountId;
      }
    }
  }
  if (!quota || !quota.available) return;
  const soonest = quota.earliest_expiring;
  const soonestText = soonest
    ? "<b>" + soonest.remaining + "</b> 积分<div class='hint'>" +
      esc(soonest.expires_at || "") + (soonest.expires_in_days != null
        ? " · 剩 " + soonest.expires_in_days + " 天" : "") + "</div>"
    : "<span class='hint'>无即将过期</span>";
  const cards =
    "<div class='quota-cards'>" +
      "<div class='quota-card'><div class='hint'>剩余可用</div><div class='qbig ok'>" + quota.remaining + "</div></div>" +
      "<div class='quota-card'><div class='hint'>累计消耗</div><div class='qbig'>" + quota.used + "</div></div>" +
      "<div class='quota-card'><div class='hint'>累计发放</div><div class='qbig'>" + quota.total + "</div></div>" +
      "<div class='quota-card'><div class='hint'>最近将过期</div><div class='qmid'>" + soonestText + "</div></div>" +
    "</div>";
  const pct = quota.utilization || 0;
  const bar =
    "<div class='quota-usage'><span class='hint'>额度利用率 " + pct + "%</span>" +
    "<div class='quota-bar'><i style='width:" + Math.min(100, pct) + "%'></i></div></div>";
  const rows = (quota.parts || []).map((part) => {
    const util = part.total > 0 ? Math.round((part.used / part.total) * 1000) / 10 : 0;
    return "<tr><td>" + esc(part.name) +
      (part.grant_reason ? "<div class='hint'>" + esc(part.grant_reason) + "</div>" : "") +
      (part.package_code ? "<div class='hint mono'>" + esc(part.package_code) + "</div>" : "") +
      "</td><td>" + quotaStatusTag(part.status) + "</td>" +
      "<td>" + quotaExpiryText(part) + "</td>" +
      "<td>" + part.total + "</td><td>" + part.used + "</td>" +
      "<td><b>" + part.remaining + "</b></td>" +
      "<td>" + util + "%</td></tr>";
  }).join("");
  const table =
    "<div class='table-wrap'><table class='wide'><thead><tr>" +
    "<th>套餐包 / 来源与属性</th><th>状态</th><th>到期倒计时 / 有效期</th>" +
    "<th>总额度</th><th>已用</th><th>剩余可用</th><th>利用率</th>" +
    "</tr></thead><tbody>" + rows + "</tbody></table></div>";
  document.getElementById("quota-title").textContent = label + " · 积分明细";
  document.getElementById("quota-body").innerHTML = cards + bar + table;
  document.getElementById("quota-mask").style.display = "flex";
}

function closeQuota() {
  document.getElementById("quota-mask").style.display = "none";
}

let IMPORT_PROVIDER = "";

async function exportAccounts(providerId) {
  try {
    const response = await fetch(
      "/api/console/accounts/" + encodeURIComponent(providerId) + "/export"
    );
    const data = await response.json().catch(() => ({}));
    if (!response.ok) {
      alert("导出失败：" + (data.detail || ("HTTP " + response.status)));
      return;
    }
    const blob = new Blob([JSON.stringify(data, null, 2)], {
      type: "application/json",
    });
    const link = document.createElement("a");
    link.href = URL.createObjectURL(blob);
    link.download = "apihub-" + providerId + "-accounts.json";
    link.click();
    URL.revokeObjectURL(link.href);
  } catch (error) {
    alert("导出失败：" + error);
  }
}

async function exportAccount(providerId, accountId) {
  try {
    const response = await fetch(
      "/api/console/accounts/" + encodeURIComponent(providerId) + "/export"
    );
    const data = await response.json().catch(() => ({}));
    if (!response.ok) {
      alert("导出失败：" + (data.detail || ("HTTP " + response.status)));
      return;
    }
    const row = (data.accounts || []).find(
      (item) => String(item.uid || item.id || "") === String(accountId)
    );
    if (!row) {
      alert("导出文件里找不到这个账号");
      return;
    }
    const blob = new Blob([JSON.stringify(row, null, 2)], {
      type: "application/json",
    });
    const link = document.createElement("a");
    link.href = URL.createObjectURL(blob);
    link.download = "apihub-" + providerId + "-" + accountId + ".json";
    link.click();
    URL.revokeObjectURL(link.href);
  } catch (error) {
    alert("导出失败：" + error);
  }
}

function importAccounts(providerId) {
  IMPORT_PROVIDER = providerId;
  const input = document.getElementById("account-import-file");
  input.value = "";
  input.click();
}

async function doImportAccounts(input) {
  const file = input.files && input.files[0];
  if (!file) return;
  let document_;
  try {
    document_ = JSON.parse(await file.text());
  } catch (error) {
    alert("JSON 解析失败：" + error);
    return;
  }
  // Accept either one account object or the provider export document.
  const rows = Array.isArray(document_.accounts) ? document_.accounts : [document_];
  if (!rows.length) {
    alert("文件里没有账号");
    return;
  }
  let ok = 0;
  const failures = [];
  for (const row of rows) {
    try {
      const response = await fetch(
        "/api/console/accounts/" + encodeURIComponent(IMPORT_PROVIDER) + "/import",
        {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(row),
        }
      );
      const data = await response.json().catch(() => ({}));
      if (response.ok && data.ok !== false) {
        ok += 1;
      } else {
        failures.push(data.message || data.detail || ("HTTP " + response.status));
      }
    } catch (error) {
      failures.push(String(error));
    }
  }
  await load();
  alert(
    "导入完成：成功 " + ok + "，失败 " + failures.length +
    (failures.length ? "\n" + failures.slice(0, 5).join("\n") : "")
  );
}

async function reloadAccounts(providerId) {  try {
    const response = await fetch(
      "/api/console/accounts/" + encodeURIComponent(providerId) + "/reload",
      { method: "POST" }
    );
    const data = await response.json().catch(() => ({}));
    alert(response.ok ? (data.message || "已重载") : ("失败：" + (data.detail || ("HTTP " + response.status))));
    await load();
  } catch (error) {
    alert("请求失败：" + error);
  }
}

// Read this platform's balances from upstream right now, bypassing the 60 s
// per-account TTL. The button reports its own state because a cold read can
// take seconds (minimax 8 s, orca 2.5 s): leaving it looking idle invites a
// second click, which queues a second upstream read for the same numbers.
async function refreshQuota(providerId, button) {
  const label = button ? button.textContent : "";
  if (button) { button.disabled = true; button.textContent = "刷新中…"; }
  try {
    const response = await fetch(
      "/api/console/providers/" + encodeURIComponent(providerId) + "/quota/refresh",
      { method: "POST" }
    );
    const data = await response.json().catch(() => ({}));
    if (!response.ok) {
      alert("刷新失败：" + (data.detail || ("HTTP " + response.status)));
      return;
    }
    // Splice the fresh numbers into DATA rather than refetching the overview:
    // a full reload would also re-read every other platform's balances, which
    // is exactly the cost this button exists to avoid.
    const card = (data || {}).provider;
    const list = (DATA.providers || []);
    const index = list.findIndex((item) => item.provider_id === providerId);
    if (card && index >= 0) list[index] = card;
    const missing = ((card || {}).panel || {}).accounts || [];
    if (!missing.length) alert("上游没有返回额度，保留上一次读数。");
    renderBody();
  } catch (error) {
    alert("请求失败：" + error);
  } finally {
    if (button) { button.disabled = false; button.textContent = label; }
  }
}

let LOGIN = null;
//: Provider whose PAT dialog is open (the dialog is shared with login).
let PAT_PROVIDER = "";

function closeLogin() {
  stopLoginTimer();
  LOGIN = null;
  document.getElementById("login-mask").style.display = "none";
}

function stopLoginTimer() {
  if (LOGIN && LOGIN.timer) { clearInterval(LOGIN.timer); LOGIN.timer = null; }
}

let AGENTS = null;
let PICK_TARGET = null;
let PICK_SELECTED = new Set();



function isNativeProvider(provider) {
  return String((provider && provider.kind) || "").endsWith("-native");
}

function freeModels() {
  // Every platform's models -- native and sidecar alike.  Filtering to
  // ``-native`` used to drop agnes / amd / kilo / modelscope / nvidia /
  // sensenova / zhipu entirely, so a one-click config wrote only the native
  // platforms' models (2026-12-15).
  const out = [];
  const providers = (DATA && DATA.providers) || [];
  for (let i = 0; i < providers.length; i++) {
    const provider = providers[i];
    const models = provider.models || [];
    for (let j = 0; j < models.length; j++) {
      const model = models[j];
      if (model.requires_plan === true) continue;
      out.push(model.id);
    }
  }
  return out;
}

// ---------------------------------------------------------------------------
// 外接模型：console-created providers.
//
// Two ways in, mirroring the reference implementation: pick a provider the
// gateway already knows about, or declare a new route by hand.  The split
// exists because the two ask for different things -- a known provider needs
// only a key, while a hand-declared route must supply the endpoint, the
// protocol and at least one model, since nothing can default them.
// ---------------------------------------------------------------------------

let EXTERNAL = null;
//: Which mode the add card is showing.  Kept outside the draft so switching
//: tabs does not lose what was typed on the other one.
let EXT_MODE = "known";
//: The draft being edited.  ``editing`` is the provider id, or "" for a new
//: one.  Model rows are objects so an empty row survives a repaint.
let EXT_DRAFT = null;
//: Rows the 「获取可用模型」 picker is showing, and which are ticked.
let EXT_PICK = null;

//: The in-flight or finished result of 「测试」 on one key.  Kept out of the
//: provider object so a refresh of the list cannot wipe a result the operator
//: is still reading.
let EXT_KEY_TEST = null;

//: Per-model test result, same reasoning as ``EXT_KEY_TEST``.
let EXT_MODEL_TEST = null;

//: The 「＋ 添加密钥」 box for one provider.  ``providerId`` is what ties it to a
//: tab -- switching tabs must not leave a half-typed key attached to the wrong
//: route.
let EXT_KEY_ADD = null;
//: In-flight credential renewal for an external route (kilo's device grant).
let EXT_RENEW = null;
//: Console-session paste box for a platform whose quota needs one.
let EXT_SESSION = null;

//: The model editor.  ``providerId`` + ``previous`` identify the row on the
//: server (``previous`` names the id before a rename); ``row`` is the same
//: shape the provider form edits, so one renderer serves both.
let EXT_MODEL_EDIT = null;

const EXT_KNOWN = [
  { id: "openai", label: "OpenAI", base_url: "https://api.openai.com/v1" },
  { id: "deepseek", label: "DeepSeek", base_url: "https://api.deepseek.com/v1" },
  { id: "moonshot", label: "Moonshot / Kimi", base_url: "https://api.moonshot.cn/v1" },
  { id: "zhipu", label: "智谱 GLM", base_url: "https://open.bigmodel.cn/api/paas/v4" },
  { id: "dashscope", label: "阿里百炼", base_url: "https://dashscope.aliyuncs.com/compatible-mode/v1" },
  { id: "siliconflow", label: "硅基流动", base_url: "https://api.siliconflow.cn/v1" },
  { id: "openrouter", label: "OpenRouter", base_url: "https://openrouter.ai/api/v1" },
  { id: "groq", label: "Groq", base_url: "https://api.groq.com/openai/v1" },
];

//: Endpoint examples per protocol.  Only OpenAI is offered: the outbound
//: encoder is ``to_openai_body`` and the URL is always ``/chat/completions``,
//: so a second choice here would be a selector that writes a value no code
//: reads -- and the first request would be the thing that says so.
const EXT_PROTOCOLS = [
  { value: "openai", label: "OpenAI Chat Completions", placeholder: "https://api.example.com/v1" },
];



//: How one route authenticates, said in the one way that is true for it.
//:
//: The column used to report only whether an API key was stored, so the seven
//: native platforms -- which authenticate through account files and have no
//: key to store -- all read "未设置" while working fine.  A page that calls a
//: working route unconfigured is worse than one that says nothing.
function extAuthCell(provider) {
  const accounts = provider.accounts;
  if (typeof accounts === "number") {
    return accounts > 0
      ? `<span class="tag ok">账号 ${accounts} 个</span>`
      : '<span class="tag bad">没有账号</span>';
  }
  if (provider.has_key) {
    //: A pool is worth saying out loud: the operator pasted several keys so
    //: that a 429 on one would not stop the route, and the column is where
    //: they check that it took.
    const count = Number(provider.key_count || 0);
    if (count > 1) return `<span class="tag ok">密钥 ${count} 把</span>`;
    return provider.key_hint && provider.key_hint !== "已保存"
      ? `<span class="tag ok">密钥 · ${esc(provider.key_hint)}</span>`
      : '<span class="tag ok">已保存密钥</span>';
  }
  return '<span class="tag bad">未设置</span>';
}

function extProtocolLabel(value) {
  const hit = EXT_PROTOCOLS.find((item) => item.value === value);
  return hit ? hit.label : value;
}

function extProtocolPlaceholder(value) {
  const hit = EXT_PROTOCOLS.find((item) => item.value === value);
  return hit ? hit.placeholder : "https://api.example.com/v1";
}

function extBlankDraft() {
  return {
    id: "",
    base_url: "",
    protocol: "openai",
    api_key: "",
    key_touched: false,
    //: Not saved on the provider: a probe proxy describes this machine's
    //: network, and persisting it would make a route depend on a local port.
    proxy: "",
    models: [extBlankModel()],
    timeout_seconds: 120,
    max_rpm: 30,
  };
}

//: One model row.  Everything here is what the operator declares about the
//: model, and the backend stores it verbatim: capacities, which inputs it
//: takes, whether it calls tools, whether it thinks, and how each reasoning
//: level is spelled on the wire.
function extBlankModel(id) {
  return {
    id: id || "",
    name: "",
    context_window: "",
    max_output_tokens: "",
    //: The number this field was loaded from, kept apart from the text shown
    //: so an untouched field round-trips exactly (see extCapacityValue).
    context_window_orig: undefined,
    max_output_tokens_orig: undefined,
    context_window_dirty: false,
    max_output_tokens_dirty: false,
    input_modalities: ["text"],
    supports_tools: true,
    supports_reasoning: false,
    can_disable_thinking: false,
    reasoning_efforts: [],
    default_reasoning_effort: "",
    open: !id,
  };
}

//: Which levels the ladder editor offers, in escalation order.  Same list the
//: backend validates against, so the select can never produce a value the
//: save would refuse.
const EXT_LEVELS = ["off", "minimal", "low", "medium", "high", "xhigh", "max"];

//: The ladder a thinking switch turns on.  Four rungs including ``off``, which
//: is the shape most OpenAI-compatible gateways accept: ``off`` is expressed by
//: omitting ``reasoning_effort`` entirely, so it costs nothing when unused and
//: saves the operator from adding the rung by hand every time.
const EXT_LEVEL_DEFAULTS = ["off", "low", "medium", "high"];

//: Wire value for a level.  ``off`` sends nothing, which is how the parameter
//: is spelled -- there is no ``"off"`` on the wire.
function extLevelWire(level) {
  return level === "off" ? "" : level;
}

function extModelFromSpec(spec, fallbackId) {
  const row = extBlankModel(fallbackId || spec.id || "");
  row.name = spec.name || "";
  row.context_window = extFormatCapacity(spec.context_window);
  row.max_output_tokens = extFormatCapacity(spec.max_output_tokens);
  //: The exact numbers behind that text.  ``1024K`` is ambiguous between
  //: 1024000 and 1048576, so an untouched field is saved from here rather
  //: than from the string (see extCapacityValue).
  row.context_window_orig = spec.context_window;
  row.max_output_tokens_orig = spec.max_output_tokens;
  row.input_modalities = Array.isArray(spec.input_modalities) && spec.input_modalities.length
    ? spec.input_modalities.slice() : ["text"];
  row.supports_tools = spec.supports_tools !== false;
  row.supports_reasoning = !!spec.supports_reasoning;
  row.can_disable_thinking = !!spec.can_disable_thinking;
  row.reasoning_efforts = (spec.reasoning_efforts || [])
    .map((pair) => ({ level: String(pair[0]), wire: pair[1] == null ? "" : String(pair[1]) }));
  row.default_reasoning_effort = spec.default_reasoning_effort || "";
  return row;
}

function extDraftFrom(provider) {
  const specs = new Map(
    (provider.model_specs || []).map((spec) => [spec.id, spec])
  );
  return {
    id: provider.id,
    base_url: provider.base_url,
    protocol: provider.protocol || "openai",
    api_key: "",
    // A stored key is never sent back, so the field starts blank and blank
    // means "keep it".  ``key_touched`` records whether the operator actually
    // typed, so an empty submit does not silently wipe the key.
    key_touched: false,
    has_key: provider.has_key,
    //: Reset on every edit: the proxy is a property of the probe, and a value
    //: carried over from a previous provider would be used without being seen.
    proxy: "",
    // A model with no declared spec still gets a row: the id is the routing
    // fact, and the capabilities are simply undeclared.
    models: (provider.models || []).map((model) =>
      specs.has(model) ? extModelFromSpec(specs.get(model), model) : extBlankModel(model)
    ),
    timeout_seconds: provider.timeout_seconds || 120,
    max_rpm: provider.max_rpm || 30,
  };
}

//: Which model list the card's handlers write to.  The provider form edits
//: ``EXT_DRAFT.models``; the standalone editor edits a one-row array of its
//: own.  One resolver keeps every handler from caring which surface it is on,
//: so the card markup is written once.
function extModelList() {
  if (EXT_MODEL_EDIT) return [EXT_MODEL_EDIT.row];
  return EXT_DRAFT ? EXT_DRAFT.models : null;
}

function extModelAt(index) {
  const list = extModelList();
  return list ? list[index] : null;
}

//: Redraw whichever surface the edit happened on.  A handler that always
//: called ``renderExternal`` would leave the dialog's own fields stale.
function extModelRepaint(message) {
  if (EXT_MODEL_EDIT) { renderExternalModelEdit(); return; }
  renderExternal(message);
}

function extBadges(row) {
  const out = [];
  const inputs = row.input_modalities || [];
  if (inputs.includes("image")) out.push('<span class="ext-cap on">图片</span>');
  if (inputs.includes("video")) out.push('<span class="ext-cap on">视频</span>');
  if (!row.supports_tools) out.push('<span class="ext-cap">无工具</span>');
  if (row.supports_reasoning) {
    const levels = (row.reasoning_efforts || []).filter((e) => e.level !== "off").length;
    out.push('<span class="ext-cap on">思考 ' + levels + " 档</span>");
  }
  return out.join("");
}

//: The fields of one model, without the collapsible head.  Shared by the
//: provider form's card and the standalone editor: the same facts are being
//: declared, so a second set of inputs would be a second thing to keep in sync.
function extModelFields(row, index, options) {
  const opts = options || {};
  const inputs = row.input_modalities || [];
  const modal = (value) =>
    `<label class="ext-chk"><input type="checkbox" ${inputs.includes(value) ? "checked" : ""}
      onchange="extModelToggle(${index},'input_modalities','${value}',this.checked)">
      <span>${value === "text" ? "文本" : value === "image" ? "图片" : "视频"}</span></label>`;
  const reasoning = row.reasoning_efforts || [];
  const usedLevels = new Set(reasoning.map((entry) => entry.level));
  const levelOptions = (current) => EXT_LEVELS
    .filter((level) => level === current || !usedLevels.has(level))
    .map((level) =>
      `<option value="${level}" ${level === current ? "selected" : ""}>${level}</option>`
    ).join("");
  const ladderRows = reasoning.map((entry, at) => {
    const isOff = entry.level === "off";
    return `
      <div class="ext-ladder-row">
        <select onchange="extModelLevelChange(${index},${at},this.value)">
          ${levelOptions(entry.level)}
        </select>
        <input type="text" class="mono-input" value="${esc(entry.wire)}"
          placeholder="${isOff ? "关闭思考（不发送）" : esc(entry.level)}"
          ${isOff ? "disabled" : ""}
          aria-invalid="${!isOff && !String(entry.wire || "").trim() ? "true" : "false"}"
          oninput="extModelLevelWire(${index},${at},this.value)">
        <button class="op danger" onclick="extModelLevelRemove(${index},${at})">删除</button>
      </div>`;
  }).join("");
  const ladderEmpty = reasoning.length === 0
    ? '<div class="ext-hint">还没声明档位。开启后默认给 off / low / medium / high 四档。</div>'
    : "";
  const canAdd = EXT_LEVELS.some((level) => !usedLevels.has(level));
  //: A dialog has no collapsible wrapper, so the head's rename affordance
  //: moves into the body: without it the row could not be created at all,
  //: since a new model has no id yet.
  const idHint = opts.dialog
    ? '<span class="ext-hint">改这里的 ID 等于重命名；保存后旧的从目录消失。</span>'
    : "";

  return `
    <div class="ext-fields">
      <div class="ext-sub">
        <label>模型 ID</label>
        <input type="text" class="mono-input" value="${esc(row.id)}" placeholder="gpt-4o"
          oninput="extModelEdit(${index},'id',this.value)">
        ${idHint}
      </div>
      <div class="ext-sub">
        <label>显示名称</label>
        <input type="text" value="${esc(row.name)}" placeholder="留空用模型 ID"
          oninput="extModelEdit(${index},'name',this.value)">
      </div>
      <div class="ext-sub">
        <label>上下文窗口</label>
        <input type="text" value="${esc(row.context_window)}" placeholder="128K"
          oninput="extModelEdit(${index},'context_window',this.value)"
          onblur="extCapacityBlur(this,${index},'context_window')">
        <span class="ext-hint cap" style="display:none"></span>
      </div>
      <div class="ext-sub">
        <label>最大输出</label>
        <input type="text" value="${esc(row.max_output_tokens)}" placeholder="8K"
          oninput="extModelEdit(${index},'max_output_tokens',this.value)"
          onblur="extCapacityBlur(this,${index},'max_output_tokens')">
        <span class="ext-hint cap" style="display:none"></span>
      </div>
    </div>

    <div class="ext-caps">
      <span class="ext-caps-label">输入类型</span>
      ${modal("text")}${modal("image")}${modal("video")}
    </div>

    <div class="ext-caps">
      <span class="ext-caps-label">模型能力</span>
      <label class="ext-chk">
        <input type="checkbox" ${row.supports_tools ? "checked" : ""}
          onchange="extModelFlag(${index},'supports_tools',this.checked)">
        <span>工具调用</span></label>
      <label class="ext-chk">
        <input type="checkbox" ${row.supports_reasoning ? "checked" : ""}
          onchange="extModelReasoningSwitch(${index},this.checked)">
        <span>思考模式</span></label>
      <label class="ext-chk">
        <input type="checkbox" ${row.can_disable_thinking ? "checked" : ""}
          ${row.supports_reasoning ? "" : "disabled"}
          onchange="extModelFlag(${index},'can_disable_thinking',this.checked)">
        <span>可关闭思考</span></label>
    </div>

    ${row.supports_reasoning ? `
    <div class="ext-ladder">
      <div class="ext-ladder-head">
        <span>推理档位</span>
        <span class="grow"></span>
        <span class="ext-hint">API 参数值写入请求的 reasoning_effort</span>
      </div>
      ${ladderRows}
      ${ladderEmpty}
      <button class="ext-ladder-add" ${canAdd ? "" : "disabled"}
        onclick="extModelLevelAdd(${index})">＋ 添加档位</button>
    </div>` : ""}`;
}

function extModelRow(row, index) {
  const open = !!row.open;
  const idText = String(row.id || "").trim();
  const removable = !EXT_MODEL_EDIT && (EXT_DRAFT || { models: [] }).models.length > 1;

  return `
    <div class="ext-entry ${open ? "open" : ""}">
      <div class="ext-entry-head" onclick="extModelToggleOpen(${index})">
        <span class="ext-entry-caret">▶</span>
        <span class="ext-entry-id ${idText ? "" : "blank"}">${esc(idText || "（未填模型 ID）")}</span>
        ${row.name ? `<span class="ext-entry-name">${esc(row.name)}</span>` : ""}
        <span class="ext-entry-badges">${extBadges(row)}</span>
        <button class="op danger" onclick="event.stopPropagation();extModelRemove(${index})"
          ${removable ? "" : "disabled"}>删除</button>
      </div>
      ${open ? `<div class="ext-entry-body">${extModelFields(row, index, {})}</div>` : ""}
    </div>`;
}

function extModelEdit(index, field, value) {
  const row = extModelAt(index);
  if (!row) return;
  row[field] = value;
  if (field === "context_window" || field === "max_output_tokens") row[field + "_dirty"] = true;
}

//: Blur-time capacity check.  Marking the field on every keystroke would turn
//: the box red while the operator is still typing ``1024``, so the warning
//: waits until they leave the field -- but it does not wait for the save,
//: because a save that silently drops the number is the thing being prevented.
function extCapacityBlur(input, index, field) {
  const row = extModelAt(index);
  if (!row) return;
  const problem = extCapacityProblem(row[field]);
  input.classList.toggle("bad", !!problem);
  const hint = input.parentElement
    ? input.parentElement.querySelector(".ext-hint.cap")
    : null;
  if (hint) {
    hint.textContent = problem;
    hint.classList.toggle("bad", !!problem);
    hint.style.display = problem ? "" : "none";
  }
}

function extModelFlag(index, field, value) {
  const row = extModelAt(index);
  if (!row) return;
  row[field] = !!value;
  extModelRepaint();
}

//: Turning thinking off clears the ladder too: a saved ladder with the switch
//: off would be a parameter the form promises and the request never sends.
function extModelReasoningSwitch(index, on) {
  const row = extModelAt(index);
  if (!row) return;
  row.supports_reasoning = !!on;
  if (!on) {
    row.reasoning_efforts = [];
    row.can_disable_thinking = false;
    row.default_reasoning_effort = "";
  } else if (!row.reasoning_efforts.length) {
    row.reasoning_efforts = EXT_LEVEL_DEFAULTS.map((level) => ({
      level,
      wire: extLevelWire(level),
    }));
    // Declaring ``off`` is what asserts the model can stop thinking, so the
    // published capability follows the ladder instead of contradicting it.
    row.can_disable_thinking = true;
  }
  extModelRepaint();
}

function extModelToggle(index, field, value, on) {
  const row = extModelAt(index);
  if (!row) return;
  const current = new Set(row[field] || []);
  if (on) current.add(value); else current.delete(value);
  // Text is always implied: a model that accepts nothing could serve no
  // request, so the last remaining input type cannot be unticked.
  if (current.size === 0) current.add("text");
  row[field] = ["text", "image", "video"].filter((item) => current.has(item));
  extModelRepaint();
}

function extModelToggleOpen(index) {
  const row = extModelAt(index);
  if (!row) return;
  row.open = !row.open;
  extModelRepaint();
}

function extModelLevelAdd(index) {
  const row = extModelAt(index);
  if (!row) return;
  const used = new Set(row.reasoning_efforts.map((entry) => entry.level));
  // Walk up from the highest *thinking* level already declared, then fall back
  // to any unused level.  ``off`` sits at index 0 of the level list, so a walk
  // over the raw order would never reach it -- it is the one level an operator
  // adds deliberately, and it belongs at the end of the walk, not the start.
  const thinking = row.reasoning_efforts.filter((entry) => entry.level !== "off");
  const highest = Math.max(
    -1,
    ...thinking.map((entry) => EXT_LEVELS.indexOf(entry.level))
  );
  const level =
    EXT_LEVELS.find((item, at) => at > highest && !used.has(item)) ||
    EXT_LEVELS.find((item) => !used.has(item));
  if (!level) return;
  row.reasoning_efforts.push({ level, wire: extLevelWire(level) });
  extModelRepaint();
}

function extModelLevelRemove(index, at) {
  const row = extModelAt(index);
  if (!row) return;
  const removed = row.reasoning_efforts[at];
  row.reasoning_efforts.splice(at, 1);
  if (removed && row.default_reasoning_effort === removed.level) {
    row.default_reasoning_effort = "";
  }
  extModelRepaint();
}

function extModelLevelChange(index, at, level) {
  const row = extModelAt(index);
  if (!row) return;
  const entry = row.reasoning_efforts[at];
  if (!entry) return;
  const previous = entry.level;
  entry.level = level;
  // A wire value that was merely the old level's name follows the rename; a
  // hand-written one is left alone, because it was typed against the
  // provider's docs and renaming the level does not change what it means.
  if (entry.wire === previous || level === "off") entry.wire = level === "off" ? "" : level;
  if (row.default_reasoning_effort === previous) row.default_reasoning_effort = level;
  extModelRepaint();
}

function extModelLevelWire(index, at, value) {
  const row = extModelAt(index);
  if (!row) return;
  const entry = row.reasoning_efforts[at];
  if (entry) entry.wire = value;
}

function extModelRemove(index) {
  if (!EXT_DRAFT || EXT_DRAFT.models.length <= 1) return;
  EXT_DRAFT.models.splice(index, 1);
  renderExternal();
}

function extModelAdd() {
  if (!EXT_DRAFT) return;
  EXT_DRAFT.models.push(extBlankModel());
  renderExternal();
}

function extKnownPick(providerId) {
  if (!EXT_DRAFT) return;
  const known = EXT_KNOWN.find((item) => item.id === providerId);
  if (!known) return;
  EXT_DRAFT.id = known.id;
  EXT_DRAFT.base_url = known.base_url;
  renderExternal();
}

function extFieldEdit(field, value) {
  if (!EXT_DRAFT) return;
  EXT_DRAFT[field] = value;
  if (field === "api_key") EXT_DRAFT.key_touched = true;
  // The button's disabled state is computed inside renderExternal, and a
  // keystroke deliberately does not repaint -- repainting would take the caret
  // out of the field mid-word.  Without this the address could be filled in and
  // 「获取可用模型」 stayed grey, so a hand-filled provider could never reach
  // the picker.
  if (field === "base_url") extDiscoverChrome();
}

function extDiscoverChrome() {
  const button = document.getElementById("ext-discover");
  if (!button) return;
  const ready = String((EXT_DRAFT || {}).base_url || "").trim() !== "";
  button.disabled = !ready;
  button.title = ready ? "" : "先填 API 地址";
}

function extStartNew() {
  EXT_DRAFT = extBlankDraft();
  EXT_MODE = "known";
  renderExternal();
}

function extStartEdit(providerId) {
  const provider = ((EXTERNAL || {}).providers || []).find((p) => p.id === providerId);
  if (!provider) return;
  EXT_DRAFT = extDraftFrom(provider);
  // The panel follows the provider, not whatever mode was last on screen: the
  // known panel has no API-address field, so editing a hand-filled provider
  // there would hide the one thing that has to stay editable.
  EXT_MODE = EXT_KNOWN.some((item) => item.id === providerId) ? "known" : "custom";
  renderExternal();
}

function extCancel() {
  EXT_DRAFT = null;
  renderExternal();
}

// --- one model, edited on its own -----------------------------------------
//
// The provider form replaces the whole route: every model, every capability.
// Editing one model's parameters there means loading and resubmitting the
// others, which is both slow and a chance to resend something stale.  This
// dialog edits exactly one row against ``POST .../models``.

function extModelOpen(providerId, modelId) {
  const provider = ((EXTERNAL || {}).providers || []).find((p) => p.id === providerId);
  if (!provider) return;
  let row;
  if (modelId) {
    const spec = (provider.model_specs || []).find((item) => item.id === modelId);
    row = spec ? extModelFromSpec(spec, modelId) : extBlankModel(modelId);
    row.open = true;
  } else {
    row = extBlankModel("");
    row.open = true;
  }
  EXT_MODEL_EDIT = {
    providerId: providerId,
    //: What the row is called on the server right now.  Empty means "not
    //: saved yet"; a rename sends the old id here so the server can find the
    //: row it is replacing.
    previous: modelId || "",
    row: row,
    saving: false,
    error: "",
    //: 「从端点获取」 lives inside this dialog rather than beside it: adding a
    //: model and declaring its facts is one job, and splitting it across two
    //: dialogs meant the operator fetched a list, picked nothing, and had to
    //: start over in the other one.
    fetching: false,
    fetched: null,
    fetchError: "",
  };
  renderExternalModelEdit();
}

//: Ask the endpoint for its catalogue without leaving the dialog.  Uses the
//: stored key (the page never receives it), so this works for a route that is
//: already saved -- which is the only kind that has a model list to edit.
async function extModelFetch() {
  const state = EXT_MODEL_EDIT;
  if (!state) return;
  const provider = ((EXTERNAL || {}).providers || []).find(
    (item) => item.id === state.providerId
  );
  if (!provider) return;
  state.fetching = true;
  state.fetchError = "";
  renderExternalModelEdit();
  try {
    const response = await fetch("/api/console/ext/providers/discover", {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({
        id: provider.id,
        base_url: provider.base_url,
        protocol: provider.protocol || "openai",
      }),
    });
    const data = await response.json().catch(() => ({}));
    if (!response.ok) {
      state.fetching = false;
      state.fetchError = data.detail || ("HTTP " + response.status);
      renderExternalModelEdit();
      return;
    }
    state.fetching = false;
    state.fetched = data.models || [];
  } catch (error) {
    state.fetching = false;
    state.fetchError = String(error);
  }
  renderExternalModelEdit();
}

//: Picking a fetched model fills the id and the numbers the endpoint declared,
//: and leaves the capability switches alone -- the endpoint does not publish
//: them, so pre-ticking "工具"/"思考" would be a guess presented as a fact.
//: Narrowing the chip list.  Deliberately does **not** call
//: ``renderExternalModelEdit``: that rebuilds the whole dialog body, which
//: throws the scroll position away and (on kilo's 475 models) drops the reader
//: back to the top on every keystroke.  Only the list and the count are touched
//: here, so the input keeps its focus, its caret and the scroll offset.
function extModelFilter(value) {
  const state = EXT_MODEL_EDIT;
  if (!state) return;
  state.pickQuery = value;
  const list = document.getElementById("ext-pick-list");
  const count = document.getElementById("ext-pick-count");
  if (!list) return;
  const query = String(value || "").trim().toLowerCase();
  const fetched = state.fetched || [];
  const shown = query
    ? fetched.filter((item) => String(item.id || "").toLowerCase().includes(query))
    : fetched;
  if (count) count.textContent = `${shown.length} / ${fetched.length}`;
  // A new query means a new list, so starting at the top is correct here.
  list.scrollTop = 0;
  list.innerHTML = shown.length
    ? shown.map((item) => {
        const current = String(state.row.id || "").trim() === item.id;
        return `<button class="ext-pickchip${current ? " on" : ""}"
          onclick="extModelPick('${esc(item.id)}')">${esc(item.id)}</button>`;
      }).join("")
    : `<span class="sub">没有匹配「${esc(value || "")}」的模型</span>`;
}

function extModelPick(modelId) {
  const state = EXT_MODEL_EDIT;
  if (!state) return;
  const model = (state.fetched || []).find((item) => item.id === modelId);
  state.row.id = modelId;
  if (model) {
    if (!String(state.row.name || "").trim()) state.row.name = model.name || "";
    // Picking a model writes numbers the endpoint declared, so the field is
    // clean again: what is shown and what is stored are the same figure, and
    // saving must not fall back to whatever the row held before.
    if (model.context_window) {
      state.row.context_window = extFormatCapacity(model.context_window);
      state.row.context_window_orig = model.context_window;
      state.row.context_window_dirty = false;
    }
    if (model.max_output_tokens) {
      state.row.max_output_tokens = extFormatCapacity(model.max_output_tokens);
      state.row.max_output_tokens_orig = model.max_output_tokens;
      state.row.max_output_tokens_dirty = false;
    }
  }
  state.error = "";
  // Highlight the picked chip in place instead of re-rendering the dialog.
  // ``renderExternalModelEdit`` swaps the whole body, and on a long list that
  // scrolls back to the top the moment you pick -- which is what made choosing
  // a model from kilo's 475 entries a hunt every time.
  const list = document.getElementById("ext-pick-list");
  if (list) {
    const scroll = list.scrollTop;
    list.querySelectorAll(".ext-pickchip").forEach((chip) => {
      chip.classList.toggle("on", chip.textContent.trim() === modelId);
    });
    list.scrollTop = scroll;
  }
  syncExternalModelFields(state.row);
}

//: Push the draft's current values into the form inputs without rebuilding it.
//: Only the fields a pick can change are touched; capability switches stay as
//: the operator set them, which is the whole point of not re-rendering.
//:
//: The inputs carry no ``name`` attribute -- they are wired through inline
//: ``oninput`` handlers -- so they are addressed by their fixed order inside
//: ``.ext-fields``: id, name, context window, max output.
function syncExternalModelFields(row) {
  const inputs = document.querySelectorAll("#ext-model-body .ext-fields .ext-sub input");
  const values = [row.id, row.name, row.context_window, row.max_output_tokens];
  inputs.forEach((input, at) => {
    if (at >= values.length) return;
    const next = String(values[at] ?? "");
    if (input.value !== next) input.value = next;
  });
}

function extModelClose() {
  EXT_MODEL_EDIT = null;
  const mask = document.getElementById("ext-model-mask");
  if (mask) mask.style.display = "none";
  renderExternal();
}

function extModelEditField(field, value, kind) {
  if (!EXT_MODEL_EDIT) return;
  EXT_MODEL_EDIT.row[field] = kind === "number" ? value : value;
  if (field === "context_window" || field === "max_output_tokens") {
    EXT_MODEL_EDIT.row[field + "_dirty"] = true;
  }
  if (field === "id") EXT_MODEL_EDIT.error = "";
}

async function extModelSave() {
  if (!EXT_MODEL_EDIT) return;
  const state = EXT_MODEL_EDIT;
  const row = state.row;
  const modelId = String(row.id || "").trim();
  if (!modelId) {
    state.error = "模型 ID 不能为空";
    renderExternalModelEdit();
    return;
  }
  const capacityProblem = extCapacityProblem(row.context_window)
    || extCapacityProblem(row.max_output_tokens);
  if (capacityProblem) {
    state.error = capacityProblem;
    renderExternalModelEdit();
    return;
  }
  state.saving = true;
  state.error = "";
  renderExternalModelEdit();
  const payload = {
    id: modelId,
    previous: state.previous || "",
    name: String(row.name || "").trim(),
    context_window: extCapacityValue(row, "context_window"),
    max_output_tokens: extCapacityValue(row, "max_output_tokens"),
    input_modalities: (row.input_modalities || ["text"]).slice(),
    supports_tools: row.supports_tools !== false,
    supports_reasoning: !!row.supports_reasoning,
    can_disable_thinking: !!row.can_disable_thinking,
    reasoning_efforts: (row.reasoning_efforts || []).map((entry) => [
      entry.level, entry.wire === "" ? "" : String(entry.wire || "").trim(),
    ]),
    default_reasoning_effort: row.default_reasoning_effort || "",
  };
  try {
    const response = await fetch(
      "/api/console/ext/providers/" + encodeURIComponent(state.providerId) + "/models",
      {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify(payload),
      }
    );
    const data = await response.json().catch(() => ({}));
    if (!response.ok) {
      state.saving = false;
      state.error = data.detail || ("HTTP " + response.status);
      renderExternalModelEdit();
      return;
    }
    EXT_MODEL_EDIT = null;
    const mask = document.getElementById("ext-model-mask");
    if (mask) mask.style.display = "none";
    await loadExternal();
    await load(true, true);
    renderExternal("已保存模型 " + modelId);
  } catch (error) {
    state.saving = false;
    state.error = String(error);
    renderExternalModelEdit();
  }
}



//: The draft's own validation, so the field can say what is wrong before a
//: submit is refused.  Returns the first problem, or "" when it is ready.
function extDraftProblem(draft) {
  if (!draft.id.trim()) return "Provider ID 不能为空";
  if (!/^[a-z][a-z0-9]*(?:-[a-z0-9]+)*$/.test(draft.id.trim())) {
    return "Provider ID 只能用字母开头的小写字母、数字与连字符";
  }
  if (!draft.base_url.trim()) return "API 地址不能为空";
  try {
    const parsed = new URL(draft.base_url.trim());
    if (parsed.protocol !== "http:" && parsed.protocol !== "https:") {
      return "API 地址必须是 http 或 https";
    }
  } catch (error) {
    return "API 地址不是合法的 URL";
  }
  if (!draft.models.some((row) => String(row.id || "").trim())) {
    return "至少填一个模型 ID";
  }
  for (const row of draft.models) {
    const capacityProblem = extCapacityProblem(row.context_window)
      || extCapacityProblem(row.max_output_tokens);
    if (capacityProblem) {
      return String(row.id || "模型").trim() + "：" + capacityProblem;
    }
  }
  return "";
}

async function extSave() {
  if (!EXT_DRAFT) return;
  const problem = extDraftProblem(EXT_DRAFT);
  if (problem) { renderExternal(problem); return; }
  const payload = {
    id: EXT_DRAFT.id.trim(),
    base_url: EXT_DRAFT.base_url.trim(),
    protocol: EXT_DRAFT.protocol,
    models: EXT_DRAFT.models
      .map((row) => String(row.id || "").trim())
      .filter((id) => id.length > 0),
    // Every declared fact travels with the id it describes.  A row left at its
    // defaults still sends them, because "no tools" and "tools" are different
    // answers and the backend must not have to guess which one was meant.
    model_specs: EXT_DRAFT.models
      .filter((row) => String(row.id || "").trim())
      .map((row) => ({
        id: String(row.id).trim(),
        name: String(row.name || "").trim(),
        context_window: extCapacityValue(row, "context_window"),
        max_output_tokens: extCapacityValue(row, "max_output_tokens"),
        input_modalities: (row.input_modalities || ["text"]).slice(),
        supports_tools: row.supports_tools !== false,
        supports_reasoning: !!row.supports_reasoning,
        can_disable_thinking: !!row.can_disable_thinking,
        reasoning_efforts: (row.reasoning_efforts || []).map((entry) => [
          entry.level, entry.level === "off" ? "" : String(entry.wire || "").trim(),
        ]),
        default_reasoning_effort: row.default_reasoning_effort || "",
      })),
    timeout_seconds: Number(EXT_DRAFT.timeout_seconds) || 120,
    max_rpm: Number(EXT_DRAFT.max_rpm) || 30,
  };
  // Only send the key when the operator typed one: an untouched field means
  // "keep the stored key", and the page never received the value to resend.
  if (EXT_DRAFT.key_touched) payload.api_key = EXT_DRAFT.api_key.trim();
  EXT_SAVING = true;
  renderExternal();
  let message = "";
  try {
    const response = await fetch("/api/console/ext/providers", {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify(payload),
    });
    const data = await response.json().catch(() => ({}));
    if (!response.ok) {
      message = data.detail || ("HTTP " + response.status);
    } else {
      EXT_DRAFT = null;
      await loadExternal();
      await load(true, true);
    }
  } catch (error) {
    message = String(error);
  } finally {
    EXT_SAVING = false;
  }
  renderExternal(message);
}

//: A typed capacity -> the token count the backend stores.  Accepts ``256K``
//: and ``1M`` because counting zeroes is how a window gets mistyped.
//:
//: Returns null -- not 0 -- when the text cannot be read.  It used to return 0,
//: and 0 means "not declared", so a typo like ``1,000,000`` was saved as
//: "this model declares no window" with nothing on screen to say so.
//:
//: K is 1000 and M is 1000000, because that is what the endpoints publish:
//: every capacity in providers.json is a round thousand (512000, 128000,
//: 1024000), and the vendors label them 512K / 128K.  Reading K as 1024 would
//: redisplay 512000 as 500K and quietly disagree with the vendor's own sheet.
function extCapacity(text) {
  const trimmed = String(text || "").trim();
  if (!trimmed) return 0;
  const match = /^(\d+(?:\.\d+)?)([km])?$/i.exec(trimmed);
  if (!match) return null;
  const scale = { k: 1000, m: 1000000 }[(match[2] || "").toLowerCase()] || 1;
  return Math.round(Number(match[1]) * scale);
}

//: A stored count -> the shortest text that survives :js:func:`extCapacity`.
//: Spelling 128000 as ``128K`` keeps the field readable and round-trips.
//:
//: The rule is: a round thousand divides by 1000, anything else that is a
//: power of two divides by 1024.  The two branches exist because the two
//: conventions are genuinely different, not because of rounding taste:
//:
//:   512000  -> 512K    domestic: K is a thousand, 512000 is what a sheet
//:                      calls 512K.
//:   1048576 -> 1024K   overseas: K is 1024, 1048576 is what a sheet calls
//:                      1Mi.
//:
//: The decimal branch is tested first and that order is the rule, not an
//: accident.  1024000 is divisible by both and is meant as 1024K, so /1000
//: has to win; reading every K as 1024 would redisplay 512000 as 500K and
//: quietly disagree with every domestic model sheet.
//:
//: Both branches can render ``1024K`` (from 1024000 and from 1048576) and
//: 1024K parses back as 1024000.  That collision is not resolvable in the
//: text, so it is not resolved here: a field the operator never touched is
//: saved from the number it was loaded from (see extCapacityValue), and the
//: text never round-trips.
function extFormatCapacity(value) {
  const number = Number(value);
  if (!Number.isFinite(number) || number <= 0) return "";
  if (number % 1000000 === 0) return number / 1000000 + "M";
  if (number % 1000 === 0) return number / 1000 + "K";
  if (number % 1024 === 0) return number / 1024 + "K";
  return String(number);
}

//: What to store for a capacity field.
//:
//: An untouched field keeps the exact number it was loaded with, so a window
//: of 1048576 survives a save even though the field showed ``1024K``.  A field
//: the operator edited is read back through extCapacity -- and if that fails,
//: the save is refused upstream rather than silently writing 0.
function extCapacityValue(row, field) {
  if (!row || !row[field + "_dirty"]) {
    const original = row ? row[field + "_orig"] : undefined;
    if (typeof original === "number" && original > 0) return original;
  }
  const parsed = extCapacity(row ? row[field] : "");
  return parsed == null ? 0 : parsed;
}

//: Field-level check used by the blur handler and by both save paths.
function extCapacityProblem(text) {
  const trimmed = String(text || "").trim();
  if (!trimmed) return "";
  if (extCapacity(trimmed) == null) return "看不懂这个数，可以填 1M 或 1000000";
  return "";
}

let EXT_SAVING = false;

async function extToggle(providerId, enabled) {
  // No confirm: a switch is reversible with one click, unlike the delete next
  // to it, and asking every time trains the operator to click through dialogs.
  let message = "";
  try {
    const response = await fetch(
      "/api/console/ext/providers/" + encodeURIComponent(providerId) + "/enabled",
      {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify({ enabled: enabled }),
      }
    );
    const data = await response.json().catch(() => ({}));
    if (!response.ok) message = data.detail || ("HTTP " + response.status);
    else {
      message = enabled ? "已开启 " + providerId : "已关闭 " + providerId + "（请求不再路由到它）";
      await loadExternal();
      await load(true, true);
    }
  } catch (error) {
    message = String(error);
  }
  renderExternal(message);
}

async function extConfigureKey(providerId, index, body) {
  let message = "";
  try {
    const response = await fetch(
      "/api/console/ext/providers/" + encodeURIComponent(providerId) + "/keys",
      {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify({ index: index, ...body }),
      }
    );
    const data = await response.json().catch(() => ({}));
    if (!response.ok) message = data.detail || ("HTTP " + response.status);
    else {
      if ("enabled" in body) message = body.enabled ? "密钥已开启" : "密钥已关闭（不会被轮询到）";
      if ("rpm" in body) message = "限速已设为 " + body.rpm + " rpm";
      if ("egress_id" in body) message = body.egress_id
        ? "出口已绑定 " + body.egress_id + "（此密钥所有流量走该槽）"
        : "出口已解绑（改走直连）";
      await loadExternal();
    }
  } catch (error) {
    message = String(error);
  }
  renderExternal(message);
}

async function extTestKey(providerId, index) {
  EXT_KEY_TEST = { index: index, loading: true, result: null };
  renderExternal();
  let result = null;
  try {
    const response = await fetch(
      "/api/console/ext/providers/" + encodeURIComponent(providerId) + "/test",
      {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify({ index: index }),
      }
    );
    const data = await response.json().catch(() => ({}));
    result = response.ok
      ? data
      : { ok: false, detail: data.detail || ("HTTP " + response.status), latency_ms: 0 };
  } catch (error) {
    result = { ok: false, detail: String(error), latency_ms: 0 };
  }
  EXT_KEY_TEST = { index: index, loading: false, result: result };
  renderExternal();
}

//: 「＋ 添加密钥」 -- an inline box, not a dialog.  The pool is visible right
//: under it, so the operator sees the new row appear where it landed (appended,
//: after the ones already there) instead of guessing.
function extKeyAddOpen(providerId) {
  EXT_KEY_ADD = { providerId: providerId, text: "", saving: false, error: "" };
  renderExternal();
}

function extKeyAddCancel() {
  EXT_KEY_ADD = null;
  renderExternal();
}

function extKeyAddEdit(value) {
  if (!EXT_KEY_ADD) return;
  EXT_KEY_ADD.text = value;
}

async function extKeyAddSave() {
  if (!EXT_KEY_ADD) return;
  const text = String(EXT_KEY_ADD.text || "").trim();
  if (!text) { EXT_KEY_ADD.error = "至少填一把密钥"; renderExternal(); return; }
  const providerId = EXT_KEY_ADD.providerId;
  EXT_KEY_ADD.saving = true;
  EXT_KEY_ADD.error = "";
  renderExternal();
  let message = "";
  try {
    const response = await fetch(
      "/api/console/ext/providers/" + encodeURIComponent(providerId) + "/keys/add",
      {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify({ api_key: text }),
      }
    );
    const data = await response.json().catch(() => ({}));
    if (!response.ok) {
      EXT_KEY_ADD.saving = false;
      EXT_KEY_ADD.error = data.detail || ("HTTP " + response.status);
      renderExternal();
      return;
    }
    message = "已追加 " + (data.added || 0) + " 把密钥";
    EXT_KEY_ADD = null;
    await loadExternal();
  } catch (error) {
    if (EXT_KEY_ADD) { EXT_KEY_ADD.saving = false; EXT_KEY_ADD.error = String(error); }
    renderExternal();
    return;
  }
  renderExternal(message);
}

function extKeyAddPanel(provider) {
  const state = EXT_KEY_ADD;
  if (!state) return "";
  return `
    <div class="ext-keyadd">
      <textarea rows="3" placeholder="一行一把，例如 sk-aaa&#10;sk-bbb"
        ${state.saving ? "disabled" : ""}
        oninput="extKeyAddEdit(this.value)">${esc(state.text)}</textarea>
      <div class="ext-keyadd-foot">
        <span class="msg ${state.error ? "bad" : ""}">${esc(state.error || "")}</span>
        <span class="grow"></span>
        <button class="op" onclick="extKeyAddCancel()" ${state.saving ? "disabled" : ""}>取消</button>
        <button class="btn" onclick="extKeyAddSave()" ${state.saving ? "disabled" : ""}>
          ${state.saving ? "追加中…" : "追加"}</button>
      </div>
      <div class="hint">追加在已有密钥后面；原有那把的开关与限速不会被改动。</div>
    </div>`;
}

async function extTestModel(providerId, model) {
  EXT_MODEL_TEST = { model: model, loading: true, result: null };
  renderExternal();
  let result = null;
  try {
    const response = await fetch(
      "/api/console/ext/providers/" + encodeURIComponent(providerId) + "/test",
      {
        method: "POST",
        headers: { "content-type": "application/json" },
        // index 0 is the primary; a model test is about the model, not a key.
        body: JSON.stringify({ index: 0, model: model }),
      }
    );
    const data = await response.json().catch(() => ({}));
    result = response.ok
      ? data
      : { ok: false, detail: data.detail || ("HTTP " + response.status), latency_ms: 0 };
  } catch (error) {
    result = { ok: false, detail: String(error), latency_ms: 0 };
  }
  EXT_MODEL_TEST = { model: model, loading: false, result: result };
  renderExternal();
}

async function extDeleteKey(providerId, index, hint) {
  // Confirm: unlike the switch beside it, this one is not undoable -- the key
  // value is gone from the store, and only a re-paste brings it back.
  if (!confirm("删除密钥 " + hint + " ？\n\n它会被从存储里抹掉，只能重新粘贴恢复。\n只想让它暂时不参与轮询的话，用「关闭」。")) return;
  let message = "";
  try {
    const response = await fetch(
      "/api/console/ext/providers/" + encodeURIComponent(providerId) + "/keys/" + index,
      { method: "DELETE" }
    );
    const data = await response.json().catch(() => ({}));
    if (!response.ok) message = data.detail || ("HTTP " + response.status);
    else { message = "已删除密钥 " + hint; await loadExternal(); }
  } catch (error) {
    message = String(error);
  }
  renderExternal(message);
}

async function extDeleteModel(providerId, model) {
  if (!confirm("从 " + providerId + " 移除模型 " + model + " ？\n\n它不会再出现在 /v1/models，指向它的请求不再被路由。")) return;
  let message = "";
  try {
    const response = await fetch(
      "/api/console/ext/providers/" + encodeURIComponent(providerId) +
      "/models/" + encodeURIComponent(model),
      { method: "DELETE" }
    );
    const data = await response.json().catch(() => ({}));
    if (!response.ok) message = data.detail || ("HTTP " + response.status);
    else { message = "已移除模型 " + model; await loadExternal(); await load(true, true); }
  } catch (error) {
    message = String(error);
  }
  renderExternal(message);
}

async function extDelete(providerId) {
  if (!confirm("删除外接提供商 " + providerId + " ？\n\n它会立即从网关消失，指向它的请求不再被路由。")) return;
  let message = "";
  try {
    const response = await fetch("/api/console/ext/providers/" + encodeURIComponent(providerId), {
      method: "DELETE",
    });
    const data = await response.json().catch(() => ({}));
    if (!response.ok) message = data.detail || ("HTTP " + response.status);
    else { await loadExternal(); await load(true, true); }
  } catch (error) {
    message = String(error);
  }
  renderExternal(message);
}

async function extDiscover() {
  if (!EXT_DRAFT) return;
  const problem = extDraftProblem({ ...EXT_DRAFT, models: [{ id: "x" }] });
  if (problem && !problem.includes("模型")) { renderExternal(problem); return; }
  if (!EXT_DRAFT.base_url.trim()) { renderExternal("API 地址不能为空"); return; }
  EXT_PICK = { loading: true, models: [], checked: new Set(), search: "", message: "" };
  renderExternal();
  const payload = {
    id: EXT_DRAFT.id.trim(),
    base_url: EXT_DRAFT.base_url.trim(),
    protocol: EXT_DRAFT.protocol,
  };
  if (EXT_DRAFT.key_touched) payload.api_key = EXT_DRAFT.api_key.trim();
  if (String(EXT_DRAFT.proxy || "").trim()) payload.proxy = EXT_DRAFT.proxy.trim();
  try {
    const response = await fetch("/api/console/ext/providers/discover", {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify(payload),
    });
    const data = await response.json().catch(() => ({}));
    if (!response.ok) {
      EXT_PICK = { loading: false, models: [], checked: new Set(), search: "",
                   message: data.detail || ("HTTP " + response.status) };
    } else {
      const models = data.models || [];
      // Already-configured ids open ticked, so 「更新列表」 does not remove what
      // the operator set up by hand before asking.
      const configured = new Set(
        (EXT_DRAFT.models || []).map((row) => String(row.id || "").trim()).filter(Boolean)
      );
      const checked = new Set(
        models.length && configured.size
          ? models.filter((m) => configured.has(m.id)).map((m) => m.id)
          : models.map((m) => m.id)
      );
      EXT_PICK = { loading: false, models, checked, search: "", message: "" };
    }
  } catch (error) {
    EXT_PICK = { loading: false, models: [], checked: new Set(), search: "",
                 message: String(error) };
  }
  renderExternal();
}

function extPickToggle(modelId) {
  if (!EXT_PICK) return;
  if (EXT_PICK.checked.has(modelId)) EXT_PICK.checked.delete(modelId);
  else EXT_PICK.checked.add(modelId);
  // Repaint the chrome only.  Redrawing the list itself destroyed and rebuilt
  // the node the browser had scrolled, so ticking a row halfway down a
  // 32-model list jumped back to the top on every click -- the operator lost
  // their place each time.  The checkbox already reflects its own new state;
  // what still needs updating is the count, the 全选 label and whether
  // 更新列表 is allowed.
  extPickRefreshChrome();
}

//: Whether every currently visible row is ticked.  One definition, used by the
//: button's label and by its behaviour, so the two cannot disagree.
function extPickAllOn() {
  const visible = extPickVisible();
  return visible.length > 0 && visible.every((model) => EXT_PICK.checked.has(model.id));
}

function extPickAll() {
  if (!EXT_PICK) return;
  // Acts on the rows currently visible: ticking a hidden row would silently add
  // something the operator could not see when they pressed the button.
  const on = !extPickAllOn();
  for (const model of extPickVisible()) {
    if (on) EXT_PICK.checked.add(model.id);
    else EXT_PICK.checked.delete(model.id);
  }
  // The list does not change shape here, only the ticks, so the boxes are
  // updated in place -- same reason as ``extPickToggle``.
  const list = document.getElementById("ext-pick-list");
  if (list) {
    for (const box of list.querySelectorAll("input[type=checkbox]")) {
      box.checked = on;
    }
  }
  extPickRefreshChrome();
}

//: The parts of the picker that a tick can change, none of which is the list.
function extPickRefreshChrome() {
  if (!EXT_PICK) return;
  const count = document.getElementById("ext-pick-count");
  if (count) count.textContent = extPickCountText();
  const all = document.getElementById("ext-pick-all");
  if (all) all.textContent = extPickAllOn() ? "取消全选" : "全选";
  const apply = document.getElementById("ext-pick-apply");
  if (apply) apply.disabled = extPickWouldEmpty();
}

function extPickVisible() {
  if (!EXT_PICK) return [];
  const keyword = String(EXT_PICK.search || "").trim().toLowerCase();
  if (!keyword) return EXT_PICK.models;
  return EXT_PICK.models.filter((model) =>
    model.id.toLowerCase().includes(keyword) ||
    String(model.name || "").toLowerCase().includes(keyword));
}

function extPickSearch(value) {
  if (!EXT_PICK) return;
  EXT_PICK.search = value;
  // Repaint only the list so the caret stays in the search box.
  const list = document.getElementById("ext-pick-list");
  if (list) list.innerHTML = extPickRows();
  const count = document.getElementById("ext-pick-count");
  if (count) count.textContent = extPickCountText();
}

function extPickCountText() {
  if (!EXT_PICK) return "";
  return "已选 " + EXT_PICK.checked.size + " / 共 " + EXT_PICK.models.length;
}

function extPickRows() {
  const visible = extPickVisible();
  if (!visible.length) {
    return '<div class="empty" style="padding:18px 10px">没有匹配的模型</div>';
  }
  return visible.map((model) => `
    <label class="ext-pick-item">
      <input type="checkbox" ${EXT_PICK.checked.has(model.id) ? "checked" : ""}
        onchange="extPickToggle('${esc(model.id)}')">
      <span class="id">${esc(model.id)}</span>
      ${model.name ? `<span class="nm">${esc(model.name)}</span>` : ""}
    </label>`).join("");
}

function extPickApply() {
  if (!EXT_PICK || !EXT_DRAFT) return;
  if (!EXT_PICK.models.length) return;
  if (extPickWouldEmpty()) return;
  const keep = [];
  const existing = new Map();
  for (const row of EXT_DRAFT.models) {
    const id = String(row.id || "").trim();
    if (!id) continue;
    existing.set(id, row);
  }
  // Configured models the reply did not list are kept: the endpoint may
  // publish only part of its catalogue, and dropping the rest would be a
  // silent removal the operator never asked for.
  const listed = new Set(EXT_PICK.models.map((m) => m.id));
  for (const [id, row] of existing) {
    if (!listed.has(id)) keep.push(row);
  }
  for (const model of EXT_PICK.models) {
    if (!EXT_PICK.checked.has(model.id)) continue;
    const previous = existing.get(model.id);
    if (previous) {
      // An already-configured row wins over the endpoint's numbers: the
      // operator may have tuned its capacities or declared its ladder, and
      // re-fetching the list must not silently reset that.
      keep.push(previous);
      continue;
    }
    const row = extBlankModel(model.id);
    row.name = model.name || "";
    row.context_window = model.context_window ? String(model.context_window) : "";
    row.max_output_tokens = model.max_output_tokens ? String(model.max_output_tokens) : "";
    // The endpoint's own figure, kept so saving does not depend on reading the
    // text back: ``1048576`` would come back as ``1024K`` -> 1024000.
    if (model.context_window) row.context_window_orig = model.context_window;
    if (model.max_output_tokens) row.max_output_tokens_orig = model.max_output_tokens;
    // The picker cannot tell what a model does beyond the inputs the endpoint
    // volunteered, so a newly added row starts at the form's defaults and the
    // operator ticks what applies.  Guessing a ladder here would send a
    // parameter the endpoint may reject.
    if (Array.isArray(model.input_modalities) && model.input_modalities.length) {
      row.input_modalities = model.input_modalities.slice();
    }
    keep.push(row);
  }
  EXT_DRAFT.models = keep.length ? keep : [extBlankModel()];
  EXT_PICK = null;
  renderExternal();
}

function extPickClose() {
  EXT_PICK = null;
  renderExternal();
}

//: Whether applying would leave the draft with no model at all.  That is the
//: only case 「更新列表」 must refuse: an empty list cannot be saved, and
//: silently wiping every row would lose work the operator cannot see.  Ticking
//: nothing is otherwise legitimate -- it keeps the configured models the reply
//: did not mention and drops only the ones it did.
function extPickWouldEmpty() {
  if (!EXT_PICK || !EXT_DRAFT) return true;
  const listed = new Set(EXT_PICK.models.map((m) => m.id));
  const untouched = (EXT_DRAFT.models || []).filter((row) => {
    const id = String(row.id || "").trim();
    return id.length > 0 && !listed.has(id);
  });
  return untouched.length === 0 && EXT_PICK.checked.size === 0;
}



function extKnownPanel() {
  const taken = new Set(((EXTERNAL || {}).providers || []).map((p) => p.id));
  // The picker has to remember what was picked: the panel is rebuilt on every
  // keystroke elsewhere in the form, and a select with no ``selected`` option
  // snaps back to the placeholder while the ID field keeps the old value.
  const current = String(EXT_DRAFT.id || "").trim();
  const options = EXT_KNOWN.map((item) =>
    `<option value="${esc(item.id)}" ${item.id === current ? "selected" : ""}` +
    `${taken.has(item.id) ? " disabled" : ""}>` +
    `${esc(item.label)}${taken.has(item.id) ? "（已接入）" : ""}</option>`).join("");
  return `
    <div class="ext-pair">
      <div class="ext-field">
        <label>提供商</label>
        <select onchange="extKnownPick(this.value)">
          <option value="">选择一个提供商…</option>
          ${options}
        </select>
        <span class="msg">选中后自动填好 API 地址，只需要再填密钥。</span>
      </div>
      <div class="ext-field">
        <label>Provider ID</label>
        <input type="text" value="${esc(EXT_DRAFT.id)}" placeholder="openai"
          oninput="extFieldEdit('id',this.value)">
        <span class="msg">它在网关里就是模型前缀：<code>${esc(EXT_DRAFT.id || "openai")}/模型名</code></span>
      </div>
    </div>`;
}

function extCustomPanel() {
  const protocolOptions = EXT_PROTOCOLS.map((item) =>
    `<option value="${esc(item.value)}" ${EXT_DRAFT.protocol === item.value ? "selected" : ""}>` +
    `${esc(item.label)}</option>`).join("");
  return `
    <div class="ext-pair">
      <div class="ext-field">
        <label>Provider ID</label>
        <input type="text" value="${esc(EXT_DRAFT.id)}" placeholder="acme-gateway"
          oninput="extFieldEdit('id',this.value)">
        <span class="msg">字母开头的小写字母、数字与连字符；保存后不能改。</span>
      </div>
      <div class="ext-field">
        <label>API 协议</label>
        <select onchange="extFieldEdit('protocol',this.value)" disabled>
          ${protocolOptions}
        </select>
        <span class="msg">目前只支持 OpenAI Chat Completions（出站编码器只有这一种）。</span>
      </div>
    </div>
    <div class="ext-field" style="margin-bottom:14px">
      <label>API 地址</label>
      <input type="text" value="${esc(EXT_DRAFT.base_url)}"
        placeholder="${esc(extProtocolPlaceholder(EXT_DRAFT.protocol))}"
        oninput="extFieldEdit('base_url',this.value)">
      <span class="msg">填到 API 前缀为止，网关只在后面追加 <code>/chat/completions</code>。
        有的端点以 <code>/v1</code> 结尾，有的不是（如
        <code>https://api.kilo.ai/api/gateway</code>）—— 按端点文档给的原样填。</span>
    </div>`;
}

//: The key field, shared by both modes.  It used to live only in the custom
//: panel, so choosing a known provider sent no Authorization header at all and
//: 「获取可用模型」 answered 401 from every endpoint that requires a key --
//: which is all of them.
//:
//: A textarea rather than an input because an endpoint that rate-limits per
//: credential is only as fast as its key count, and pasting a dozen keys one
//: dialog at a time is the sort of friction that ends with one key installed.
//: One per line; the first is the primary and the rest are rotated through.
function extKeyPanel() {
  const keyState = EXT_DRAFT.has_key
    ? '<span class="msg ext-key-state set">已保存密钥；留空 = 保持不变</span>'
    : '<span class="msg">没有密钥的端点大多会拒绝请求，也拉不到模型列表</span>';
  return `
    <div class="ext-field" style="margin-bottom:14px">
      <label>API 密钥</label>
      <textarea rows="3" placeholder="sk-…&#10;一行一个；多把会自动轮换"
        oninput="extFieldEdit('api_key',this.value)"
        autocomplete="off" spellcheck="false">${esc(EXT_DRAFT.api_key)}</textarea>
      ${keyState}
      <span class="msg">一行一把。多把时按当前 60 秒窗口内的负载挑最空的一把，
        遇到 429 只冷却那一把，其余的继续服务。</span>
    </div>`;
}

//: One row per key: switch, live rate, budget left, its own rpm, and a test
//: button.
//:
//: Keys are addressed by position, never by value -- the page never receives
//: the credential, so index is the only handle it has, and it is also what the
//: backend endpoints take.
//:
//: 「当前速率」 and 「剩余额度」 are what the key is doing *now*; 「限速」 is the
//: ceiling it was configured with.  Showing only the ceiling made a key that
//: was cooling down look the same as an idle one, which is the single most
//: confusing thing this table can do.
function fmtCooling(seconds) {
  // Two causes, six orders of magnitude apart: a saturated model clears in
  // seconds, a spent billing period clears in weeks.  Seconds are kept for the
  // short case because "7s" is more precise than "0 分钟".
  const total = Math.max(0, Math.ceil(Number(seconds) || 0));
  if (total < 60) return total + "s";
  if (total < 3600) return Math.ceil(total / 60) + " 分钟";
  if (total < 86400) return (total / 3600).toFixed(1) + " 小时";
  return Math.ceil(total / 86400) + " 天";
}

function extKeyRateCell(key) {
  if (key.used === null || key.used === undefined) {
    return '<span class="sub" title="没有读到实时密钥池">—</span>';
  }
  const used = Number(key.used) || 0;
  const rpm = Number(key.rpm) || 0;
  // The window is 61 s wide, so "used / rpm in this window" is already a rate
  // the operator can reason about; converting to per-minute would invent
  // precision the measurement does not have.
  const tone = rpm > 0 && used >= rpm ? "bad" : (used > 0 ? "ok" : "");
  const tag = tone ? `<span class="tag ${tone}">${used}</span>` : `<span>${used}</span>`;
  return `${tag}<span class="sub"> / ${rpm} 次·分</span>`;
}

//: The upstream's own balance for this credential.
//:
//: This is *not* the rpm window -- that is the 当前速率 column.  An endpoint
//: that publishes ``x-ratelimit-remaining-user-daily-usd`` is telling us how
//: much money is left today, which is the number that actually stops the key
//: from working.  Measured: AMD charges that budget per key, so two keys on one
//: route report different numbers and each has its own cell.
//: A balance that is legitimately fractional.
//:
//: ``fmtQuotaValue`` rounds, which is right for a token count and wrong for a
//: grant balance: SenseNova's activity grants are ``0.538`` and its nearest
//: expiring lot is ``0.272``, and rounding turned those into "1" and "0" on
//: screen.  "0 left" is the most alarming number a quota cell can show, so a
//: rounding rule must never be allowed to invent it.
function fmtQuotaDecimal(value, unit) {
  const number = Number(value);
  if (!isFinite(number)) return esc(String(value));
  if (unit === "usd") return "$" + number.toFixed(3);
  if (number === 0) return "0";
  // Points and grants: three decimals covers "0.538" exactly, and trailing
  // zeros are dropped so a whole number does not read as suspiciously precise.
  const fixed = number.toFixed(3).replace(/\.?0+$/, "");
  return Number(fixed) >= 1000
    ? Number(fixed).toLocaleString("en-US")
    : fixed;
}

function fmtQuotaValue(value, unit) {
  const number = Number(value);
  if (!isFinite(number)) return esc(String(value));
  if (unit === "usd") return "$" + number.toFixed(3);
  if (unit === "tokens") {
    if (number >= 1e6) return (number / 1e6).toFixed(2) + "M";
    if (number >= 1e3) return (number / 1e3).toFixed(1) + "K";
    return String(Math.round(number));
  }
  // Points (SenseNova) are not tokens: they are a unit the platform defines and
  // charges by model tier, so abbreviating them to "600K" claims a precision the
  // number does not have.  Thousands separators keep it exact and readable.
  if (unit === "points") {
    return number >= 1000
      ? number.toLocaleString("en-US", { maximumFractionDigits: 3 })
      : String(Math.round(number * 1000) / 1000);
  }
  return number >= 1000 ? Math.round(number).toLocaleString("en-US") : String(Math.round(number));
}

function extKeyQuotaCell(key) {
  // Five distinct answers, never collapsed into one:
  //
  //   unlimited   — the endpoint neither publishes a budget nor stops at one
  //                 (NVIDIA / Agnes / Zhipu / Kilo).  Printing 「上游未提供」
  //                 here would read as a problem to fix.
  //   unknown     — this endpoint *does* publish a budget, but this key has not
  //                 served a request yet, so nothing has been observed.  Saying
  //                 「无限」 here was the bug: "not measured" is not "no limit".
  //   unreadable  — the platform meters a balance and does publish it, but only
  //                 to a platform session, so this gateway cannot read it
  //                 (SenseNova).  Not 「无限」: the quota exists and will 429
  //                 when spent.  Not 「上游未提供」 either: the endpoint is real
  //                 and returns real numbers -- we simply hold the wrong kind of
  //                 credential (an inference key, not an IAM access token).
  //   upstream    — a real number from the endpoint's own headers or balance API.
  //   (local was removed: counting requests was wrong for ModelScope.)
  if (key.quota_source === "unlimited") {
    return '<span class="sub" title="该端点不公布额度，也不会因额度停止服务">无限</span>';
  }
  if (key.quota_source === "unknown") {
    return '<span class="sub" title="该端点会随响应返回额度，但这把密钥还没发过请求，尚未读到">待首次请求</span>';
  }
  if (key.quota_source === "unreadable") {
    // 平台确实按额度计费，也确实公布了余额，但只给平台登录态看（要 IAM
    // access_token，不是推理用的 sk- key）。这里必须与「无限」和「上游未提供」
    // 都区分开：一个是"没有上限"，一个是"有上限但看不见"，一个是"上游根本没说"。
    // 说成前两者都会误导——余额真实存在，用完直接 429。
    return '<span class="sub" title="该平台按额度计费，余额在 platform.sensenova.ai 控制台（双池：通用池 + Flash-Lite 专用池，各 60 万/周，5 小时滚动窗口）。接口只认平台登录的 IAM token，推理用的 sk- 密钥被拒（API Key authentication not configured），所以本网关读不到；用完会直接 429">需登录平台查看</span>';
  }
  const quota = key.quota || {};
  if (quota.remaining === undefined || quota.remaining === null) {
    return '<span class="sub" title="该端点没有返回额度响应头">上游未提供</span>';
  }
  const unit = String(quota.unit || "");
  const left = Number(quota.remaining);
  const limit = quota.limit === undefined || quota.limit === null
    ? null : Number(quota.limit);
  const ratio = limit && limit > 0 ? left / limit : null;
  const tone = left <= 0 ? "bad" : (ratio !== null && ratio <= 0.2 ? "warn" : "ok");
  // A locally counted allowance speaks in the platform's own noun (魔粒), not
  // in a unit code; an upstream header speaks in usd/tokens/requests.
  //
  // The label branch must not round: SenseNova's pools report
  // ``597559.951168`` points and the whole point of the cell is the exact
  // remainder.  ``Math.round`` turned a spent pool's ``0.4`` into ``0`` --
  // "0 left" is the most alarming number a quota cell can show, so a display
  // rule must never invent it.
  const shown = quota.label
    ? `${fmtQuotaDecimal(left, unit)}${quota.label}`
    : fmtQuotaValue(left, unit);
  const shownLimit = quota.label
    ? `${fmtQuotaDecimal(limit, unit)}${quota.label}`
    : (limit === null ? "" : fmtQuotaValue(limit, unit));
  let out = `<span class="tag ${tone}">${shown}</span>`;
  if (limit !== null) out += `<span class="sub"> / ${shownLimit}</span>`;
  // 周期的名字要跟着数字走：AMD 国内站是日额度（次日 00:00 回来），国际站是
  // 周期额度（01-02 才回来）。两个都是美元，但"什么时候能再用"完全不同，
  // 只显示一个日期会让操作者以为是同一种限额。
  const PERIOD_LABEL = { daily: "日额度", period: "周期额度", window: "窗口额度" };
  if (quota.period && PERIOD_LABEL[quota.period]) {
    out += `<span class="sub" title="这个额度的重置周期">${PERIOD_LABEL[quota.period]}</span>`;
  }
  if (quota.reset_at || quota.resets_at) {
    // The reset stamp is absolute seconds; show it as a local time because
    // "什么时候回来" is the question the operator actually has.
    const when = new Date(Number(quota.reset_at || quota.resets_at) * 1000);
    if (!isNaN(when.getTime())) {
      out += `<div class="sub" title="额度重置时刻">${when.toLocaleString("zh-CN", {
        month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", hour12: false,
      })} 重置</div>`;
    }
  }
  if (quota.source === "local") {
    out += '<div class="sub" title="上游不公布余额，这里按本网关自己的请求数计">本地计数</div>';
  } else if (key.quota_age_seconds !== null && key.quota_age_seconds !== undefined) {
    const age = Math.round(Number(key.quota_age_seconds));
    out += `<div class="sub" title="这个数字是多久以前读到的">${age < 60
      ? age + " 秒前" : Math.round(age / 60) + " 分钟前"}</div>`;
  }
  // Secondary pools and secondary windows.  A platform can meter more than one
  // pool (SenseNova: a general pool plus a Flash-Lite dedicated pool) and more
  // than one window per pool (a 5-hour rolling one and a 7-day cycle).  Those
  // numbers existed in the API response for a while before this block was
  // written, and the page showed only the headline -- so a pool that was
  // exhausted for the day looked wide open for the week, and the Flash-Lite
  // pool was invisible entirely.
  //
  // They are listed, never summed: a dedicated pool serves only the models it
  // names, so adding it to the general pool would promise capacity the called
  // model cannot spend.
  out += extQuotaPoolRows(quota, key);
  return out;
}

function extQuotaPoolRows(quota, key) {
  const pools = Array.isArray(quota.pools) ? quota.pools : [];
  if (!pools.length) return "";
  const rows = [];
  for (const pool of pools) {
    const windows = Array.isArray(pool.windows) ? pool.windows : [];
    if (!windows.length) continue;
    const cells = windows.map((w) => {
      const left = Number(w.remaining);
      const limit = w.limit === undefined || w.limit === null
        ? null : Number(w.limit);
      const ratio = limit && limit > 0 ? left / limit : null;
      const tone = left <= 0 ? "bad" : (ratio !== null && ratio <= 0.2 ? "warn" : "ok");
      const shown = w.label
        ? `<span class="sub">${esc(String(w.label))}</span> <span class="tag ${tone}">${fmtQuotaDecimal(left, String(quota.unit || ""))}</span>`
        : `<span class="tag ${tone}">${fmtQuotaDecimal(left, String(quota.unit || ""))}</span>`;
      const of = limit === null ? "" : `<span class="sub"> / ${fmtQuotaDecimal(limit, String(quota.unit || ""))}</span>`;
      // The reset stamp answers "when does this come back", which differs per
      // window: hours for the 5-hour one, days for the weekly one.  A zero
      // stamp means "no expiry" upstream, so it is omitted rather than
      // rendered as 1970.
      let reset = "";
      if (w.reset_at) {
        const when = new Date(Number(w.reset_at) * 1000);
        if (!isNaN(when.getTime())) {
          reset = `<span class="sub" title="这个窗口的重置时刻">${when.toLocaleString("zh-CN", {
            month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", hour12: false,
          })} 重置</span>`;
        }
      }
      return `<div style="margin-top:4px">${shown}${of}${reset ? " " + reset : ""}</div>`;
    });
    if (!cells.length) continue;
    // The pool's own name matters: "通用积分池" and "Flash-Lite积分池" are
    // separate budgets, and a bare pair of numbers with no name reads as a
    // duplicate of the headline.
    const label = pool.name ? esc(String(pool.name)) : "";
    const kind = pool.type === "dedicated"
      ? '<span class="sub" title="专用池，只服务它列出的模型">专用</span>' : "";
    // Activity grants are a third budget with its own expiry, and they are
    // spent *last* -- after both rolling windows.  A pool showing 0 this week
    // can still serve requests out of grants, so hiding them would make a
    // working pool look dead.
    const grants = pool.grants && Number(pool.grants.balance) > 0
      ? (() => {
          const bal = Number(pool.grants.balance);
          let when = "";
          if (pool.grants.nearest_expiry) {
            const d = new Date(Number(pool.grants.nearest_expiry) * 1000);
            if (!isNaN(d.getTime())) {
              when = `<span class="sub" title="最早到期的一笔赠金">最近到期 ${d.toLocaleDateString("zh-CN", {
                year: "numeric", month: "2-digit", day: "2-digit",
              })}${pool.grants.nearest_expiring !== undefined
                ? " · " + fmtQuotaDecimal(Number(pool.grants.nearest_expiring), String(quota.unit || "")) : ""}</span>`;
            }
          }
          return `<div style="margin-top:4px"><span class="sub" title="活动赠金：滚动窗口用尽后才扣，各自有到期日">赠金</span> ` +
            `<span class="tag ${bal <= 0 ? "bad" : "ok"}">${fmtQuotaDecimal(bal, String(quota.unit || ""))}</span>${when ? " " + when : ""}</div>`;
        })()
      : "";
    rows.push(`<div style="margin-top:6px">${label} ${kind}</div>${cells.join("")}${grants}`);
  }
  if (!rows.length) return "";
  return `<div style="margin-top:8px;padding-top:6px;border-top:1px solid var(--line)">${rows.join("")}</div>`;
}

//: One key's credential lifetime and its renew button.
//:
//: This lives on the row, not on the provider card, because one provider can
//: hold keys from several accounts -- measured 2026-12-08: the two kilo keys
//: carry different kiloUserId and different 30-day expiries.  A single renew
//: button on the card could only ever refresh one of them, and the operator had
//: no way to tell which.
function extKeyCredentialCell(provider, key) {
  const info = key.credential || {};
  if (!info.supported) return "";
  const left = info.days_left;
  const tone = info.needs_renewal ? "bad" : (info.valid === false ? "bad" : "ok");
  const label = left === null || left === undefined
    ? "有效期未知"
    : (left < 0 ? "已过期" : `剩 ${left} 天`);
  return `<div>
      <span class="tag ${tone}">凭据 ${esc(label)}</span>
      <div class="hint" style="margin:2px 0 0">${esc(info.note || "")}</div>
      <button class="op" onclick="extRenewOpen('${esc(provider.id)}',${key.index})">续期这把</button>
    </div>`;
}

//: One key's console session, and the paste box for it.
//:
//: Same reason as the credential cell: each key can be a different account with
//: its own three-hour IAM token, so one session per provider would be read
//: against every key and the same quota would appear on all rows.
function extKeySessionCell(provider, key) {
  if (!key.needs_session) return "";
  const info = key.session || {};
  const has = info.has_token;
  let life = "";
  if (has && info.seconds_left !== undefined && info.seconds_left !== null) {
    const left = Number(info.seconds_left);
    if (info.expired || left <= 0) {
      life = `<span class="tag bad" title="平台会话已过期，重新粘贴一次即可">已过期</span>`;
    } else {
      const mins = Math.round(left / 60);
      const shown = mins >= 60
        ? Math.floor(mins / 60) + " 小时 " + (mins % 60) + " 分"
        : mins + " 分钟";
      const tone = left <= 600 ? "bad" : (left <= 1800 ? "warn" : "ok");
      life = `<span class="tag ${tone}" title="IAM token 只有 3 小时有效期">会话剩 ${shown}</span>`;
    }
  }
  const renew = !has ? ""
    : (info.renewable
        ? `<span class="tag ok" title="已存刷新令牌，过期前自动换新">自动续期</span>`
        : `<span class="tag warn" title="只存了 access_token，3 小时后要重粘">不会自动续期</span>`);
  const errors = ["renewal_error", "read_error"]
    .filter((name) => info[name])
    .map((name) => `<div><span class="tag bad" title="${esc(info[name])}">${esc(info[name])}</span></div>`)
    .join("");
  return `<div>
      <span class="tag ${has ? "ok" : "warn"}">会话 ${has ? "已存 " + esc(info.hint || "") : "未设置"}</span>
      ${life}${renew}
      ${errors}
      <div><button class="op" onclick="extSessionOpen('${esc(provider.id)}',${key.index})">${has ? "更换会话" : "粘贴会话"}</button></div>
    </div>`;
}

function extKeyRows(provider) {
  const keys = provider.keys || [];
  if (!keys.length) return "";
  const rows = keys.map((key) => {
    const on = key.enabled !== false;
    const testing = EXT_KEY_TEST && EXT_KEY_TEST.index === key.index;
    const result = testing && EXT_KEY_TEST.result;
    const verdict = result
      ? (result.ok
          ? `<span class="tag ok">通 · ${result.latency_ms} ms</span>`
          : `<span class="tag bad">失败 ${result.status_code || ""}</span>`)
      : "";
    const detail = result && !result.ok && result.detail
      ? `<div class="msg" style="margin-top:6px">${esc(String(result.detail).slice(0, 200))}</div>` +
        (result.hint ? `<div class="msg">${esc(result.hint)}</div>` : "")
      : "";
    // Cooling belongs beside the rpm that caused it: the operator's question is
    // "why is this key not being used", and the answer is a duration, not a
    // separate column of its own.
    //
    // The duration is formatted rather than printed in seconds because the two
    // causes differ by orders of magnitude: a saturated model clears in 7 s, a
    // spent period budget clears in 25 days.  "冷却 2193555s" is technically
    // correct and useless -- nobody converts that in their head.
    const cooling = (key.cooling_seconds !== null && key.cooling_seconds !== undefined
        && Number(key.cooling_seconds) > 0)
      ? `<div><span class="tag bad" title="${esc(String(key.cooling_reason === "quota"
          ? "额度用尽，等重置时刻；期间这把密钥不参与轮询"
          : (key.cooling_reason || "限速")))}">冷却 ${fmtCooling(key.cooling_seconds)}</span></div>`
      : "";
    return `
      <tr>
        <td class="mono">${esc(key.hint)}</td>
        <td>
          <button class="op" onclick="extConfigureKey('${esc(provider.id)}',${key.index},{enabled:${on ? "false" : "true"}})">${on ? "关闭" : "开启"}</button>
          ${on ? '<span class="tag ok">参与轮询</span>' : '<span class="tag bad">已停用</span>'}
        </td>
        <td>
          <select class="egress-select" style="max-width:150px"
            onchange="extConfigureKey('${esc(provider.id)}',${key.index},{egress_id:this.value})">
            ${egressSlotOptions(key.egress_id || "")}
          </select>
        </td>
        <td>${extKeyRateCell(key)}</td>
        <td>
          <input type="number" min="0" step="1" value="${key.rpm}"
            style="width:78px" onchange="extConfigureKey('${esc(provider.id)}',${key.index},{rpm:this.value})">
          <span class="sub">rpm</span>
          ${cooling}
        </td>
        <td>${extKeyQuotaCell(key)}</td>
        <td>${extKeyCredentialCell(provider, key)}${extKeySessionCell(provider, key)}</td>
        <td>
          <button class="op" onclick="extTestKey('${esc(provider.id)}',${key.index})"
            ${testing && EXT_KEY_TEST.loading ? "disabled" : ""}>
            ${testing && EXT_KEY_TEST.loading ? "测试中…" : "测试"}</button>
          ${provider.platform === "modelscope" || provider.platform === "modelscope-intl"
            ? `<button class="op" onclick="checkinHttp('${esc(provider.id)}',${key.index})"
            title="签到领魔粒（主路径，不开浏览器）：用 ms- 密钥当 m_session_id cookie 打 users/login/info，再读 magicubes/transactions 核对今天有没有 EARN。已跨天证实有效（2026-12-15 两站当日 250 已到账）。">签到</button>
            <button class="op" onclick="claimAllowance('${esc(provider.id)}',${key.index})"
            title="兜底：用你电脑上的 Chrome 为这把密钥开一个独立窗口登录一次（cookie 由 Chrome 自己加密保存）。日常签到用「签到」即可，只有首次登录拿 cookie 时才需要这个。">浏览器登录</button>`
            : ""}
          <button class="op danger" onclick="extDeleteKey('${esc(provider.id)}',${key.index},'${esc(key.hint)}')">删除</button>
          ${verdict}
        </td>
      </tr>
      <tr><td colspan="8" style="border-top:none;padding-top:0">${detail}</td></tr>`;
  }).join("");
  return `
    <div class="table-wrap" style="margin-top:12px">
      <table>
        <thead><tr><th>密钥</th><th>开关</th><th>出口</th><th>当前速率</th><th>限速</th><th>剩余额度</th><th>凭据 / 会话</th><th>测试</th></tr></thead>        <tbody>${rows}</tbody>
      </table>
    </div>`;
}

//: 「获取可用模型」的一条单独通道。  Some endpoints are only reachable through
//: a proxy (openai.com from mainland China), and the proxy is a property of
//: this machine's network, not of the provider being declared -- so it is a
//: per-probe field rather than something saved onto the provider.
function extProxyPanel() {
  const value = String(EXT_DRAFT.proxy || "");
  return `
    <div class="ext-field" style="margin-bottom:14px">
      <label>探测代理（可选）</label>
      <input type="text" value="${esc(value)}"
        placeholder="socks5://127.0.0.1:10808 或 http://127.0.0.1:7890"
        oninput="extFieldEdit('proxy',this.value)">
      <span class="msg">只影响「获取可用模型」这一次探测，不写进提供商，
        也不影响网关其他流量。留空 = 直连（不读 HTTP_PROXY 环境变量）。</span>
    </div>`;
}

//: Which provider the tab strip is showing.  Empty means "not chosen yet",
//: and every render normalises it against the live list -- a provider can be
//: deleted between two renders, and a stale id would leave the panel blank
//: with the operator unable to tell whether it broke.
let EXT_TAB = "";

function extActiveTab(providers) {
  if (!providers.length) return "";
  if (providers.some((p) => p.id === EXT_TAB)) return EXT_TAB;
  EXT_TAB = providers[0].id;
  return EXT_TAB;
}

function extSelectTab(providerId) {
  EXT_TAB = providerId;
  renderExternal();
}

//: One tab per external route.  The caller has already dropped the config.toml
//: platforms: they have their own sidebar views, and this page is only about
//: the routes the console owns.
function extTabBar(providers) {
  if (!providers.length) return "";
  const active = extActiveTab(providers);
  const buttons = providers.map((provider) => {
    const count = (provider.models || []).length;
    const off = provider.enabled ? "" : '<span class="n">已关闭</span>';
    return `<button class="ext-tab${provider.id === active ? " on" : ""}"
      onclick="extSelectTab('${esc(provider.id)}')">
      ${esc(provider.id)}${off}<span class="n">${count}</span></button>`;
  }).join("");
  return `<div class="ext-tabs">${buttons}</div>`;
}

function extModelTable(provider) {
  const models = provider.models || [];
  const rows = models.map((model) => {
    const spec = (provider.model_specs || []).find((item) => item.id === model) || {};
    const caps = [
      spec.supports_reasoning ? "推理" : "",
      spec.supports_tools ? "工具" : "",
      (spec.input_modalities || []).filter((m) => m !== "text").join("/"),
    ].filter(Boolean).join(" · ") || "未声明";
    const testing = EXT_MODEL_TEST && EXT_MODEL_TEST.model === model;
    const result = testing && EXT_MODEL_TEST.result;
    const verdict = result
      ? (result.ok
          ? `<span class="tag ok">通 · ${result.latency_ms} ms</span>`
          : `<span class="tag bad">失败 ${result.status_code || ""}</span>`)
      : "";
    const detail = result && !result.ok && (result.detail || result.hint)
      ? `<div class="msg" style="margin-top:6px">${esc(String(result.detail || "").slice(0, 200))}</div>` +
        (result.hint ? `<div class="msg">${esc(result.hint)}</div>` : "")
      : "";
    return `<tr>
      <td class="mono">${esc(model)}</td>
      <td class="mono">${spec.context_window ? spec.context_window.toLocaleString() : "—"}</td>
      <td class="sub">${esc(caps)}</td>
      <td class="ops">
        <button class="op" onclick="extModelOpen('${esc(provider.id)}','${esc(model)}')">编辑</button>
        <button class="op" onclick="extTestModel('${esc(provider.id)}','${esc(model)}')"
          ${testing && EXT_MODEL_TEST.loading ? "disabled" : ""}>
          ${testing && EXT_MODEL_TEST.loading ? "测试中…" : "测试"}</button>
        <button class="op danger"
          onclick="extDeleteModel('${esc(provider.id)}','${esc(model)}')">移除</button>
        ${verdict}
      </td>
    </tr>
    ${detail ? `<tr><td colspan="4" style="border-top:none;padding-top:0">${detail}</td></tr>` : ""}`;
  }).join("");
  return `<div class="table-wrap" style="margin-top:10px"><table>
    <thead><tr><th>模型 ID</th><th>上下文</th><th>能力</th><th></th></tr></thead>
    <tbody>${rows || '<tr><td colspan="4" class="sub">没有模型</td></tr>'}</tbody>
  </table></div>`;
}

//: The panel under the strip: this one provider's keys and models.
//: Kilo's credential is a 30-day JWT, so it dies on its own whether or not the
//: route is busy.  Showing the remaining life here is the difference between
//: 「到期前一周收到提醒」 and 「某天请求突然 401」.  Only platforms whose key
//: carries an expiry answer ``supported``; every other route renders nothing
//: rather than a reassuring "永久有效" that nobody measured.
function extCredentialPanel(provider) {
  const info = provider.credential || {};
  if (!info.supported) return "";
  // With more than one key the renewal button belongs on each row: the keys can
  // be different accounts with different expiries, and a card-level button
  // could only ever refresh whichever one it happened to read.
  const count = (provider.keys || []).length;
  if (count > 1) {
    return `<div class="ext-cred">
      <span class="hint" style="margin:0">这条线路有 ${count} 把密钥，
        续期与额度按<b>每把密钥</b>分别显示在下表「凭据 / 会话」列 ——
        它们可能是不同账号，到期时间也不同。</span>
    </div>`;
  }
  const left = info.days_left;
  const tone = info.needs_renewal ? "bad" : "ok";
  const label = left === null || left === undefined
    ? "有效期未知"
    : (left < 0 ? "已过期" : `剩 ${left} 天`);
  return `<div class="ext-cred">
      <span class="tag ${tone}">凭据 ${esc(label)}</span>
      <span class="hint" style="margin:0">${esc(info.note || "")}</span>
      <button class="op" onclick="extRenewOpen('${esc(provider.id)}',0)">续期</button>
    </div>`;
}

//: The device-authorisation dialog.  Kilo's renewal is one browser click plus
//: a poll -- no password, no scope, no client secret -- so the dialog only has
//: to show the link, show the code, and say what happened.
function extRenewOpen(providerId, keyIndex) {
  const index = Number(keyIndex) || 0;
  EXT_RENEW = {
    providerId: providerId,
    keyIndex: index,
    sessionId: "",
    url: "",
    timer: null,
  };
  document.getElementById("login-mask").style.display = "flex";
  document.getElementById("login-title").textContent =
    "续期 " + providerId + " 第 " + (index + 1) + " 把凭据";
  document.getElementById("login-body").innerHTML =
    '<div class="hint">正在向 kilo 申请设备授权码…</div>';
  extRenewStart(providerId, index);
}

async function extRenewStart(providerId, keyIndex) {
  const body = document.getElementById("login-body");
  try {
    const response = await fetch(
      "/api/console/ext/providers/" + encodeURIComponent(providerId) +
      "/credential/renew",
      { method: "POST", headers: { "content-type": "application/json" },
        body: JSON.stringify({ key_index: Number(keyIndex) || 0 }) }
    );
    const data = await response.json().catch(() => ({}));
    if (!response.ok) {
      body.innerHTML = '<div class="err">' + esc(data.detail || ("HTTP " + response.status)) + "</div>";
      return;
    }
    EXT_RENEW.sessionId = data.session_id;
    EXT_RENEW.url = data.url || "";
    body.innerHTML =
      '<div class="hint">' + esc(data.message || "在浏览器完成授权") + "</div>" +
      (data.user_code
        ? '<p class="hint">验证码：<strong style="font-size:16px;letter-spacing:2px">' +
          esc(data.user_code) + "</strong></p>"
        : "") +
      '<p><a class="btn" href="' + esc(data.url) + '" target="_blank" rel="noreferrer">打开授权页</a>' +
      ' <button class="op" onclick="extRenewCopy()">复制链接</button></p>' +
      '<div class="hint" id="renew-state">等待在浏览器里确认…</div>';
    if (EXT_RENEW.timer) clearInterval(EXT_RENEW.timer);
    const every = Math.max(2, Number(data.interval) || 3);
    EXT_RENEW.timer = setInterval(extRenewPoll, every * 1000);
  } catch (error) {
    body.innerHTML = '<div class="err">' + esc(String(error)) + "</div>";
  }
}

async function extRenewPoll() {
  if (!EXT_RENEW || !EXT_RENEW.sessionId) return;
  const state = document.getElementById("renew-state");
  try {
    const response = await fetch(
      "/api/console/ext/providers/" + encodeURIComponent(EXT_RENEW.providerId) +
      "/credential/renew/" + encodeURIComponent(EXT_RENEW.sessionId)
    );
    const data = await response.json().catch(() => ({}));
    if (!response.ok) {
      if (state) state.textContent = "轮询失败：" + (data.detail || response.status);
      return;
    }
    if (data.state === "done") {
      if (EXT_RENEW.timer) clearInterval(EXT_RENEW.timer);
      if (state) state.innerHTML = '<span class="ok">' + esc(data.message || "已换上新凭据") + "</span>";
      await loadExternal();
      renderExternal();
      setTimeout(closeLogin, 1600);
      return;
    }
    if (data.state === "failed" || data.state === "expired") {
      if (EXT_RENEW.timer) clearInterval(EXT_RENEW.timer);
      if (state) state.innerHTML = '<span class="err">' + esc(data.message || "授权失败") + "</span>";
      return;
    }
    if (state) state.textContent = data.message || "等待在浏览器里确认…";
  } catch (error) {
    if (state) state.textContent = "轮询失败：" + error;
  }
}

function extRenewCopy() {
  if (!EXT_RENEW || !EXT_RENEW.url) {
    alert("授权地址还没拿到，请稍等");
    return;
  }
  navigator.clipboard.writeText(EXT_RENEW.url).then(
    () => alert("链接已复制"),
    () => alert(EXT_RENEW.url)
  );
}

//: A platform whose quota is published only to its own console session
//: (SenseNova).  The inference key is refused there outright, so the balance is
//: unreadable until a session token is pasted -- and the session is a different
//: credential from the key, which is why it gets its own box instead of another
//: line in the key list.
function extSessionPanel(provider) {
  const info = provider.session || {};
  if (!info.supported) return "";
  // Same rule as the credential card: one console session per provider would be
  // read against every key, so with several keys the paste box belongs on each
  // row.  Only a single-key route still gets the card-level panel.
  const count = (provider.keys || []).length;
  if (count > 1) {
    return `<div class="ext-cred">
      <span class="hint" style="margin:0">平台会话也按<b>每把密钥</b>分别保存 ——
        每把密钥可能是不同账号，各自的 IAM token 只有 3 小时。在下表对应行粘贴。</span>
    </div>`;
  }
  const has = info.has_token;
  // The token's own deadline, because SenseNova's IAM token lives three hours
  // (iat 23:37 -> exp 02:37, measured).  Without it the page simply stops
  // showing a number after three hours and nothing distinguishes "the session
  // ran out" from "the route is broken" -- the operator goes looking at the
  // wrong thing.  ``offline_access`` is in the scope, so the platform can
  // refresh it; this gateway cannot, so it reports the deadline.
  let life = "";
  if (has && info.seconds_left !== undefined && info.seconds_left !== null) {
    const left = Number(info.seconds_left);
    if (info.expired || left <= 0) {
      life = `<span class="tag bad" title="平台会话已过期，重新粘贴一次即可">会话已过期</span>`;
    } else {
      const mins = Math.round(left / 60);
      const shown = mins >= 60
        ? Math.floor(mins / 60) + " 小时 " + (mins % 60) + " 分"
        : mins + " 分钟";
      const tone = left <= 600 ? "bad" : (left <= 1800 ? "warn" : "ok");
      life = `<span class="tag ${tone}" title="IAM token 只有 3 小时有效期，过期后重新粘贴">会话剩 ${shown}</span>`;
    }
  }
  let renew = "";
  if (has) {
    if (info.renewable) {
      renew = `<span class="tag ok" title="已存刷新令牌，过期前会自动换新，不用再粘贴">自动续期</span>`;
    } else {
      renew = `<span class="tag warn" title="只存了 access_token，3 小时后要重新粘贴。补一个 refresh_token 即可自动续期">不会自动续期</span>`;
    }
    if (info.renewal_error) {
      renew += `<span class="tag bad" title="${esc(info.renewal_error)}">${esc(info.renewal_error)}</span>`;
    }
    if (info.read_error) {
      // The session can be perfectly valid and the read still fail (wrong
      // tenant, endpoint moved).  An empty quota cell would say none of that.
      renew += `<span class="tag bad" title="额度读取失败的原因">${esc(info.read_error)}</span>`;
    }
  }
  return `<div class="ext-cred">
      <span class="tag ${has ? "ok" : "warn"}">平台会话 ${has ? "已保存 " + esc(info.hint || "") : "未设置"}</span>
      ${life}
      ${renew}
      <span class="hint" style="margin:0">额度接口只认平台登录的 IAM token，推理用的 sk- 密钥会被拒</span>
      <button class="op" onclick="extSessionOpen('${esc(provider.id)}',0)">${has ? "更换会话" : "粘贴会话"}</button>
    </div>`;
}

function extSessionOpen(providerId, keyIndex) {
  const index = Number(keyIndex) || 0;
  EXT_SESSION = { providerId: providerId, keyIndex: index, saving: false };
  document.getElementById("login-mask").style.display = "flex";
  document.getElementById("login-title").textContent =
    "粘贴 " + providerId + " 第 " + (index + 1) + " 把密钥的平台会话";
  document.getElementById("login-body").innerHTML = `
    <div class="hint">这个平台的 <code>localStorage</code> 里<b>只有 access_token，没有 refresh_token</b>
      —— 它的前端登录回调把刷新令牌丢掉了，所以复制 localStorage 永远只能拿到 3 小时的那一半。
      要自动续期，得从登录那一次的网络响应里取。<b>只做一次，之后不用再回来。</b></div>
    <div class="hint" style="margin-top:8px">
      <b>第 1 步</b>　在 platform.sensenova.ai 退出登录，然后重新点「登录」（用 GitHub 或 Google）。<br>
      <b>第 2 步</b>　登录前先按 F12 打开开发者工具，切到 <b>Network</b> 面板，筛选框输入
      <code>nova/callback</code>。<br>
      <b>第 3 步</b>　完成登录后，列表里会出现一条 <code>auth/nova/callback</code> 请求 ——
      点它，右侧切到 <b>Response</b>（响应）标签。<br>
      <b>第 4 步</b>　把那段 JSON <b>整个复制</b>，粘到下面。<br>
      它长这样：<code style="display:block;margin:4px 0;padding:6px 8px;background:#f4f4f7;border-radius:6px;white-space:pre-wrap">{"access_token":"eyJ...","refresh_token":"ory_rt_...","is_new_user":false}</code>
    </div>
    <p><textarea id="session-token" rows="4" style="width:100%;box-sizing:border-box;
      font-family:ui-monospace,Menlo,monospace;font-size:12px;padding:8px 10px;
      border:1px solid #e2e2e8;border-radius:9px;resize:vertical"
      placeholder="粘贴第 4 步那段 JSON（必须含 refresh_token），或只粘 access_token"></textarea></p>
    <div class="hint">保存时网关会<b>当场拿 refresh_token 去换一次新令牌</b>：
      换成功才算数（页面会显示「自动续期已验证」），换不成功会直接告诉你原因，
      不会等到 3 小时后才发现。<br>
      只粘 access_token 也能读额度，但 3 小时后要重新来一遍 —— 那就失去意义了。</div>
    <p><button class="btn" onclick="extSessionSave()">保存</button>
       <span class="hint" id="session-state"></span></p>`;
}

//: Pull the two tokens out of whatever the operator pasted: the JSON the
//: dialog suggests, a bare access token, or a ``Bearer`` header value.
function extSessionParse(text) {
  const raw = String(text || "").trim();
  if (!raw) return { access: "", refresh: "" };
  if (raw.startsWith("{")) {
    try {
      const box = JSON.parse(raw);
      return {
        access: String(box.access || box.access_token || "").trim(),
        refresh: String(box.refresh || box.refresh_token || "").trim(),
      };
    } catch (error) {
      // Not JSON after all -- fall through and treat it as a bare token.
    }
  }
  return { access: raw, refresh: "" };
}

async function extSessionSave() {
  if (!EXT_SESSION) return;
  const box = document.getElementById("session-token");
  const state = document.getElementById("session-state");
  const parsed = extSessionParse(box ? box.value : "");
  const token = parsed.access;
  if (!token) {
    if (state) state.textContent = "请先粘贴 token";
    return;
  }
  if (state) state.textContent = "保存中…";
  try {
    const response = await fetch(
      "/api/console/ext/providers/" + encodeURIComponent(EXT_SESSION.providerId) + "/session",
      { method: "POST", headers: { "content-type": "application/json" },
        body: JSON.stringify({ token: token, refresh_token: parsed.refresh,
          key_index: Number(EXT_SESSION.keyIndex) || 0 }) }
    );
    const data = await response.json().catch(() => ({}));
    if (!response.ok) {
      if (state) state.textContent = "保存失败：" + (data.detail || response.status);
      return;
    }
    // The token is a credential: clear it from the DOM as soon as it is spent.
    if (box) box.value = "";
    if (state) {
      state.textContent = data.renewable
        ? "已保存，正在向平台验证刷新令牌…"
        : "已保存，正在读取额度…";
    }
    // A stored refresh token is not the same fact as a *working* one.  SenseNova
    // issues them with a short life of their own, and a paste that looks right
    // can still be refused -- finding that out three hours later, when the page
    // goes blank, is the worst possible moment.  So the save is followed by a
    // real refresh attempt, right now, while the operator is still here.
    if (data.renewable) {
      try {
        const check = await fetch(
          "/api/console/ext/providers/" + encodeURIComponent(EXT_SESSION.providerId) +
          "/session/verify?key_index=" + (Number(EXT_SESSION.keyIndex) || 0),
          { method: "POST" }
        );
        const verdict = await check.json().catch(() => ({}));
        if (state) {
          state.textContent = verdict.ok
            ? "已保存，自动续期已验证（平台刚换发了一张新令牌）"
            : "已保存，但自动续期失败：" + (verdict.reason || "平台拒绝了刷新令牌");
        }
        if (!verdict.ok) {
          await loadExternal();
          renderExternal();
          return;   // keep the dialog open so the message is read
        }
      } catch (error) {
        if (state) state.textContent = "已保存，续期验证请求失败：" + error;
      }
    }
    await loadExternal();
    renderExternal();
    setTimeout(closeLogin, 1600);
  } catch (error) {
    if (state) state.textContent = "保存失败：" + error;
  }
}

function extTabPanel(providers) {  const provider = providers.find((item) => item.id === extActiveTab(providers));
  if (!provider) return "";

  const models = provider.models || [];
  const keys = provider.keys || [];
  const adding = EXT_KEY_ADD && EXT_KEY_ADD.providerId === provider.id;

  return `
    <div style="margin-top:16px">
      <div class="label">${esc(provider.id)} 的密钥
        <span class="tag">${keys.length} 把</span>
        <button class="op" onclick="extKeyAddOpen('${esc(provider.id)}')"
          ${adding ? "disabled" : ""}>＋ 添加密钥</button></div>
      <div class="hint" style="margin-top:0">
        追加的密钥排在已有密钥后面，原有那把的开关与限速不受影响。
        关掉的密钥不会被轮询到；限速是每把密钥自己的 60 秒窗口上限。
        测试发一条极短的真实请求，不占这把密钥的额度。
      </div>
      ${adding ? extKeyAddPanel(provider) : ""}
      ${extCredentialPanel(provider)}
      ${extSessionPanel(provider)}
      ${keys.length ? extKeyRows(provider) : `<div class="msg">这条线路没有密钥
        （端点不需要认证时是正常的）。</div>`}

      <div class="label" style="margin-top:20px">${esc(provider.id)} 的模型
        <span class="tag">${models.length} 个</span>
        <button class="op" onclick="extModelOpen('${esc(provider.id)}', null)">＋ 添加模型</button></div>
      <div class="hint" style="margin-top:0">
        移除的模型不会再出现在 <code>/v1/models</code>。
        「获取可用模型」会向端点要一份清单，勾选的会带默认能力加进来。
      </div>
      ${extModelTable(provider)}
    </div>`;
}





async function applyAgent(targetId, models) {
  const response = await fetch("/api/console/client-config/apply", {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify({
      clients: [targetId],
      models: models,
      merge_models: true,
      dry_run: false,
    }),
  });
  const data = await response.json().catch(function () { return {}; });
  if (!response.ok) {
    alert("写入失败：" + (data.detail || ("HTTP " + response.status)));
    return false;
  }
  const restart = (data.restart_required || []).length ? "\n重启对应进程后生效。" : "";
  alert("已写入 " + targetId + "（" + models.length + " 个模型）" + restart);
  await loadAgents();
  renderAgents();
  return true;
}

async function oneClickAgent(targetId) {
  const models = freeModels();
  if (!models.length) {
    alert("没有可用的免费模型");
    return;
  }
  await applyAgent(targetId, models);
}

function openModelPicker(targetId) {
  PICK_TARGET = targetId;
  PICK_SELECTED = new Set(freeModels());
  document.getElementById("model-mask").style.display = "flex";
  document.getElementById("model-title").textContent = "选择模型 · " + targetId;
  renderModelPicker("");
}

function closeModelPicker() {
  document.getElementById("model-mask").style.display = "none";
}



function toggleModel(modelId, checked) {
  if (checked) PICK_SELECTED.add(modelId);
  else PICK_SELECTED.delete(modelId);
}

function toggleAllModels(checked) {
  const boxes = document.querySelectorAll("#model-body input[type=checkbox]");
  for (let i = 0; i < boxes.length; i++) {
    boxes[i].checked = checked;
    toggleModel(boxes[i].value, checked);
  }
}

async function applyPickedModels() {
  const models = Array.from(PICK_SELECTED);
  if (!models.length) {
    alert("至少选择一个模型");
    return;
  }
  const ok = await applyAgent(PICK_TARGET, models);
  if (ok) closeModelPicker();
}

async function openPat(providerId, platform) {
  document.getElementById("login-mask").style.display = "flex";
  document.getElementById("login-title").textContent = "粘贴 " + platform + " PAT";
  document.getElementById("login-body").innerHTML = `
    <div class="hint">在 qoder.com 登录后打开 <b>设置 → Personal Access Token</b>，
      生成一枚 <code>pt-</code> 开头的令牌，粘贴到这里。控制台只保存兑换出来的
      token 对，PAT 本身不落盘。</div>
    <p><input id="pat-input" type="text" spellcheck="false" autocomplete="off"
      placeholder="pt-…" style="width:100%;font-family:ui-monospace,monospace"
      onkeydown="if(event.key==='Enter')submitPat()"></p>
    <div id="pat-result"></div>
    <p><button class="btn" onclick="submitPat()">兑换并添加</button>
       <button class="btn" onclick="closeLogin()">取消</button></p>`;
  PAT_PROVIDER = providerId;
  const input = document.getElementById("pat-input");
  if (input) input.focus();
}

async function submitPat() {
  const providerId = PAT_PROVIDER;
  const input = document.getElementById("pat-input");
  const result = document.getElementById("pat-result");
  const pat = (input && input.value || "").trim();
  if (!pat) {
    if (result) result.innerHTML = "<div class='err'>请先粘贴 PAT</div>";
    return;
  }
  if (result) result.innerHTML = "<div class='hint'>正在兑换…</div>";
  try {
    const response = await fetch(
      "/api/console/accounts/" + encodeURIComponent(providerId) + "/pat",
      {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ pat: pat }),
      }
    );
    const data = await response.json().catch(() => ({}));
    if (!response.ok) {
      if (result) result.innerHTML = "<div class='err'>" + esc(data.detail || ("HTTP " + response.status)) + "</div>";
      return;
    }
    // The PAT is a credential: clear it from the DOM as soon as it is spent.
    if (input) input.value = "";
    if (result) result.innerHTML = "<div class='ok'>" + esc(data.message || "已添加") + "</div>";
    await load();
    setTimeout(closeLogin, 900);
  } catch (error) {
    if (result) result.innerHTML = "<div class='err'>" + esc(String(error)) + "</div>";
  }
}

// 魔粒领取：开一个真浏览器，人工登录一次，把当天的额度拿到手。
// 不做全自动是刻意的——每天定时、同出口、无头登录是最容易被风控识别的一类
// 画像，省下的是十秒，赔进去的是账号。所以这里必须由人点。
// 按 key 走：每把密钥是独立账号，各有一份持久化 profile，登录一次之后
// cookie 留着，下次多半不用再输密码。
async function claimAllowance(providerId, keyIndex) {
  keyIndex = Number(keyIndex || 0);
  const ok = confirm(
    "浏览器登录会用你电脑上的 Chrome 为这把密钥（#" + keyIndex + "）打开一个窗口。\n\n" +
    "这是兜底路径：日常签到用「签到」即可，只有首次登录拿 cookie 时才需要这个。\n\n" +
    "首次需要在这个窗口里登录魔搭。\n" +
    "你自己的 Chrome 可以照常开着，两边互不影响（目录是独立的）。\n\n" +
    "登录成功后窗口会自动关闭；想放弃就直接关掉窗口。\n\n" +
    "现在开始？"
  );
  if (!ok) return;

  let sessionId = "";
  try {
    const started = await fetch(
      "/api/console/accounts/" + encodeURIComponent(providerId) +
      "/claim?key_index=" + keyIndex,
      { method: "POST" }
    );
    const data = await started.json().catch(() => ({}));
    if (!started.ok) {
      alert("启动失败：" + (data.detail || ("HTTP " + started.status)));
      return;
    }
    sessionId = data.session_id;
  } catch (error) {
    alert("请求失败：" + error);
    return;
  }

  // 轮询到结束。有 profile 复用时通常几秒，首次登录要等操作员输入。
  for (let i = 0; i < 150; i++) {
    await new Promise((r) => setTimeout(r, 2000));
    let snapshot = null;
    try {
      const response = await fetch(
        "/api/console/accounts/" + encodeURIComponent(providerId) +
        "/claim/" + encodeURIComponent(sessionId)
      );
      if (response.status === 404) break;
      snapshot = await response.json().catch(() => null);
    } catch (error) {
      continue;
    }
    if (!snapshot) continue;
    if (snapshot.state === "done" || snapshot.state === "failed") {
      alert(snapshot.message || "领取结束");
      await loadSettings();
      renderBody();
      return;
    }
  }
  alert("等待超时。如果浏览器还开着，关掉它再刷新本页看看余额。");
}

// HTTP 签到：不开浏览器，只发两个 GET。**主路径。**
//
// 「打一次 users/login/info 就等于签到」已于 2026-12-15 跨天证实：两站当日
// daily_active 200 + aliyun_bindlogin 50 到账，expire_at 就是当天第一次访问
// 的时刻 + 1 天。所以日常签到点这个，浏览器那条（claimAllowance）降为兜底，
// 只在首次登录拿 cookie 时需要。
//
// 它的判据是**账单**而不是余额：余额会被 API 调用花掉（国内站当天 250 已发、
// 随后 125 次调用花光、余额归 0），只有账单里的 daily_active 能证明签到了。
async function checkinHttp(providerId, keyIndex) {
  keyIndex = Number(keyIndex || 0);
  const ok = confirm(
    "用 HTTP 直接签到（key #" + keyIndex + "）？\n\n" +
    "不会打开浏览器，只发两个请求：读登录信息 + 读今天账单。\n\n" +
    "结果看账单里有没有当天的 EARN 记录。\n\n" +
    "现在执行？"
  );
  if (!ok) return;

  let sessionId = "";
  try {
    const started = await fetch(
      "/api/console/accounts/" + encodeURIComponent(providerId) +
      "/magicubes-http?key_index=" + keyIndex,
      { method: "POST" }
    );
    const data = await started.json().catch(() => ({}));
    if (!started.ok) {
      alert("启动失败：" + (data.detail || ("HTTP " + started.status)));
      return;
    }
    sessionId = data.session_id;
  } catch (error) {
    alert("请求失败：" + error);
    return;
  }

  for (let i = 0; i < 30; i++) {
    await new Promise((r) => setTimeout(r, 1000));
    let snapshot = null;
    try {
      const response = await fetch(
        "/api/console/accounts/" + encodeURIComponent(providerId) +
        "/magicubes-http/" + encodeURIComponent(sessionId)
      );
      if (response.status === 404) break;
      snapshot = await response.json().catch(() => null);
    } catch (error) {
      continue;
    }
    if (!snapshot) continue;
    if (snapshot.state === "done" || snapshot.state === "failed") {
      alert(snapshot.message || "签到结束");
      await loadSettings();
      renderBody();
      return;
    }
  }
  alert("等待超时，刷新本页看余额与账单。");
}

async function openLogin(providerId, platform) {
  document.getElementById("login-mask").style.display = "flex";
  document.getElementById("login-title").textContent = "添加 " + platform + " 账号";
  document.getElementById("login-body").innerHTML = '<div class="hint">正在创建授权会话…</div>';
  try {
    const response = await fetch(
      "/api/console/accounts/" + encodeURIComponent(providerId) + "/login",
      { method: "POST" }
    );
    const data = await response.json().catch(() => ({}));
    if (!response.ok) {
      document.getElementById("login-body").innerHTML =
        '<div class="err">' + esc(data.detail || ("HTTP " + response.status)) + "</div>";
      return;
    }
    LOGIN = { providerId: providerId, sessionId: data.session_id, url: "", timer: null };
    renderLogin(data);
  } catch (error) {
    document.getElementById("login-body").innerHTML = '<div class="err">' + esc(String(error)) + "</div>";
  }
}



//: xAI prints a code instead of redirecting, so the operator has to hand it
//: back.  Submitting polls once immediately, which is why the result shows up
//: without waiting for the next tick.
async function submitLoginCode() {
  if (!LOGIN) return;
  const input = document.getElementById("login-code");
  const state = document.getElementById("login-state");
  const code = input ? input.value.trim() : "";
  if (!code) {
    if (state) state.textContent = "请先粘贴 code";
    return;
  }
  if (state) state.textContent = "正在兑换…";
  try {
    const response = await fetch(
      "/api/console/accounts/" + encodeURIComponent(LOGIN.providerId) +
      "/login/" + encodeURIComponent(LOGIN.sessionId) + "/code",
      {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify({ code: code }),
      }
    );
    const data = await response.json().catch(() => ({}));
    if (!response.ok) {
      if (state) state.textContent = "提交失败：" + (data.detail || response.status);
      return;
    }
    if (input) input.value = "";
    if (data.state === "done") {
      stopLoginTimer();
      if (state) state.textContent = data.message || "已加入账号池";
      await load();
      setTimeout(closeLogin, 1200);
      return;
    }
    if (state) state.textContent = data.message || "提交后仍未完成，请重试";
  } catch (error) {
    if (state) state.textContent = "提交失败：" + error;
  }
}

function copyLoginUrl() {
  if (!LOGIN || !LOGIN.url) {
    alert("授权地址还没拿到，请等一秒后重试（设备码是向授权服务器申请的）");
    return;
  }
  navigator.clipboard.writeText(LOGIN.url).then(
    () => alert("链接已复制，在浏览器打开完成授权"),
    () => alert(LOGIN.url)
  );
}

//: The two sign-in actions, or a waiting line while the url is still unknown.
//: Kept as one function so the first paint and every poll render identically.
function loginActions(url) {
  if (!url) return '<p class="hint">正在申请授权地址…</p>';
  return '<p><a class="btn" href="' + esc(url) +
    '" target="_blank" rel="noreferrer">打开授权页</a> ' +
    '<button class="btn" onclick="copyLoginUrl()">复制链接</button></p>';
}

async function pollLogin() {
  if (!LOGIN) return;
  const state = document.getElementById("login-state");
  try {
    const response = await fetch(
      "/api/console/accounts/" + encodeURIComponent(LOGIN.providerId) +
      "/login/" + encodeURIComponent(LOGIN.sessionId)
    );
    const data = await response.json().catch(() => ({}));
    if (!response.ok) {
      if (state) state.textContent = "会话失效：" + (data.detail || response.status);
      stopLoginTimer();
      return;
    }
    if (data.state === "pending") {
      // The device code arrives on the first poll, so this is where the url
      // first exists.  Without redrawing the actions the buttons keep the
      // empty href they were born with (measured 2026-12-08 on vibe).
      if (data.url && data.url !== LOGIN.url) {
        LOGIN.url = data.url;
        const actions = document.getElementById("login-actions");
        if (actions) actions.innerHTML = loginActions(data.url);
      }
      if (state) state.textContent = data.message || "等待授权…";
      return;
    }
    stopLoginTimer();
    if (data.state === "done") {
      if (state) state.textContent = data.message || "已加入账号池";
      await load();
      setTimeout(closeLogin, 1200);
    } else {
      if (state) state.textContent = "失败：" + (data.message || data.state);
    }
  } catch (error) {
    if (state) state.textContent = "轮询失败：" + error;
    stopLoginTimer();
  }
}

async function submitImport() {
  if (!LOGIN) return;
  const body = {
    uid: document.getElementById("imp-uid").value.trim(),
    access_token: document.getElementById("imp-access").value.trim(),
    refresh_token: document.getElementById("imp-refresh").value.trim(),
    nickname: document.getElementById("imp-name").value.trim(),
  };
  try {
    const response = await fetch(
      "/api/console/accounts/" + encodeURIComponent(LOGIN.providerId) + "/import",
      { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify(body) }
    );
    const data = await response.json().catch(() => ({}));
    if (!response.ok) { alert("失败：" + (data.detail || ("HTTP " + response.status))); return; }
    alert(data.message || "已导入");
    closeLogin();
    await load();
  } catch (error) {
    alert("请求失败：" + error);
  }
}

// -- account multi-select -------------------------------------------------
// Keyed by provider so a selection can never leak into another platform's
// table: the ids are only unique inside one provider's pool.
let ACCOUNT_PICK = new Set();
let ACCOUNT_PICK_OWNER = "";

function pickKey(providerId, accountId) {
  return providerId + "::" + accountId;
}

function providerAccounts(providerId) {
  const provider = DATA.providers.find((item) => item.provider_id === providerId);
  return ((provider || {}).panel || {}).accounts || [];
}

// Drop ids that vanished (deleted, or reloaded away) and start clean when the
// operator moved to another platform.
function pickReset(providerId, accounts) {
  if (ACCOUNT_PICK_OWNER !== providerId) {
    ACCOUNT_PICK = new Set();
    ACCOUNT_PICK_OWNER = providerId;
    return;
  }
  const live = new Set((accounts || []).map((a) => pickKey(providerId, a.account_id)));
  ACCOUNT_PICK = new Set([...ACCOUNT_PICK].filter((key) => live.has(key)));
}

function syncPick(providerId) {
  const total = providerAccounts(providerId).length;
  const picked = ACCOUNT_PICK.size;
  const all = document.getElementById("pick-all");
  if (all) {
    all.checked = total > 0 && picked === total;
    all.indeterminate = picked > 0 && picked < total;
  }
  const del = document.getElementById("pick-delete");
  if (del) {
    del.disabled = picked === 0;
    del.textContent = picked ? `删除选中（${picked}）` : "删除选中";
  }
}

function pickToggle(providerId, accountId) {
  const key = pickKey(providerId, accountId);
  if (ACCOUNT_PICK.has(key)) ACCOUNT_PICK.delete(key);
  else ACCOUNT_PICK.add(key);
  syncPick(providerId);
}

function pickAll(providerId, checked) {
  ACCOUNT_PICK_OWNER = providerId;
  ACCOUNT_PICK = new Set(
    checked ? providerAccounts(providerId).map((a) => pickKey(providerId, a.account_id)) : []
  );
  document.querySelectorAll("input.pick").forEach((box) => {
    if (box.dataset.provider === providerId) box.checked = checked;
  });
  syncPick(providerId);
}

// Delete one by one rather than in one batch call: the per-account endpoint
// already returns the trash path, and a serial loop keeps the console honest
// about which account failed instead of failing all of them together.
async function deletePicked(providerId) {
  const accounts = providerAccounts(providerId);
  const picked = accounts.filter((a) =>
    ACCOUNT_PICK.has(pickKey(providerId, a.account_id)));
  if (!picked.length) return;
  const names = picked.slice(0, 8).map((a) => a.label || a.account_id).join("\n");
  const more = picked.length > 8 ? `\n…共 ${picked.length} 个` : "";
  if (!confirm(`删除选中的 ${picked.length} 个账号？\n${names}${more}\n\n导入的账号移入回收站（可在 trash/ 找回）；\n桌面端登录的账号只从本网关移除，凭证仍归上游客户端。`)) return;
  const button = document.getElementById("pick-delete");
  const failed = [];
  // A desktop-sourced account is not moved to trash -- its credential belongs
  // to the upstream client, so "delete" records a tombstone and the account
  // leaves this gateway only.  Reporting that as a plain success would imply a
  // file was moved, which is the wrong mental model for the next deletion.
  const detached = [];
  let index = 0;
  for (const account of picked) {
    index += 1;
    if (button) button.textContent = `删除中 ${index}/${picked.length}…`;
    try {
      const response = await fetch(
        `/api/console/accounts/${encodeURIComponent(providerId)}/trash`,
        {
          method: "POST",
          headers: { "content-type": "application/json" },
          body: JSON.stringify({ account_id: account.account_id }),
        }
      );
      const data = await response.json().catch(() => ({}));
      if (!response.ok) {
        failed.push(`${account.label || account.account_id}：${data.detail || ("HTTP " + response.status)}`);
      } else if (data.removed === "desktop") {
        detached.push(`${account.label || account.account_id}：${data.message || "已从网关移除"}`);
      }
    } catch (error) {
      failed.push(`${account.label || account.account_id}：${error}`);
    }
  }
  ACCOUNT_PICK = new Set();
  await load();
  const moved = picked.length - failed.length - detached.length;
  const lines = [];
  if (moved) lines.push(`已移入回收站 ${moved} 个。`);
  if (detached.length) {
    lines.push(`已从网关移除 ${detached.length} 个（凭证仍归上游客户端）：`);
    lines.push(...detached);
  }
  if (failed.length) {
    lines.push(`失败 ${failed.length} 个：`);
    lines.push(...failed);
  }
  if (lines.length) alert(lines.join("\n"));
}

// One real turn per account, strictly one after another: firing ten at once
// is what turns a credential probe into a rate window for the whole pool.
async function testAllAccounts(providerId) {
  const accounts = providerAccounts(providerId);
  if (!accounts.length) { alert("这个平台没有账号可测试"); return; }
  if (!confirm(`逐个用真实请求测试 ${accounts.length} 个账号？\n串行执行，每个账号消耗一点额度。`)) return;
  const button = document.getElementById("test-all");
  const original = button ? button.textContent : "";
  const failed = [];
  let index = 0;
  let cooled = "";
  for (const account of accounts) {
    index += 1;
    if (button) { button.disabled = true; button.textContent = `测试中 ${index}/${accounts.length}…`; }
    try {
      const response = await fetch(
        `/api/console/accounts/${encodeURIComponent(providerId)}/test`,
        {
          method: "POST",
          headers: { "content-type": "application/json" },
          body: JSON.stringify({ account_id: account.account_id }),
        }
      );
      const data = await response.json().catch(() => ({}));
      if (!response.ok) {
        failed.push(`${account.label || account.account_id}：${data.detail || ("HTTP " + response.status)}`);
      } else if (!data.ok) {
        failed.push(`${account.label || account.account_id}：${data.message || "失败"}`);
      }
      // 风控/限流命中会把整个平台冻住。继续打下一条只会把更多号打进同一
      // 个设备指纹，所以这里停手，剩余账号如实标成「未测」。
      if (data.provider_cooling) {
        cooled = `平台已进入冷却，剩余 ${accounts.length - index} 个账号未测（继续测会把更多号打进同一个风控）。`;
        break;
      }
    } catch (error) {
      failed.push(`${account.label || account.account_id}：${error}`);
    }
  }
  if (button) { button.disabled = false; button.textContent = original; }
  await load();
  const passed = accounts.length - failed.length - (cooled ? accounts.length - index : 0);
  alert(`测试完成：通过 ${passed} / 失败 ${failed.length}` +
    (cooled ? "\n" + cooled : "") +
    (failed.length ? "\n\n" + failed.join("\n") : ""));
}

async function accountAction(button) {
  const providerId = button.dataset.provider;
  const accountId = button.dataset.account;
  const label = button.dataset.label || accountId;
  const action = button.dataset.action;
  let path = `/api/console/accounts/${encodeURIComponent(providerId)}/`;
  const body = { account_id: accountId };
  if (action === "toggle") {
    body.enabled = button.dataset.enabled === "1";
    path += "enabled";
  } else if (action === "test") {
    path += "test";
  } else if (action === "refresh") {
    path += "refresh";
  } else if (action === "trash") {
    if (!confirm(`删除账号 ${label}？\n导入的账号移入回收站（可在 data/<platform>/trash/ 找回）；\n桌面端登录的账号只从本网关移除，凭证仍归上游客户端。`)) return;
    path += "trash";
  }
  const original = button.textContent;
  button.disabled = true;
  button.textContent = action === "test" ? "测试中…" : (action === "refresh" ? "续期中…" : "处理中…");
  try {
    const response = await fetch(path, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify(body),
    });
    const data = await response.json().catch(() => ({}));
    if (!response.ok) {
      alert("失败：" + (data.detail || ("HTTP " + response.status)));
    } else if (action === "test") {
      const cost = data.latency_ms == null ? "" : `（${data.latency_ms} ms）`;
      const preview = data.preview ? "\n返回：" + data.preview : "";
      alert((data.ok ? "测试通过" : "测试失败") + cost + "\n" + (data.message || "") + preview);
    } else if (action === "refresh") {
      const before = clockText(data.previous_expires_at);
      const after = clockText(data.expires_at);
      const when = data.expires_at ? `\n有效期至：${after}` : "";
      alert((data.ok ? "续期成功" : "续期失败") + when +
        (before && before !== after ? `\n（原为 ${before}）` : "") +
        (data.error ? "\n" + data.error : ""));
    } else {
      alert(data.message || "完成");
    }
    await load();
  } catch (error) {
    alert("请求失败：" + error);
  } finally {
    button.disabled = false;
    button.textContent = original;
  }
}

// Epoch seconds (sometimes milliseconds, depending on the platform) to a local
// timestamp. A zero or missing value renders as empty rather than 1970.
function clockText(value) {
  let seconds = Number(value || 0);
  if (!seconds) return "";
  if (seconds > 1e11) seconds = seconds / 1000;
  const d = new Date(seconds * 1000);
  const pad = (n) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ` +
    `${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

// How long a limit still has to run, in the unit a person actually reads.
function leftText(until) {
  const end = Number(until || 0);
  if (!end) return "-";
  if (end > 1e11) return "-";
  const left = Math.floor(end - Date.now() / 1000);
  if (left <= 0) return "已恢复";
  const days = Math.floor(left / 86400);
  const hours = Math.floor((left % 86400) / 3600);
  const minutes = Math.floor((left % 3600) / 60);
  if (days) return `${days} 天 ${hours} 小时`;
  if (hours) return `${hours} 小时 ${minutes} 分`;
  return `${Math.max(1, minutes)} 分`;
}

// -- account rename ---------------------------------------------------------
// The name cell is an input rather than a button: an operator renaming an
// account is typing an email, and a modal for one field is worse than an
// editable cell. Enter and blur both save; the button exists because a cell
// with an input and no visible action reads as "not saved yet".

async function saveName(input) {
  const providerId = input.dataset.provider;
  const accountId = input.dataset.account;
  const label = input.value.trim();
  const previous = input.dataset.saved || "";
  if (label === previous) return;  // blur after Enter must not double-post
  input.disabled = true;
  try {
    const response = await fetch(
      `/api/console/accounts/${encodeURIComponent(providerId)}/label`,
      {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify({ account_id: accountId, label }),
      }
    );
    const data = await response.json().catch(() => ({}));
    if (!response.ok) {
      alert("保存失败：" + (data.detail || ("HTTP " + response.status)));
      input.value = previous;
      return;
    }
    input.dataset.saved = data.label || "";
    input.value = data.label || "";
    await load();
  } catch (error) {
    alert("请求失败：" + error);
    input.value = previous;
  } finally {
    input.disabled = false;
  }
}

function nameKey(event) {
  if (event.key === "Enter") {
    event.preventDefault();
    event.target.blur();   // blur triggers saveName through onchange
  } else if (event.key === "Escape") {
    event.target.value = event.target.dataset.saved || "";
    event.target.blur();
  }
}

function saveNameBtn(button) {
  const cell = button.closest(".name-edit");
  const input = cell && cell.querySelector(".name-input");
  if (input) saveName(input);
}


async function load(soft = false, skipQuota = false, onlyPlatform = "") {
  // Balances are the only part of the overview that talks to an upstream, and
  // they are slow on a cold cache (minimax 8 s, orca 2.5 s, kiro 2.1 s).  The
  // first paint asks for the card *without* them so the page appears at once,
  // then a second call fills the numbers in.
  //
  // ``onlyPlatform`` narrows the request to the one card a provider page draws.
  // It used to fetch all sixteen cards every 5 s and throw fifteen of them away
  // -- and the discarded ones included the balance reads, which are the only
  // part of this endpoint that touches an upstream.  The sidebar still needs the
  // full list, so a narrowed answer is *merged* into the existing one rather
  // than replacing it.
  let url = "/api/console/overview";
  const params = [];
  if (skipQuota) params.push("quota=0");
  if (onlyPlatform) params.push("platform=" + encodeURIComponent(onlyPlatform));
  if (params.length) url += "?" + params.join("&");
  const response = await fetch(url);
  if (!response.ok) {
    document.getElementById("content").innerHTML =
      '<div class="err">读取失败：HTTP ' + response.status + '</div>';
    return false;
  }
  const incoming = await response.json();
  if (onlyPlatform) {
    const fresh = (incoming.providers || []);
    const byId = new Map((DATA.providers || []).map((p) => [p.provider_id, p]));
    for (const card of fresh) byId.set(card.provider_id, card);
    DATA = { ...DATA, providers: Array.from(byId.values()) };
  } else {
    DATA = incoming;
  }
  // A poll that returns the same document must not touch the DOM: replacing
  // the whole page every 15 s is what made the table blink.
  const sig = signature(DATA);
  const changed = !soft || sig !== OVERVIEW_SIG;
  OVERVIEW_SIG = sig;
  if (!ACTIVE) ACTIVE = "__overview__";
  if (ACTIVE === "__overview__" && !METRICS) await loadMetrics();
  if (ACTIVE === "__logs__" && !LOGS) await loadLogs();
  if (ACTIVE === "__settings__" && !SETTINGS) await loadSettings();
  // The exit slots feed every account row's picker, not just the egress page:
  // without this a platform page opened straight from boot rendered every
  // binding as 直连 until the operator visited 出口隔离 once (measured
  // 2026-12-19 on vibe: enzonic only appeared after switching pages twice).
  if (!EGRESS) await loadEgress(false);
  if (changed) {
    renderSidebar();
    renderBody();
  }
  return changed;
}

// Boot: paint first, then let the balances arrive.  Showing an empty console
// for ~50 s after a restart was the whole complaint; the account rows and the
// model lists are local and render in well under a second.
(async () => {
  await load(false, true);
  // The second call is a *soft* update: it only repaints if the numbers really
  // changed, so filling in balances does not rebuild a page the operator has
  // already started using.
  load(true, false).catch(() => {});
})();
// Poll cadence, per page.  One flat 15 s tick used to serve every page, which
// meant two opposite mistakes at once: the request table (the one thing that
// changes second by second) was too slow, and the settings page (which changes
// only when the operator edits it) was refetched four times a minute for
// nothing.  The numbers below are what each page actually needs:
//
//   * provider page  -- the 流水 columns are the live signal; 5 s.
//   * overview       -- metrics move on a minute scale; 10 s.
//   * usage / egress -- quota is read from the upstream, the expensive call of
//                      the two; 30 s is enough to watch a budget fall.
//   * logs           -- a page the operator opens to watch something happen; 5 s.
//   * settings       -- edited by hand, never by the clock; 60 s.
//
// A hidden tab polls nothing at all.  A background tab that keeps calling
// /api/console/overview every 15 s is how a console left open overnight ends up
// holding a slot on the upstream for a human who is asleep.
const POLL_MS = {
  provider: 5000,
  "__overview__": 10000,
  "__logs__": 5000,
  "__usage__": 30000,
  "__egress__": 30000,
  "__settings__": 60000,
  "__external__": 10000,
};
const POLL_DEFAULT_MS = 15000;

function pollInterval() {
  if (typeof document !== "undefined" && document.hidden) return 0;
  if (!ACTIVE) return POLL_DEFAULT_MS;
  if (Object.prototype.hasOwnProperty.call(POLL_MS, ACTIVE)) return POLL_MS[ACTIVE];
  if (ACTIVE.startsWith("__")) return POLL_DEFAULT_MS;
  return POLL_MS.provider;
}

let POLL_TIMER = 0;
let POLL_INFLIGHT = false;

async function pollOnce() {
  // A slow tick (the upstream read can take seconds) must not overlap the next
  // one: two /api/console/overview calls in flight double the load and can
  // paint the older answer last.
  if (POLL_INFLIGHT) return;
  POLL_INFLIGHT = true;
  try {
    // The external-routes page reads its balances from /ext/providers, which
    // the overview endpoint does not carry.  Poll that list on this page so a
    // spent key's balance moves without a manual refresh -- the chat path
    // already invalidates the cached reading on every spend, this is the other
    // half of that contract.  Soft: only repaint when the data really changed.
    if (ACTIVE === "__external__" && EXTERNAL && !EXTERNAL.error) {
      const prev = signature(EXTERNAL);
      await loadExternal();
      if (
        EXTERNAL && !EXTERNAL.error &&
        signature(EXTERNAL) !== prev &&
        !EXT_DRAFT && !EXT_MODEL_EDIT
      ) {
        renderExternal();
      }
      return;
    }
    // A provider page only draws its own card, so ask for just that one.  The
    // merge in ``load`` keeps the sidebar whole.
    const only = ACTIVE && !ACTIVE.startsWith("__") ? ACTIVE : "";
    const changed = await load(true, false, only);
    if (!changed && ACTIVE && !ACTIVE.startsWith("__")) {
      // Only the request table is polled on a provider page; everything else
      // stays exactly where the user left it.
      await loadRequests(true);
      // The board's own 流水 columns (请求 / TOKEN / 缓存) come from the usage map,
      // which used to be fetched once and then never again -- so a page left open
      // kept showing whatever it saw at startup. Refresh it on the same cadence
      // as the request table, but only repaint when the numbers actually moved.
      const before = signature(USAGE_ACCOUNTS);
      const wasLoaded = USAGE_ACCOUNTS_LOADED && USAGE_ACCOUNTS_AT > 0;
      await ensureUsageAccounts(true);
      // Repaint when the numbers moved *or* when the map only just started
      // loading successfully. The two signatures are both `{}` on the first
      // attempt, so a fetch that failed once and then succeeded would otherwise
      // leave the columns blank until the page was reloaded by hand.
      const nowLoaded = USAGE_ACCOUNTS_LOADED && USAGE_ACCOUNTS_AT > 0;
      if (signature(USAGE_ACCOUNTS) !== before || nowLoaded !== wasLoaded) renderBody();
      return;
    }
    if (ACTIVE === "__overview__") {
      await loadMetrics();
      const sig = signature(METRICS);
      if (sig !== METRICS_SIG) { METRICS_SIG = sig; renderBody(); }
    }
    if (ACTIVE === "__logs__") { await loadLogs(); renderLogRows(); }
    if (ACTIVE === "__settings__") {
      // The settings page is a full innerHTML rebuild, and the injection editor
      // lives inside it.  Repainting while the operator is mid-sentence would
      // throw away the caret and every unsaved keystroke, so a focused editor
      // suppresses the poll -- the page catches up when they click elsewhere.
      if (!injectBusy()) renderBody();
    }
    if (ACTIVE === "__egress__" && !(EGRESS && EGRESS.probed)) { await loadEgress(false); renderBody(); }
    if (ACTIVE === "__usage__") {
      // The quota block is the point of this page: it has to follow the upstream,
      // not freeze until the operator clicks away. Re-render only when the data
      // actually moved -- renderBody restores <details> state, but skipping the
      // rewrite entirely is cheaper and avoids any chance of a flicker.
      await loadUsage();
      const sig = signature(USAGE);
      if (sig !== USAGE_SIG) { USAGE_SIG = sig; renderBody(); }
    }
  } catch (err) {
    // A poll that throws must not stop the timer.  Without this the console went
    // silently stale after one failed request, which reads as "the gateway is
    // dead" while every other page still works.
    console.warn("poll failed:", err);
  } finally {
    POLL_INFLIGHT = false;
  }
}

// A self-rescheduling timeout rather than setInterval: the gap is re-read every
// round, so switching pages or hiding the tab takes effect on the next tick
// instead of being pinned to whatever interval the timer was created with.
function schedulePoll() {
  if (POLL_TIMER) clearTimeout(POLL_TIMER);
  const next = pollInterval();
  if (!next) { POLL_TIMER = 0; return; }
  POLL_TIMER = setTimeout(async () => {
    await pollOnce();
    schedulePoll();
  }, next);
}

document.addEventListener("visibilitychange", () => {
  if (document.hidden) {
    // Stop the timer outright: a hidden tab should cost nothing, not poll on a
    // longer interval.
    if (POLL_TIMER) { clearTimeout(POLL_TIMER); POLL_TIMER = 0; }
    return;
  }
  // Coming back: poll at once so the operator does not read stale numbers while
  // waiting out a 30 s usage interval, then resume the normal cadence.
  pollOnce().finally(schedulePoll);
});
schedulePoll();
