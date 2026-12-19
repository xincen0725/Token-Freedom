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

async function loadMetrics() {
  try {
    const response = await fetch("/api/console/metrics?window=3600");
    METRICS = response.ok ? await response.json() : { error: "HTTP " + response.status };
  } catch (error) {
    METRICS = { error: String(error) };
  }
}

async function loadEgress(probe) {
  try {
    const response = await fetch("/api/console/egress" + (probe ? "?probe=1" : ""));
    EGRESS = response.ok ? await response.json() : { error: "HTTP " + response.status };
  } catch (error) {
    EGRESS = { error: String(error) };
  }
}

function esc(value) {
  return String(value == null ? "" : value)
    .replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;");
}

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
const SETTING_SCOPE = {
  compress: { label: "原生平台", note: "外接线路直通，不压缩" },
  toolsCase: { label: "仅 OrcaTerm", note: "外接线路不经过工具名桥接" },
  agentRules: { label: "全部线路", note: "含外接线路" },
  memory: { label: "部分原生平台", note: "外接线路无记忆子系统" },
};

function scopeTag(scope) {
  const item = SETTING_SCOPE[scope];
  if (!item) return "";
  const wide = scope === "agentRules";
  return '<span class="tag ' + (wide ? "ok" : "") + '" title="' + esc(item.note) + '">' +
    "适用于：" + esc(item.label) + "</span>";
}

function healthDot(provider) {
  const ok = (provider.health || {}).ok;
  return ok === false ? "bad" : ok ? "ok" : "";
}

function navButton(label, id, extra) {
  const button = document.createElement("button");
  button.className = "nav-item" + (ACTIVE === id ? " active" : "");
  button.innerHTML = (extra || "") + esc(label);
  button.onclick = async () => {
    // Paint first, fetch second.  The account board needs the usage map, but
    // awaiting it here made the click itself feel dead: nothing repainted
    // until the request came back, and if the 15 s poll rebuilt the sidebar
    // during that window the button the operator was pressing was replaced
    // mid-click -- so the platform page only opened *after* a nav item that
    // skips the fetch (overview/usage/logs) had been visited first.
    ACTIVE = id;
    renderSidebar();
    renderBody();
    if (id === "__overview__") await loadMetrics();
    if (id === "__usage__") { await loadUsage(); USAGE_SIG = signature(USAGE); }
    if (id === "__egress__") await loadEgress(false);
    if (id === "__logs__") await loadLogs();
    if (id === "__tavily__") await loadTavily();
    if (id === "__settings__") await loadSettings();
    if (id === "__agents__") await loadAgents();
    if (id === "__external__") await loadExternal();
    if (!id.startsWith("__")) await ensureUsageAccounts();
    // Repaint once the page's own data has landed; the first paint above
    // already answered the click, this one fills in the numbers.
    if (ACTIVE === id) {
      renderSidebar();
      renderBody();
    }
  };
  return button;
}

function renderSidebar() {
  const bar = document.getElementById("sidebar");
  bar.innerHTML = "";
  const group = (title) => {
    const head = document.createElement("div");
    head.className = "nav-group";
    head.textContent = title;
    bar.appendChild(head);
  };
  const icon = (mark) => '<span class="nav-ico">' + mark + "</span>";
  group("总览");
  bar.appendChild(navButton("总览", "__overview__", icon("◎")));
  group("流量与观测");
  bar.appendChild(navButton("用量统计", "__usage__", icon("≋")));
  bar.appendChild(navButton("日志", "__logs__", icon("☰")));
  group("网络");
  bar.appendChild(navButton("出口隔离", "__egress__", icon("⇄")));
  bar.appendChild(navButton("搜索服务", "__tavily__", icon("⌕")));

  // One entry per provider.  Every provider is international today, so a
  // platform heading plus an "intl" child would just repeat itself; the realm
  // goes into the label instead.
  //
  // Console-created routes are split into their own group below rather than
  // listed here: they have no panel, no accounts and no quota, so among the
  // eight built-in adapters they would read as broken platforms instead of one
  // extra route.
  group("原生平台");
  for (const provider of DATA.providers) {
    if (provider.origin === "runtime") continue;
    const dot = '<span class="dot ' + healthDot(provider) + '"></span>';
    const label = (PLATFORM_LABELS[provider.platform] || provider.platform) +
      " " + (REALM_LABELS[provider.realm] || provider.realm);
    bar.appendChild(navButton(label, provider.provider_id, dot));
  }

  // One entry, not one per route.  A console-created route is managed inside
  // that page (its own tab strip, keys, models); giving it a sidebar entry
  // opened the platform view instead, which asks for accounts and a panel it
  // does not have -- it read as a broken platform rather than one extra route.
  group("外接");
  bar.appendChild(navButton("外接模型", "__external__"));
  group("管理");
  bar.appendChild(navButton("设置", "__settings__", icon("⚙")));
  // Opens a dialog rather than switching the view, so it keeps the nav style
  // without touching ACTIVE.
  bar.appendChild(navButton("智能体配置", "__agents__", icon("◈")));
}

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

async function loadTavily() {
  try {
    const response = await fetch("/api/console/tavily");
    const data = await response.json().catch(() => ({}));
    TAVILY = response.ok ? data : { error: data.detail || ("HTTP " + response.status) };
  } catch (error) {
    TAVILY = { error: String(error) };
  }
}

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

function renderTavily() {
  const root = document.getElementById("content");
  if (!TAVILY) { root.innerHTML = '<div class="empty">加载中…</div>'; return; }
  if (TAVILY.error) {
    root.innerHTML = '<div class="err">读取失败：' + esc(TAVILY.error) + "</div>";
    return;
  }
  const rows = TAVILY.keys || [];
  const orphans = TAVILY.orphaned || [];
  const body = rows.map((row) => {
    const official = row.official || {};
    const plan = official.plan ? esc(official.plan) : "—";
    const localUsed = row.used === undefined ? "—" : row.used;
    // 官方是延迟统计，正常情况下本网关扣费 ≥ 官方（我们刚发出去的还没计入）。
    // 反过来 —— 官方明显大于本地 —— 说明这个 key 还在别处被用，那才是要提示的。
    // 给 5 分容差：官方统计有几分钟延迟，个位数差异是时间差不是异常。
    const offUsed = Number(official.usage) || 0;
    const locUsed = Number(row.used) || 0;
    const elsewhere = official.ok && offUsed > locUsed + 5;
    const localCell = elsewhere
      ? `<span class="mono">${localUsed}</span>
         <span class="hint" title="官方用量明显高于本网关扣费，说明这个 key 还有别的调用方">（别处也用）</span>`
      : `<span class="mono">${localUsed}</span>`;
    const src = row.remaining_source === "official" ? "官方" : "本地估算";
    return `
    <tr>
      <td class="mono">${esc(row.masked || "")}</td>
      <td>${official.ok ? '<span class="ok">可用</span>' : '<span class="bad">' + esc(official.error || "不可用") + "</span>"}</td>
      <td>${plan}</td>
      <td>${tavilyBar(row)}</td>
      <td>${localCell}</td>
      <td>${row.remaining === null || row.remaining === undefined ? "—" : row.remaining}
        <span class="hint">（${esc(src)}）</span></td>
      <td><button class="op danger" onclick="removeTavilyKey('${esc(row.masked || "")}')">删除</button></td>
    </tr>`;
  }).join("");

  root.innerHTML = `
    <div class="card">
      <div style="display:flex;justify-content:space-between;align-items:baseline;margin-bottom:12px">
        <strong>搜索服务 · Tavily</strong>
        <span class="hint">${rows.length} 个 key · ${TAVILY.healthy} 个可用 · 总剩余 ${TAVILY.total_remaining}</span>
      </div>
      <div class="hint" style="margin-bottom:10px">
        官方用量读自 <code>GET api.tavily.com/usage</code>，<b>它是延迟统计</b> —— 刚发出去的搜索要过一会儿才计入，
        所以官方数字通常小于真实扣费。「本网关扣费」按每次搜索响应体里的 <code>usage.credits</code> 累加
        （<code>basic</code>/<code>fast</code> 各 1 分，<code>advanced</code> 2 分），是这一侧最准的数。
        <br>两者关系：本网关扣费 <b>≤</b> 官方用量（差值 = 同一 key 在别处被用掉的量）。
        key 存在 <code>data/tavily.json</code>，改完立即生效，不用重启。
      </div>
      <div class="table-wrap">
        <table class="grid">
          <thead><tr>
            <th>Key</th><th>状态</th><th>套餐</th><th>官方用量</th>
            <th>本网关扣费</th><th>剩余</th><th></th>
          </tr></thead>
          <tbody>${body || '<tr><td colspan="7" class="empty">池子里没有 key</td></tr>'}</tbody>
        </table>
      </div>
      ${orphans.length ? `<div class="hint" style="margin-top:10px">
        本地计数里还有已删除的旧 key：<span class="mono">${orphans.map(esc).join("、")}</span>
        —— 那是历史遗留，不影响当前池子。
      </div>` : ""}
      <div style="margin-top:14px;display:flex;gap:8px;align-items:center">
        <input id="tavily-new-key" type="text" placeholder="粘贴 tvly- 开头的 key"
          style="flex:1;padding:6px 8px;border:1px solid var(--line);border-radius:6px">
        <button class="op" onclick="addTavilyKey()">添加并验证</button>
      </div>
      <div class="hint" style="margin-top:6px">
        添加前会先用这个 key 打一次官方用量接口：无效的 key 不会写进文件。
      </div>
    </div>`;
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

async function loadLogs() {
  try {
    // Fetch the whole buffer, then filter locally: a level/module/keyword
    // filter that only sees the last N rows would hide the error you are
    // looking for as soon as more than N info lines arrive. The buffer holds
    // 500 rows, so asking for 200 threw away the older half before any filter
    // ran -- which is how WARN/ERROR appeared to be "not recorded" while the
    // panel showed nothing but INFO (observed 2026-12-03).
    const response = await fetch("/api/console/logs?limit=500");
    const data = await response.json().catch(() => ({}));
    LOGS = response.ok ? (data.logs || []) : { error: data.detail || ("HTTP " + response.status) };
  } catch (error) {
    LOGS = { error: String(error) };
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

function renderLogRows() {
  const tbody = document.querySelector("#logs-card table.logs tbody");
  if (!tbody) { renderLogs(); return; }
  tbody.innerHTML = logRowsHtml();
}

function renderLogs() {
  const root = document.getElementById("content");
  if (!LOGS) { root.innerHTML = '<div class="empty">加载中…</div>'; return; }
  if (LOGS.error) {
    root.innerHTML = '<div class="err">读取失败：' + esc(LOGS.error) + '</div>';
    return;
  }
  // The 15 s poll must not steal focus while the operator is typing a filter.
  const active = document.activeElement;
  const typing = active && active.id === "log-keyword";
  const caret = typing ? active.selectionStart : null;
  root.innerHTML = `
    <div class="card" id="logs-card">
      <div class="label"><span class="log-title">运行日志 ${limitPicker("logs")}</span>
        <span class="hint" style="margin:0">北京时间 · 每 15 秒刷新</span></div>
      <div class="log-filterbar">
        ${logChipGroup("level", LOG_LEVELS, LOG_FILTER.level)}
        <span class="sep"></span>
        ${logChipGroup("module", LOG_MODULES, LOG_FILTER.module)}
        <input id="log-keyword" placeholder="过滤关键字（如 deepseek、401、error）…"
          value="${esc(LOG_FILTER.keyword)}" oninput="onLogKeyword(this)">
      </div>
      <table class="logs"><thead><tr><th>时间</th><th>级别</th><th>来源</th><th>内容</th></tr></thead>
        <tbody>${logRowsHtml()}</tbody></table>
    </div>`;
  if (typing) {
    const el = document.getElementById("log-keyword");
    el.focus();
    el.setSelectionRange(caret, caret);
  }
}

function renderMetrics() {
  const root = document.getElementById("content");
  const previousCard = document.getElementById("requests-card");
  if (!METRICS) { root.innerHTML = '<div class="empty">加载中…</div>'; return; }
  if (METRICS.error) {
    root.innerHTML = '<div class="err">读取失败：' + esc(METRICS.error) + '</div>';
    return;
  }
  const m = METRICS.metrics || {};
  const b = METRICS.error_budget || {};
  // severity stays an English key on the wire (it is what the CSS classes and
  // any caller branch on); only the visible bracket is translated.
  const SEVERITY_LABELS = { critical: "严重", warning: "警告" };
  const alerts = (METRICS.alerts || []).map((a) =>
    `<div class="alert ${esc(a.severity)}">[${esc(SEVERITY_LABELS[a.severity] || a.severity)}] ${esc(a.message)}</div>`
  ).join("");
  const rows = (m.platforms || []).map((p) => `
    <tr><td>${esc(p.platform)}</td><td>${p.requests}</td>
    <td class="${p.success_rate >= 0.99 ? "ok" : "bad"}">${(p.success_rate * 100).toFixed(1)}%</td>
    <td>${fmtSeconds(p.p95_latency_ms)}</td>
    <td>${fmtSeconds(p.p95_ttft_ms)}</td></tr>`).join("");
  // The overview is about the built-in platforms: account files, quota and a
  // health probe.  An external route has none of those, so a card for it can
  // only say "额度需网页端查看 / 0 账号" and paint itself red for a health
  // check that never ran.  Same reason the limit board skips it -- its
  // credentials are keys in a pool, not accounts with a quota.
  const nativeProviders = (DATA.providers || []).filter(
    (provider) => provider.origin !== "runtime"
  );
  const regions = new Map();
  for (const provider of nativeProviders) {
    const key = provider.realm || "unknown";
    if (!regions.has(key)) regions.set(key, []);
    regions.get(key).push(provider);
  }
  // A unit is not a label, it is the denomination of the number next to it:
  // summing one account billed in dollars with another billed in credits
  // produces a figure denominated in nothing.  Accounts whose unit differs
  // from the first are therefore not added; the card says how many were left
  // out so the operator can open the account page instead of trusting a total.
  const quotaOf = (provider) => {
    let remaining = 0, total = 0, unit = "", accounts = 0, ready = 0;
    let mixed = 0;
    for (const account of ((provider.panel || {}).accounts || [])) {
      accounts += 1;
      if (account.status === "ready") ready += 1;
      const quota = account.quota || {};
      if (!quota.available) continue;
      const own = quota.unit || "";
      if (!unit) unit = own;
      else if (own !== unit) { mixed += 1; continue; }
      remaining += Number(quota.remaining || 0);
      total += Number(quota.total || 0);
    }
    return { remaining, total, unit, accounts, ready, mixed };
  };
  const providerCard = (provider) => {
    const q = quotaOf(provider);
    const healthy = (provider.health || {}).ok;
    const badge = healthy === false ? '<span class="tag bad">异常</span>'
      : healthy ? '<span class="tag ok">正常</span>' : '<span class="tag">未知</span>';
    // "$" is part of the denomination, not decoration: an operator reading
    // "0.94 usd" next to "0.94 credits" cannot tell the two apart at a glance.
    const mark = q.unit === "usd" ? "$" : "";
    const money = q.unit
      ? `可用 <b class="${q.remaining > 0 ? "ok" : "bad"}">${mark}${q.remaining.toFixed(2)}</b>
         <span class="sub">/ ${mark}${q.total.toFixed(2)} ${esc(q.unit)}</span>
         ${q.mixed ? `<span class="sub" title="计费单位不同，未计入合计">· 另有 ${q.mixed} 个账号单位不同</span>` : ""}`
      : '<span class="sub">额度需网页端查看</span>';
    const labels = ((provider.panel || {}).accounts || []).map((a) => a.label || a.account_id);
    const shown = labels.slice(0, 3).join("、") + (labels.length > 3 ? ` 等 ${labels.length} 个` : "");
    return `<div class="pcard">
      <div class="pcard-head">
        <span class="tag blue">${esc(REALM_LABELS[provider.realm] || provider.realm)}</span>
        <span class="pname">${esc(PLATFORM_LABELS[provider.platform] || provider.platform)}
          ${esc(REALM_LABELS[provider.realm] || provider.realm)}</span>
        ${badge}
      </div>
      <div class="pcard-body">${money}
        <span class="sub">· ${q.ready}/${q.accounts} 账号 · ${provider.model_count || 0} 模型</span>
      </div>
      ${shown ? `<div class="pcard-accounts" title="${esc(labels.join("、"))}">${esc(shown)}</div>` : ""}
    </div>`;
  };
  const regionBlocks = [...regions.entries()].map(([realm, items]) => `
    <div class="region">
      <div class="region-head">${esc(REALM_LABELS[realm] || realm)}
        <span class="sub">${items.length} 个平台</span></div>
      <div class="region-grid">${items.map(providerCard).join("")}</div>
    </div>`).join("");
  // The limit board spans platforms, so it lives here rather than on each
  // platform page: an operator comparing pools wants one list, not six clicks.
  const allLimits = [];
  for (const provider of nativeProviders) {
    for (const row of ((provider.panel || {}).limits || [])) {
      allLimits.push({
        ...row,
        platform: provider.platform,
        platform_label: PLATFORM_LABELS[provider.platform] || provider.platform,
      });
    }
  }
  const limitPlatforms = [...new Set(nativeProviders.map((p) => p.platform))];
  const shownLimits = (LIMITS_PLATFORM
    ? allLimits.filter((row) => row.platform === LIMITS_PLATFORM)
    : allLimits.slice()
  ).sort((a, b) => {
    // A known instant comes first; "unknown" is a gap, not the nearest reset.
    const knownA = (a.until || 0) > 0, knownB = (b.until || 0) > 0;
    if (knownA !== knownB) return knownA ? -1 : 1;
    return (a.until || 0) - (b.until || 0);
  });
  const limitChips = [["", "全部"]]
    .concat(limitPlatforms.map((p) => [p, PLATFORM_LABELS[p] || p]))
    .map(([key, label]) =>
      `<button class="chip${LIMITS_PLATFORM === key ? " on" : ""}"
        onclick="setLimitPlatform('${esc(key)}')">${esc(label)}</button>`).join("");
  const limitRow = (row) => `
    <tr>
      ${LIMITS_PLATFORM ? "" : `<td>${esc(row.platform_label || row.platform)}</td>`}
      <td>${esc(row.label || row.account_id || "-")}</td>
      <td>${row.model ? esc(row.model) : '<span class="hint">整个账号</span>'}</td>
      <td class="${row.kind === "daily" ? "bad" : "warn"}">${esc(row.kind_label || (row.kind === "daily" ? "额度用完（当日）" : "临时限流"))}</td>
      <td class="mono">${clockText(row.until) || "未知"}</td>
      <td class="mono">${leftText(row.until)}</td>
      <td class="hint">${esc(row.basis || (row.certain ? "上游给出" : "本地估算（上游未给恢复时间）"))}</td>
    </tr>`;
  const limitBody = shownLimits.length
    ? `<table><thead><tr>
         ${LIMITS_PLATFORM ? "" : "<th>平台</th>"}
         <th>账号</th><th>模型</th><th>类型</th><th>恢复时间</th><th>剩余</th><th>依据</th>
       </tr></thead><tbody>${shownLimits.map(limitRow).join("")}</tbody></table>`
    : `<div class="empty">${LIMITS_PLATFORM ? "该平台" : "当前"}没有账号被限额</div>`;
  root.innerHTML = `
    <div class="card">
      <div class="label">各区域概况</div>
      ${regionBlocks || '<div class="empty">没有平台</div>'}
    </div>
    <div class="card">
      <div class="label">限额公示${shownLimits.length ? `（${shownLimits.length}）` : ""}
        <span class="hint" style="margin:0">恢复时刻是撞限额时才知道的，并不固定；「上游给出」是上游明说的，「未知」是上游没写，不猜。</span>
      </div>
      <div class="chipbar">${limitChips}</div>
      ${limitBody}
    </div>
    <div class="card">
      ${m.requests ? `<div class="row">
        <div class="metric"><div class="label">请求（近 ${Math.round((m.window_seconds || 3600) / 60)} 分钟）</div>
          <div class="value">${m.requests}</div></div>
        <div class="metric"><div class="label">成功率</div>
          <div class="value ${(m.success_rate || 0) >= 0.99 ? "ok" : "bad"}">${((m.success_rate || 0) * 100).toFixed(1)}%</div></div>
        <div class="metric"><div class="label">P50 延迟</div>
          <div class="value">${m.p50_latency_ms == null ? "-" : (m.p50_latency_ms / 1000).toFixed(2) + " s"}</div></div>
        <div class="metric"><div class="label">P95 延迟</div>
          <div class="value">${m.p95_latency_ms == null ? "-" : (m.p95_latency_ms / 1000).toFixed(2) + " s"}</div></div>
        <div class="metric"><div class="label">P95 首 token</div>
          <div class="value">${m.p95_ttft_ms == null ? "-" : (m.p95_ttft_ms / 1000).toFixed(2) + " s"}</div></div>
        <div class="metric"><div class="label">429 率</div>
          <div class="value">${((m.rate_limited || 0) / m.requests * 100).toFixed(1)}%</div></div>
        <div class="metric"><div class="label">风控率</div>
          <div class="value">${((m.risk_control || 0) / m.requests * 100).toFixed(1)}%</div></div>
        <div class="metric"><div class="label">错误预算（近 ${Math.round((b.window_seconds || 0) / 86400)} 天）</div>
          <div class="value ${(b.remaining_ratio || 0) > 0.2 ? "ok" : "bad"}">${b.requests ? ((b.remaining_ratio || 0) * 100).toFixed(0) + "%" : "-"}</div></div>
      </div>` : `<div class="row">
        <div class="metric"><div class="label">错误预算（近 ${Math.round((b.window_seconds || 0) / 86400)} 天）</div>
          <div class="value ${(b.remaining_ratio || 0) > 0.2 ? "ok" : "bad"}">${b.requests ? ((b.remaining_ratio || 0) * 100).toFixed(0) + "%" : "-"}</div></div>
      </div>`}
      ${alerts || '<div class="hint">无告警</div>'}
      ${rows ? `<table><thead><tr><th>平台</th><th>请求</th><th>成功率</th><th>P95 延迟</th><th>P95 首 token</th></tr></thead><tbody>${rows}</tbody></table>`
             : `<div class="empty">近 ${Math.round((m.window_seconds || 3600) / 60)} 分钟没有请求${b.requests ? `；错误预算按近 ${Math.round((b.window_seconds || 0) / 86400)} 天统计，共 ${b.requests} 次请求` : ""}</div>`}
    </div>
    <div class="card" id="requests-card"><div class="hint">加载请求流水…</div></div>`;
  // Keep the existing table node across a metrics re-render: replacing it
  // collapses the layout for a frame, which is the flicker the operator sees.
  const keep = previousCard;
  if (keep) {
    const fresh = document.getElementById("requests-card");
    if (fresh) fresh.replaceWith(keep);
  }
  loadRequests(true);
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

function fmtNum(value) {
  return value == null ? "-" : Number(value).toLocaleString("en-US");
}

function fmtSeconds(ms) {
  return ms == null ? "-" : (Number(ms) / 1000).toFixed(2) + " s";
}

function fmtSpeed(completion, ms) {
  if (!ms || ms <= 0 || completion == null) return "-";
  return (Number(completion) / (Number(ms) / 1000)).toFixed(1) + " tok/s";
}

function fmtCredit(value) {
  return value == null ? "-" : Number(value).toFixed(2);
}

async function loadRequests(soft = false) {
  const card = document.getElementById("requests-card");
  if (!card) return;
  try {
    const response = await fetch("/api/console/requests?limit=" + ROW_LIMIT.requests);
    const data = await response.json().catch(() => ({}));
    if (!response.ok) {
      card.innerHTML = '<div class="err">读取失败：' + esc(data.detail || ("HTTP " + response.status)) + "</div>";
      return;
    }
    const rows = data.requests || [];
    REQUESTS = rows;
    const head = `<tr><th>时间（UTC+8）</th><th>平台</th><th>模型</th><th>推理强度</th>
      <th>账号</th><th>模式</th><th>结果</th><th>耗时</th><th>首字</th><th>速度</th>
      <th>输入</th><th>输出</th><th>思考</th><th>缓存</th><th>总 token</th><th>积分</th></tr>`;
    if (!rows.length) {
      card.innerHTML = `<div class="label">请求流水 ${limitPicker("requests")}</div>
        <div class="empty">还没有请求</div>`;
      return;
    }
    const body = rows.map((r, index) => {
      const extra = r.extra || {};
      const ok = (r.outcome || "") === "completed";
      // make_usage_row flattens ``extra`` into the row, so these live at the top
      // level; the nested lookup stays as a fallback for older rows.
      const upstream = r.upstream_model || extra.upstream_model || "";
      const thinking = r.thinking || extra.thinking || "";
      const who = r.account_label || extra.account_label || r.account || "-";
      // Orca never reports usage, so those rows are counted locally; showing
      // them as exact numbers would be a lie.
      const source = r.usage_source || extra.usage_source || "upstream";
      const est = source === "estimated";
      const missing = source === "none";
      // A failed turn reports no usage at all; printing "0" would invent a
      // number.  Estimated rows print the count plainly: the estimate is the
      // only number there is, and the ≈ added noise without changing a digit.
      // Channels that carry no usage at all (Cursor's BiDi stream) print
      // 「未提供」 instead of "-"/0, so the row reads as a fact, not a bug.
      const na = '<span class="sub">未提供</span>';
      const num = (value) => missing ? na : fmtNum(value);
      return `<tr class="clickable" onclick="openRequest(${index})" title="点击查看详情">
        <td class="mono">${esc(r.at_local || r.iso || "-")}</td>
        <td>${esc(r.platform || "-")}</td>
        <td>${esc(r.model || "-")}${upstream && upstream !== r.model ? '<div class="sub">' + esc(upstream) + "</div>" : ""}</td>
        <td>${thinking ? `<span class="tag">${esc(thinking)}</span>` : "-"}</td>
        <td title="${esc(who)}">${esc(who.length > 22 ? who.slice(0, 22) + "…" : who)}</td>
        <td>${r.stream ? "流式" : "非流式"}</td>
        <td>${ok ? '<span class="tag ok">成功</span>' : '<span class="tag bad">' + esc(resultLabel(r)) + "</span>"}</td>
        <td class="mono">${fmtSeconds(r.elapsed_ms)}</td>
        <td class="mono">${r.stream ? fmtSeconds(r.ttft_ms) : "-"}</td>
        <td class="mono">${missing ? na : fmtSpeed(r.completion_tokens, r.elapsed_ms)}</td>
        <td class="mono">${num(r.prompt_tokens)}</td>
        <td class="mono">${num(r.completion_tokens)}</td>
        <td class="mono">${num(r.reasoning_tokens)}</td>
        <td class="mono">${est ? "-" : num(r.cached_tokens)}</td>
        <td class="mono">${num(r.total_tokens)}</td>
        <td class="mono">${fmtCredit(r.credit)}</td>
      </tr>`;
    }).join("");
    // A poll must not rebuild the card: replacing the whole table collapses
    // the layout for a frame, which reads as a page-wide flicker and loses the
    // scroll position.  When the card already has its table, swap the rows only.
    const tbody = soft ? card.querySelector("table.wide tbody") : null;
    if (tbody) {
      tbody.innerHTML = body;
      return;
    }
    card.innerHTML = `
      <div class="label">请求流水 ${limitPicker("requests")}</div>
      <div class="table-wrap"><table class="wide"><thead>${head}</thead><tbody>${body}</tbody></table></div>
      <div class="hint">逐条来自 ledger 的 usage.jsonl，不聚合、不推断；速度 = 输出 token / 耗时。
        该平台流里不带 usage 时，token 为本地计数，缓存无法估算，显示 -。
        上游通道完全不报 token 的平台（Cursor BiDi）记为「未提供」。</div>`;
  } catch (error) {
    card.innerHTML = '<div class="err">读取失败：' + esc(String(error)) + "</div>";
  }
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

function maskKey(value) {
  const text = String(value || "");
  if (!text) return "-";
  return text.length <= 10 ? text : text.slice(0, 4) + "…" + text.slice(-4);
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

async function loadActivity() {
  const query = new URLSearchParams({
    range: ACTIVITY_FILTER.range,
    account: ACTIVITY_FILTER.account,
    task: ACTIVITY_FILTER.task,
    result: ACTIVITY_FILTER.result,
    limit: "500",
  });
  const body = document.getElementById("activity-body");
  try {
    const response = await fetch(
      "/api/console/accounts/" + encodeURIComponent(ACTIVITY_PROVIDER) +
      "/activity?" + query.toString()
    );
    const data = await response.json().catch(() => ({}));
    if (!response.ok) {
      body.innerHTML = '<div class="err">读取失败：' + esc(data.detail || ("HTTP " + response.status)) + "</div>";
      return;
    }
    ACTIVITY = data;
    renderActivity();
  } catch (error) {
    body.innerHTML = '<div class="err">读取失败：' + esc(String(error)) + "</div>";
  }
}

function renderActivity() {
  const body = document.getElementById("activity-body");
  const rows = (ACTIVITY || {}).rows || [];
  const total = (ACTIVITY || {}).total || 0;
  const accounts = [["", "全部账号"]].concat(
    activityAccounts().map((account) => [
      account.account_id,
      (account.label || account.account_id) + " · 国际版",
    ])
  );
  const table = rows.length ? `
    <div class="table-wrap"><table>
      <thead><tr><th>时间</th><th>账号</th><th>任务</th><th>结果</th><th>说明</th></tr></thead>
      <tbody>${rows.map((row) => `
        <tr>
          <td class="mono">${esc(row.at_local || "-")}</td>
          <td>${esc(row.label || row.uid)}<div class="sub">${esc(String(row.uid || "").slice(0, 8))}</div></td>
          <td>${esc(row.task_label || row.task || "-")}<div class="sub">${esc(row.trigger === "manual" ? "手动" : "定时")}</div></td>
          <td>${row.ok ? '<span class="tag ok">成功</span>' : '<span class="tag bad">失败</span>'}</td>
          <td>${esc(row.message || "-")}</td>
        </tr>`).join("")}</tbody>
    </table></div>` : '<div class="empty">这段时间没有活动记录</div>';
  body.innerHTML = `
    <div class="activity-head"><span>显示 ${rows.length}/${total} 条</span>
      <span>每天按账号各跑一次，失败也会记一行</span></div>
    <div class="activity-filters">
      ${activitySelect("range", ACTIVITY_RANGES, ACTIVITY_FILTER.range)}
      ${activitySelect("account", accounts, ACTIVITY_FILTER.account)}
      ${activitySelect("task", ACTIVITY_TASKS, ACTIVITY_FILTER.task)}
      ${activitySelect("result", ACTIVITY_RESULTS, ACTIVITY_FILTER.result)}
      <button class="btn" onclick="loadActivity()">刷新</button>
    </div>
    ${table}`;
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

async function loadUsage() {
  try {
    const response = await fetch("/api/console/usage?range=" + encodeURIComponent(USAGE_RANGE));
    const data = await response.json().catch(() => ({}));
    USAGE = response.ok ? data : { error: data.detail || ("HTTP " + response.status) };
  } catch (error) {
    USAGE = { error: String(error) };
  }
  // Deliberately does NOT touch USAGE_ACCOUNTS. The two used to share it, and
  // because this runs with whatever USAGE_RANGE is selected (default "today")
  // while the account board needs a 30-day window, visiting the usage page --
  // or the 15 s poll firing while it was open -- replaced the board's map with
  // today's, which is empty for any account that has not been used since
  // midnight. The columns then read "-" until a reload, which is the
  // "流水有时不显现" symptom.
}

async function ensureUsageAccounts(force) {
  // One map, one owner. ``force`` exists for the account board's own poll: a
  // map loaded once at startup would never show requests made since.
  const fresh = USAGE_ACCOUNTS_AT && (Date.now() - USAGE_ACCOUNTS_AT) < 60000;
  if (USAGE_ACCOUNTS_LOADED && !force && fresh) return;
  try {
    const response = await fetch("/api/console/usage?range=30d");
    if (!response.ok) throw new Error("usage " + response.status);
    const data = await response.json();
    const map = {};
    for (const row of (data.by_account || [])) map[row.account] = row;
    USAGE_ACCOUNTS = map;
    USAGE_ACCOUNTS_AT = Date.now();
    USAGE_ACCOUNTS_LOADED = true;
  } catch (error) {
    // Deliberately does NOT set USAGE_ACCOUNTS_LOADED. A failed fetch used to
    // mark the map "loaded" anyway, so the account board rendered zeros for the
    // rest of the session -- the "流水有时不显现" bug. Leaving the flag clear
    // makes the next poll retry; USAGE_ACCOUNTS_AT stays 0 so nothing is
    // treated as fresh.
    USAGE_ACCOUNTS_AT = 0;
  }
}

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

function renderUsage() {
  const root = document.getElementById("content");
  if (!USAGE) { root.innerHTML = '<div class="empty">加载中…</div>'; loadUsage().then(renderUsage); return; }
  if (USAGE.error) { root.innerHTML = '<div class="err">读取失败：' + esc(USAGE.error) + "</div>"; return; }
  const t = USAGE.totals || {};
  const cards =
    '<div class="usage-cards">' +
      '<div class="metric"><div class="label">TOKEN 消耗</div><div class="value">' + fmtCompact(t.total_tokens) +
        '</div><div class="hint">输入 ' + fmtCompact(t.prompt_tokens) + " · 输出 " + fmtCompact(t.completion_tokens) + "</div></div>" +
      '<div class="metric"><div class="label">请求数</div><div class="value">' + fmtNum(t.requests) +
        '</div><div class="hint">成功 ' + fmtNum(t.completed) + " · 失败 " + fmtNum(t.failed) + "</div></div>" +
      '<div class="metric"><div class="label">生成速度</div><div class="value">' + (t.avg_speed == null ? "-" : t.avg_speed) +
        '</div><div class="hint">tok/s 平均</div></div>' +
      '<div class="metric"><div class="label">缓存命中</div><div class="value">' + pctText(t.cache_hit_rate) +
        '</div><div class="hint">缓存 ' + fmtCompact(t.cached_tokens) + " tokens</div></div>" +
      '<div class="metric"><div class="label">消耗积分</div><div class="value">' + fmtCredit(t.credits) +
        '</div><div class="hint">思考 ' + fmtCompact(t.reasoning_tokens) + " tokens</div></div>" +
      '<div class="metric"><div class="label">请求成功率</div><div class="value ' + ((t.success_rate || 0) >= 0.99 ? "ok" : "bad") + '">' +
        pctText(t.success_rate) + '</div><div class="hint">' + fmtNum(t.requests) + " 次请求</div></div>" +
    "</div>";

  const modelRows = (USAGE.by_model || []).map((row) =>
    "<tr><td>" + esc(row.model) + (row.upstream_model && row.upstream_model !== row.model
      ? "<div class='hint'>" + esc(row.upstream_model) + "</div>" : "") + "</td>" +
    "<td>" + fmtNum(row.requests) + "</td>" +
    "<td>" + fmtCompact(row.total_tokens) + "</td>" +
    "<td>" + (row.speed == null ? "-" : row.speed + " tok/s") + "</td>" +
    "<td>" + pctText(row.cache_hit_rate) + "</td>" +
    "<td>" + fmtCredit(row.credits) + "</td></tr>").join("");

  const creditRows = (USAGE.credit_rows || []).slice(0, ROW_LIMIT.credits).map((row) =>
    "<tr><td class='mono'>" + esc(row.at) + "</td><td>" + esc(row.model) + "</td>" +
    "<td>" + esc(row.account) + "</td><td>" +
    (row.free
      ? "<span class='tag' title='限免模型，本次未扣积分'>限免</span>"
      : fmtCredit(row.credit)) + "</td>" +
    "<td class='mono'>" + fmtNum(row.total_tokens) + "</td></tr>").join("");

  const pct = USAGE.percentiles || {};
  const pctRow = (label, block) => block && block.p50 != null
    ? "<tr><td>" + label + "</td><td>" + block.avg + "</td><td>" + block.p50 +
      "</td><td>" + block.p90 + "</td><td>" + block.p99 + "</td><td>" + block.max + "</td></tr>"
    : "";
  const pctRows =
    pctRow("首字延迟 TTFT (ms)", pct.ttft) +
    pctRow("生成时长 (ms)", pct.generation) +
    pctRow("全程耗时 (ms)", pct.elapsed) +
    pctRow("生成速度 (tok/s)", pct.speed) +
    pctRow("缓存命中 (%)", pct.cache_hit);

  root.innerHTML =
    '<div class="row" style="justify-content:space-between;align-items:center;margin-bottom:14px">' +
      '<div class="row" style="gap:6px">' + usageChips() + "</div>" +
      '<div class="hint">统计截至 ' + esc(USAGE.updated_at || "-") + "</div>" +
    "</div>" + cards + quotaCard(USAGE.quota) +
    usageFold("series", esc("TOKEN 时序"),
      '<div class="hint">' + esc(USAGE.since || "") + " 起 · 共 " + fmtCompact(t.total_tokens) + " tokens / " +
      fmtNum(t.requests) + " 次请求</div>" + usageChart(USAGE.series), true) +
    usageFold("detail", esc("用量明细"),
      (modelRows
        ? '<div class="table-wrap"><table class="wide"><thead><tr><th>模型</th><th>请求</th><th>TOKEN</th>' +
          "<th>平均速度</th><th>缓存命中</th><th>消耗积分</th></tr></thead><tbody>" + modelRows + "</tbody></table></div>"
        : '<div class="empty">这个区间没有请求</div>'), true) +
    usageFold("heatmap", esc("工作热力图"),
      '<div class="hint">近一年每日请求数；颜色越深请求越多</div>' + usageHeatmap(USAGE.heatmap), false) +
    usageFold("percentile", esc("性能分位"),
      (pctRows
        ? '<div class="table-wrap"><table class="wide"><thead><tr><th>指标</th><th>平均</th><th>P50</th>' +
          "<th>P90</th><th>P99</th><th>最大</th></tr></thead><tbody>" + pctRows + "</tbody></table></div>"
        : '<div class="empty">样本不足</div>'), false) +
    usageFold("credits", "积分扣减历史 " + limitPicker("credits"),
      '<div class="hint">积分取自上游 usage.credit；套餐内的请求上游报 0，属正常，套餐余量看账号页的额度明细。标「限免」的是限免模型，请求本身仍然计入上面的请求数与 TOKEN。</div>' +
      (creditRows
        ? '<div class="table-wrap"><table class="wide"><thead><tr><th>时间</th><th>模型</th><th>账号</th>' +
          "<th>积分</th><th>TOKEN</th></tr></thead><tbody>" + creditRows + "</tbody></table></div>"
        : '<div class="empty">这个区间没有积分扣减</div>'), false);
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

function renderEgress() {
  const root = document.getElementById("content");
  if (!EGRESS) { root.innerHTML = '<div class="empty">加载中…</div>'; return; }
  if (EGRESS.error) {
    root.innerHTML = '<div class="err">读取失败：' + esc(EGRESS.error) + '</div>';
    return;
  }
  const slots = (EGRESS.egress || []).map((slot) => {
    const isNode = Boolean(slot.parent);
    return `
    <tr>
      <td class="mono">${esc(slot.id)}</td>
      <td>${isNode ? '<span class="tag blue">节点</span>' : ""}${esc(slot.label || "-")}</td>
      <td>${slot.direct ? "直连" : esc(slot.proxy || slot.local_address)}</td>
      <td>${(slot.subscription || []).length
        ? `<span class="tag">订阅 ${slot.subscription.length} 行</span>`
        : (slot.origin === "config"
          ? '<span class="tag">配置文件</span>'
          : '<span class="tag blue">控制台</span>')}</td>
      <td class="${slot.enabled ? "ok" : "bad"}">${slot.enabled ? "启用" : "停用"}</td>
      <td class="ops">${slot.editable ? `
        <button class="op" onclick="openSlot('${esc(slot.id)}')">${isNode ? "节点" : "编辑"}</button>
        <button class="op danger" onclick="deleteSlot('${esc(slot.id)}')">删除</button>`
        : '<span class="hint">改 config.toml</span>'}</td>
    </tr>`;}).join("");
  const allRows = EGRESS.accounts || [];
  const platforms = [];
  for (const row of allRows) {
    if (row.platform && platforms.indexOf(row.platform) < 0) platforms.push(row.platform);
  }
  platforms.sort();
  if (EGRESS_PLATFORM && platforms.indexOf(EGRESS_PLATFORM) < 0) EGRESS_PLATFORM = "";
  const shownRows = EGRESS_PLATFORM
    ? allRows.filter((row) => row.platform === EGRESS_PLATFORM)
    : allRows;
  const platformChips = [["", "全部"]]
    .concat(platforms.map((p) => [p, PLATFORM_LABELS[p] || p]))
    .map(([key, label]) =>
      `<button class="chip${EGRESS_PLATFORM === key ? " on" : ""}"
        onclick="setEgressPlatform('${esc(key)}')">${esc(label)}</button>`).join("");
  const rows = shownRows.map((row) => {
    const bound = row.egress_id === "direct" ? "" : row.egress_id;
    return `
    <tr>
      ${EGRESS_PLATFORM ? "" : `<td>${esc(PLATFORM_LABELS[row.platform] || row.platform)}</td>`}
      <td>${esc(row.account)}</td>
      <td>${row.egress_id === "inline"
        ? '<span class="hint">账号文件里的内联代理</span>'
        : `<select class="egress-select" data-provider="${esc(row.provider_id)}"
             data-account="${esc(row.account)}" onchange="setAccountEgress(this)">
             ${egressSlotOptions(bound)}
           </select>`}</td>
      <td>${esc(row.proxy || row.local_address || "直连")}</td>
      <td>${esc(row.ip || (EGRESS.probed ? "-" : "未探测"))}</td>
      <td class="${row.ok && !row.probe_error ? "ok" : "bad"}">
        ${row.ok ? (row.probe_error ? esc(row.probe_error) : (row.enabled ? "正常" : "停用")) : esc(row.error)}
      </td>
    </tr>`;
  }).join("");
  const extKeyRows = (EGRESS.external_keys || []).map((row) => `
    <tr>
      <td class="mono">${esc(row.provider_id)}</td>
      <td class="mono">${esc(row.key || "-")}</td>
      <td>
        <select class="egress-select" data-provider="${esc(row.provider_id)}"
          data-index="${row.key_index}" onchange="setExternalKeyEgress(this)">
          ${egressSlotOptions(row.egress_id === "direct" ? "" : row.egress_id)}
        </select>
      </td>
      <td>${esc(row.proxy || row.local_address || "直连")}</td>
      <td>${esc(row.ip || (EGRESS.probed ? "-" : "未探测"))}</td>
      <td class="${row.error ? "bad" : "ok"}">${esc(row.error || (row.enabled ? "正常" : "停用"))}</td>
    </tr>`).join("");

  const sections = [];
  sections.push(`
    <div class="card">
      <div class="label">出口槽
        <button class="op" onclick="addSlot()">添加</button>
        <button class="op" onclick="probeEgress()">探测出口 IP</button></div>
      ${
  slots ? `<table><thead><tr><th>出口槽</th><th>备注</th><th>代理 / 源地址</th><th>来源</th><th>状态</th><th></th></tr></thead><tbody>${slots}</tbody></table>`
        : '<div class="empty">还没有出口槽，全部账号直连</div>'}
    </div>`);
  sections.push(`
    <div class="card">
      <div class="label">账号出口${shownRows.length ? `（${shownRows.length}）` : ""}</div>
      <div class="chipbar">${platformChips}</div>
      ${rows ? `<table><thead><tr>${EGRESS_PLATFORM ? "" : "<th>平台</th>"}<th>账号</th>
        <th>出口槽</th><th>实际代理</th><th>出口 IP</th><th>状态</th></tr></thead>
        <tbody>${rows}</tbody></table>`
             : '<div class="empty">该平台没有原生账号</div>'}
      <div class="hint">出口槽下拉即时保存到该账号的状态文件，重启后保持。
        改槽的代理时不用重新绑定：账号认的是槽 id，槽的地址变了它自然跟着变。</div>
    </div>`);
  if (EGRESS.external_keys && EGRESS.external_keys.length) {
    sections.push(`
      <div class="card">
        <div class="label">外接密钥出口<span class="tag">${EGRESS.external_keys.length} 把 key</span></div>
        <table><thead><tr><th>线路</th><th>密钥</th><th>出口</th><th>实际代理</th><th>出口 IP</th><th>状态</th></tr></thead>
          <tbody>${extKeyRows}</tbody></table>
        <div class="hint">逐 key 出口绑定（同一个平台多把 key 可以走不同的出口，避免同 IP 连坐）。保留原来的「探测代理」只在获取模型列表时用。</div>
      </div>`);
  }
  root.innerHTML = `
    <div class="card">
      <div class="row">
        <div class="metric"><div class="label">出口槽</div>
          <div class="value">${(EGRESS.egress || []).length}</div></div>
        <div class="metric"><div class="label">账号</div>
          <div class="value">${allRows.length}</div></div>
        <div class="metric"><div class="label">外接密钥</div>
          <div class="value">${(EGRESS.external_keys || []).length}</div></div>
        <div class="metric"><div class="label">探测</div>
          <div class="value">${EGRESS.probed ? "已执行" : "未执行"}</div></div>
      </div>
      <div class="hint">默认全部直连（宿主地址），这是正常状态。需要隔离时，在下面加一个出口槽，
        再把账号和密钥指过去；对话、续期、签到都从该槽出去。声明了不存在或已停用的槽会直接报错，不会退回直连。</div>
    </div>
    ${sections.join("")}`;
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

async function loadSettings() {
  try {
    const response = await fetch("/api/console/settings");
    const data = await response.json().catch(() => ({}));
    SETTINGS = response.ok ? data : { error: data.detail || ("HTTP " + response.status) };
  } catch (error) {
    SETTINGS = { error: String(error) };
  }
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

async function loadMemoryState(platform) {
  const root = document.getElementById("memory-paths");
  if (platform) MEMORY_PLATFORM = platform;
  try {
    const response = await fetch(
      "/api/console/memory?platform=" + encodeURIComponent(MEMORY_PLATFORM)
    );
    if (!response.ok) throw new Error(response.status);
    MEMORY_STATE = await response.json();
    renderMemoryPaths();
  } catch (error) {
    if (root) root.innerHTML = '<div class="err">读取失败：' + esc(error) + "</div>";
  }
}

function renderMemoryPaths() {
  const root = document.getElementById("memory-paths");
  if (!root || !MEMORY_STATE) return;
  const limit = MEMORY_STATE.archive_chars || 20000;
  const layouts = MEMORY_STATE.layouts || [];
  const off = MEMORY_STATE.no_memory || [];

  // One section per client, because the paths are the *client's* convention.
  // A single shared table was the bug: it showed WorkBuddy's files and
  // silently implied every other client was told the same thing.
  const sections = layouts.map(function (item) {
    const paths = item.paths || {};
    const resolved = item.resolved || {};
    const exists = item.exists || {};
    const big = item.oversized || {};
    const daily = item.daily;
    const rows = daily
      ? [
          ["1. 系统级记忆", "system"],
          ["2. 当天记忆", "today"],
          ["3. 项目记忆", "project"],
        ]
      : [
          ["1. 系统级记忆", "system"],
          ["2. 项目记忆", "project"],
        ];
    return '<div style="margin-top:14px">' +
      '<div><b>' + esc(item.label || item.platform) + "</b> " +
      '<span class="tag ok">发</span>' +
      (daily ? "" : ' <span class="tag">无独立当天文件</span>') +
      (item.writable
        ? ' <span class="tag ok">可写回</span>'
        : ' <span class="tag">无记忆文件</span>') +
      "</div>" +
      // Relative path only: the absolute one is the *gateway's* disk, which
      // says nothing about where the client resolves it, and printing it made
      // the panel look like it had hard-coded this machine's home directory.
      (item.writable
        ? '<div class="hint mono" style="margin-top:2px;opacity:.8">写回 ' +
          esc(paths.system || "") +
          (item.target_bytes
            ? "（本机当前 " + Number(item.target_bytes).toLocaleString() + " 字节）"
            : "") + "</div>"
        : "") +
      '<div class="hint" style="margin-top:2px;opacity:.75">依据：' +
      esc(item.basis || "") + "</div>" +
      '<table style="margin-top:6px">' +
      rows.map(function (row) {
        const label = row[0], key = row[1];
        const path = paths[key] || "";
        const real = resolved[key] || "";
        const there = !!exists[key];
        // Only the project memory carries an archive button: the system file
        // belongs to the client and the daily log ages out by itself.
        const canArchive = key === "project" && there;
        return '<tr><th style="width:180px">' + esc(label) + "</th><td>" +
          '<span class="mono">' + esc(path) + "</span> " +
          '<span class="tag ' + (there ? "ok" : "") + '">' +
          (there ? "存在" : "未创建") + "</span>" +
          (big[key]
            ? ' <span class="tag bad">过大，会被截断</span>'
            : "") +
          (canArchive
            ? ' <button class="op" onclick="archiveMemory(\'project\',\'' +
              esc(item.platform) + '\')">归档</button>'
            : "") +
          (real && real !== path
            ? '<div class="hint mono" style="margin-top:2px;opacity:.7">→ ' +
              esc(real) + "</div>"
            : "") +
          "</td></tr>";
      }).join("") +
      "</table></div>";
  }).join("");

  root.innerHTML =
    sections +
    (off.length
      ? '<div style="margin-top:14px"><b>不发</b> ' +
        off.map(function (item) {
          return '<span class="tag" title="' + esc(item.reason) + '">' +
            esc(item.label || item.platform) + "</span>";
        }).join(" ") +
        '<div class="hint" style="margin-top:4px">' +
        off.map(function (item) {
          return esc(item.label || item.platform) + "：" + esc(item.reason || "未记录原因");
        }).join("；") + "</div></div>"
      : "") +
    '<div class="hint" style="margin-top:10px">发给模型的只有相对路径（' +
    "会话工作目录 / 项目根目录下），模型在客户端本机解析；上表灰字是网关本机解析出的实际位置，仅用于判断文件是否存在。" +
    "路径来自各客户端自己的约定，不是网关编的：换客户端就换一套路径。</div>" +
    '<div class="hint" style="margin-top:6px">超过 ' + esc(String(limit)) +
    " 字符的系统级 / 项目级记忆会被客户端截断，尾部悄悄丢失。归档＝原样另存一份并生成 <span class=\"mono\">" +
    "INDEX.md</span> 指向它，原文件不删不改。当天记忆按天淘汰，不归档。</div>" +
    renderFallbackHint();
  renderMemoryWriter();
}

function renderFallbackHint() {
  const fb = MEMORY_STATE && MEMORY_STATE.fallback;
  if (!fb) return "";
  const real = (MEMORY_STATE.fallback_resolved || {}).project || "";
  return '<div class="hint" style="margin-top:6px">上面这些都找不到时，模型会退到网关目录下的 <span class="mono">' +
    esc(fb.project || "") + "</span> 新建" +
    (real ? '（网关本机：<span class="mono">' + esc(real) + "</span>）" : "") +
    "。</div>";
}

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

function renderMemoryWriter() {
  const root = document.getElementById("memory-write");
  if (!root) return;
  const writable = ((MEMORY_STATE && MEMORY_STATE.layouts) || [])
    .filter(function (item) { return item.writable; });
  if (!writable.length) {
    root.innerHTML = "";
    return;
  }
  const current = MEMORY_STATE.client_block || "";
  // The option shows the platform's own relative path, matching the table
  // above it.  It used to print the resolved absolute path, which is the
  // gateway's disk and reads like a hard-coded machine path.
  const options = writable.map(function (item) {
    const rel = ((item.paths || {}).system) || "";
    return '<option value="' + esc(item.platform) + '"' +
      (item.platform === MEMORY_PLATFORM ? " selected" : "") + ">" +
      esc(item.label || item.platform) +
      (rel ? " — " + esc(rel) : "") + "</option>";
  }).join("");
  root.innerHTML =
    '<div class="inj-head" style="margin-bottom:6px"><b>写回客户端记忆</b>' +
    '<span class="sub">选平台再写：每个客户端一个文件、一种格式，写前自动备份</span></div>' +
    '<div style="display:flex;gap:8px;align-items:center;margin-bottom:8px">' +
    '<select class="mono" id="memory-platform" onchange="loadMemoryState(this.value)" ' +
    'style="flex:1;padding:6px 8px">' + options + "</select></div>" +
    (current
      ? '<div class="hint" style="margin-bottom:6px">当前内容：</div>' +
        '<pre class="mono" style="max-height:120px;overflow:auto;background:#fbfbfd;' +
        'border:1px solid var(--line);border-radius:10px;padding:10px;margin:0 0 8px;' +
        'white-space:pre-wrap">' + esc(current) + "</pre>"
      : "") +
    '<textarea class="inj-area" id="memory-text" rows="4" ' +
    'placeholder="一行一条，例如：- 05:40 修好 X；验证 Y"></textarea>' +
    '<div style="display:flex;gap:8px;align-items:center;margin-top:8px">' +
    '<button class="op" onclick="writeMemory(\'append\')">追加</button>' +
    '<button class="op" onclick="writeMemory(\'replace\')">覆盖</button>' +
    '<span class="hint">Markdown 文件只改「记忆（网关维护）」小节，其余内容不动</span></div>';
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

function renderSettings() {
  const root = document.getElementById("content");
  if (!SETTINGS) { root.innerHTML = '<div class="empty">加载中…</div>'; return; }
  if (SETTINGS.error) {
    root.innerHTML = '<div class="err">读取失败：' + esc(SETTINGS.error) + '</div>';
    return;
  }
  const server = SETTINGS.server || {};
  const security = SETTINGS.security || {};
  const base = "http://" + (server.host || "127.0.0.1") + ":" + (server.port || 8800);
  const keys = SETTINGS.keys || [];
  const firstProvider = (SETTINGS.providers || [])[0] || {};
  const sampleModel = firstProvider.platform ? firstProvider.platform + "/<模型名>" : "<平台>/<模型名>";

  const keyRows = keys.map((k) => `
    <tr>
      <td>${esc(k.label || "-")}</td>
      <td class="mono">${esc(k.masked)}</td>
      <td class="mono">${esc(new Date((k.created_at || 0) * 1000).toLocaleString("zh-CN", { hour12: false }))}</td>
      <td><button class="op danger" onclick="revokeKey('${esc(k.id)}')">删除</button></td>
    </tr>`).join("");

  // Group navigation: one chip per functional area, "全部" shows every card.
  // Cards carry a data-group; the chip row toggles which groups render.  A
  // settings page that only scrolls invites "which of these thirty switches
  // did I touch" -- grouping is the fix, not more vertical whitespace.
  const runtime = SETTINGS.runtime || {};
  const settingsGroups = [
    ["", "全部"],
    ["platform", "平台开关"],
    ["access", "访问与密钥"],
    ["gateway", "网关接入"],
    ["context", "上下文与工具"],
    ["activity", "活跃与模型"],
    ["websettings", "WorkBuddy 微调"],
    ["inject", "注入与记忆"],
    ["behavior", "行为规则"],
    ["limits", "额度保护"],
    ["server", "运行参数"],
  ];
  const groupChips = settingsGroups.map(([key, label]) =>
    `<button class="chip${SETTINGS_GROUP === key ? " on" : ""}"
      onclick="SETTINGS_GROUP='${key}';renderSettings()">${esc(label)}</button>`
  ).join("");
  const groupStart = (group, extra = "") =>
    `<div class="card sett-group" data-group="${group}"${extra} style="${SETTINGS_GROUP && SETTINGS_GROUP !== group ? "display:none" : ""}">`;

  root.innerHTML = `
    <div class="card">
      <div class="chipbar">${groupChips}</div>
      <div class="hint">按功能分组浏览设置；切走不丢已改的值。</div>
    </div>
    ${groupStart("platform")}
      <div class="label">平台开关
        <span class="tag">关闭 = 网关里没有这个平台</span></div>
      <div class="platform-split">
        ${platformSwitchTable("native", "原生平台")}
        ${platformSwitchTable("external", "外接平台")}
      </div>
      <div class="hint">
        关闭一个平台后：该平台所有模型从 <code>/v1/models</code> 消失、指向它的请求解析失败、
        续期 / 签到 / 额度轮询 / 自动活跃全部停止 —— 等同于网关里没有这个平台。
        即时生效，存在 <code>data/runtime_settings.json</code>，重启后保持。
        控制台仍然列出已关闭的平台，否则就没地方再打开它。
      </div>
    </div>

    ${groupStart("access")}
      <div class="label">网关密钥
        <button class="op" onclick="createKey()">生成新密钥</button></div>
      ${keys.length ? `<table><thead><tr><th>备注</th><th>密钥</th><th>创建时间</th><th></th></tr></thead>
        <tbody>${keyRows}</tbody></table>` : '<div class="empty">还没有生成过密钥</div>'}
      <div class="hint">
        生成的密钥存在 <code>data/api_keys.json</code>，与 <code>config.toml</code> 里的
        <code>api_keys</code> 并列生效（配置里的优先）。明文只在生成时显示一次，之后只显示掩码。
      </div>
    </div>

    ${groupStart("access")}
      <div class="label">访问控制</div>
      <table>
        <tr><th style="width:220px">强制 API Key</th>
            <td>${security.require_api_key ? '<span class="tag ok">已开启</span>' : '<span class="tag bad">已关闭</span>'}
                <span class="sub">（config.toml 的 security.require_api_key）</span></td></tr>
        <tr><th>配置里的密钥</th><td>${security.config_key_count || 0} 个</td></tr>
        <tr><th>IP 白名单</th><td class="mono">${esc((security.allowed_ips || []).join("  ")) || "-"}</td></tr>
      </table>
      <div class="hint">白名单与强制开关在 <code>config.toml</code> 的 <code>[security]</code> 段，改完重启网关生效；控制台只读展示，避免运行时改配置把服务改坏。</div>
    </div>

    ${groupStart("gateway")}
      <div class="label">配置示例</div>
      <div class="hint" style="margin-top:0">Base URL：<code>${esc(base)}/v1</code> · API Key：填上面生成的任一密钥</div>
      <div class="hint">curl</div>
      <pre class="code" onclick="copyText(this.innerText)">curl ${esc(base)}/v1/chat/completions   -H "Authorization: Bearer &lt;你的密钥&gt;"   -H "Content-Type: application/json"   -d '{"model":"${esc(sampleModel)}","messages":[{"role":"user","content":"你好"}]}'</pre>
      <div class="hint">OpenAI SDK（Python）</div>
      <pre class="code" onclick="copyText(this.innerText)">from openai import OpenAI
client = OpenAI(base_url="${esc(base)}/v1", api_key="&lt;你的密钥&gt;")
client.chat.completions.create(model="${esc(sampleModel)}",
                               messages=[{"role": "user", "content": "你好"}])</pre>
      <div class="hint">Claude Code / Anthropic SDK</div>
      <pre class="code" onclick="copyText(this.innerText)">export ANTHROPIC_BASE_URL=${esc(base)}
export ANTHROPIC_AUTH_TOKEN=&lt;你的密钥&gt;</pre>
      <div class="hint">模型名支持 <code>平台/模型</code>（如 <code>${esc(sampleModel)}</code>）、<code>平台:区域:模型</code>，以及裸名。点代码块可复制。</div>
    </div>

    ${groupStart("gateway")}
      <div class="label">请求处理开关</div>
      <table>
        <tr>
          <th style="width:220px">仅允许流式请求</th>
          <td>
            <button class="btn" onclick="setRequireStream(${(SETTINGS.runtime || {}).require_stream ? "false" : "true"})">
              ${(SETTINGS.runtime || {}).require_stream ? "关闭" : "开启"}
            </button>
            <span class="tag ${(SETTINGS.runtime || {}).require_stream ? "ok" : ""}">
              ${(SETTINGS.runtime || {}).require_stream ? "已开启" : "已关闭"}</span>
          </td>
        </tr>
        <tr>
          <th>联网搜索预检索</th>
          <td>
            <button class="btn" onclick="setSearchPrefetch(${(SETTINGS.runtime || {}).search_prefetch_enabled ? "false" : "true"})">
              ${(SETTINGS.runtime || {}).search_prefetch_enabled ? "关闭" : "开启"}
            </button>
            <span class="tag ${(SETTINGS.runtime || {}).search_prefetch_enabled ? "ok" : ""}">
              ${(SETTINGS.runtime || {}).search_prefetch_enabled ? "已开启" : "已关闭"}</span>
            <div class="hint">开启后，含时效词的问题（今天/最新/股价/天气/谁是…）会先联网检索，
              把结果附在用户消息后交给模型。客户端无需自带搜索，也不要求模型会调工具。
              每命中一次消耗一次 Tavily 额度。</div>
          </td>
        </tr>
      </table>
      <div class="hint">
        开启后，<code>stream</code> 不为 true 的请求直接返回 400（<code>stream_required</code>）。
        上游都是长连接流式响应，服务端缓冲成非流式容易让客户端超时。开关即时生效，
        存在 <code>data/runtime_settings.json</code>，重启后保持。
      </div>
    </div>

    ${groupStart("context")}
      <div class="label">上下文与工具输出</div>
      <table>
        <tr>
          <th>上下文压缩</th>
          <td>
            <button class="btn" onclick="setContextCompress(${(SETTINGS.runtime || {}).context_compress_enabled ? "false" : "true"})">
              ${(SETTINGS.runtime || {}).context_compress_enabled ? "关闭" : "开启"}
            </button>
            <span class="tag ${(SETTINGS.runtime || {}).context_compress_enabled ? "ok" : ""}">
              ${(SETTINGS.runtime || {}).context_compress_enabled ? "已开启" : "已关闭"}</span>
            ${scopeTag("compress")}
            <span class="hint">所有原生平台通用（Orca / Trae / Qoder 及后续接入）</span>
          </td>
        </tr>
        <tr>
          <th>压缩方式</th>
          <td>
            <button class="btn" onclick="setCompressMode('summary')"
              ${(SETTINGS.runtime || {}).context_compress_mode !== "truncate" ? "disabled" : ""}>
              生成摘要
            </button>
            <button class="btn" onclick="setCompressMode('truncate')"
              ${(SETTINGS.runtime || {}).context_compress_mode === "truncate" ? "disabled" : ""}>
              逐条截断
            </button>
            <span class="tag ok">
              当前：${(SETTINGS.runtime || {}).context_compress_mode === "truncate" ? "逐条截断" : "生成摘要"}</span>
            <div class="hint">
              <b>生成摘要</b>：调一次模型，把旧历史换成八段式交接单
              （目标 / 约束与偏好 / 已完成 / 当前状态 / 阻塞项 / 关键决策 / 待处理请求 / 核心上下文），
              最近 8 轮逐字保留。这是 MiniMax、Kiro、ZCode 官方客户端的做法，
              能保住决策和约束，代价是多花一次摘要请求。
              <b>逐条截断</b>：把每条旧消息切到固定字符数再加标记，不调模型、省额度，
              但中间语义直接丢。仅作明确的手动选择——摘要失败时不会降级成截断，
              而是原样发送不压缩。
            </div>
          </td>
        </tr>
        <tr>
          <th>触发阈值</th>
          <td>
            <input class="input" style="width:80px" type="number" min="1" max="99"
              value="${(SETTINGS.runtime || {}).context_compress_trigger_percent ?? 70}"
              onchange="setCompressNum('context_compress_trigger_percent', this.value)">
            <span class="hint" style="margin-left:8px">% 上下文窗口</span>
            <div class="hint">
              输入估算达到模型窗口的这个百分比才动历史，与官方客户端一致（默认 70%）。
              关闭时网关完全不碰历史：客户端和模型自己会压缩，网关只负责转发。
            </div>
          </td>
        </tr>
        <tr>
          <th>工具输出归档</th>
          <td>
            <button class="btn" onclick="setToolOutputArchive(${(SETTINGS.runtime || {}).tool_output_archive_enabled ? "false" : "true"})">
              ${(SETTINGS.runtime || {}).tool_output_archive_enabled ? "关闭" : "开启"}
            </button>
            <span class="tag ${(SETTINGS.runtime || {}).tool_output_archive_enabled ? "ok" : ""}">
              ${(SETTINGS.runtime || {}).tool_output_archive_enabled ? "已开启" : "已关闭"}</span>
            <span class="hint">官方两级压缩的第一级</span>
            <div class="hint">
              历史工具输出累计超过 <b>256 KiB</b> 时，把更早的输出转存到
              <code>data/tool_archive/</code> 下的本地文件，原位只留一行路径回执。
              <b>不调模型、零失真</b> —— 内容一个字都没丢，模型需要时按路径读回。
              最近 5 条工具结果与全部报错结果永远保留在上下文里。
              按内容 SHA-256 寻址，同一份输出出现多次只存一份；保留 7 天，下次写入时顺带清理。
              与下面的「工具输出压缩」是两个独立开关：这一级只搬运不丢弃，可以放心开着。
            </div>
          </td>
        </tr>
        <tr>
          <th>工具输出压缩</th>
          <td>
            <button class="btn" onclick="setToolOutputCompress(${(SETTINGS.runtime || {}).tool_output_compress_enabled ? "false" : "true"})">
              ${(SETTINGS.runtime || {}).tool_output_compress_enabled ? "关闭" : "开启"}
            </button>
            <span class="tag ${(SETTINGS.runtime || {}).tool_output_compress_enabled ? "ok" : ""}">
              ${(SETTINGS.runtime || {}).tool_output_compress_enabled ? "已开启" : "已关闭"}</span>
            <span class="hint">与上面的上下文压缩、归档互相独立</span>
            <div class="hint">
              按内容形状压缩单条工具结果：<code>ls -l</code> 收成文件清单加后缀汇总，
              <code>grep</code> 按文件归组且每文件最多 8 条，超长路径列表留头尾。
              不看总长度，所以会话远没到阈值时也会生效。
              三条安全线：<b>错误结果原样保留</b>（堆栈就是信息）、压缩后为空或变长则回退原文、
              过小或超大跳过。build 日志 / git diff / git log / git status / 目录树一律不动。
            </div>
          </td>
        </tr>
        <tr>
          <th>历史图片保留轮次</th>
          <td>
            <input class="input" style="width:80px" type="number" min="0" max="99"
              value="${(SETTINGS.runtime || {}).image_retain_rounds ?? 2}"
              onchange="setRetainRounds(this.value)">
            <span class="hint" style="margin-left:8px">个用户轮次（0 = 不裁剪）</span>
            <div class="hint">
              只保留最近 N 个用户轮次里的图片，更早的换成一行占位文字（默认 2，与官方客户端一致）。
              同一张图在窗口内最多留 3 份，避免 agent 反复读同一个文件把历史撑大。
              填 0 表示网关完全不碰图片历史。
            </div>
          </td>
        </tr>
        <tr>
          <th>零动作回合续写</th>
          <td>
            <input class="input" style="width:80px" type="number" min="0" max="3"
              value="${(SETTINGS.runtime || {}).commit_guard_continuations ?? 1}"
              onchange="setCommitGuardContinuations(this.value)">
            <span class="hint" style="margin-left:8px">次（0 = 关闭）</span>
            <div class="hint">
              模型把计划说完（「现在去做」/"I'll continue..."）却<b>没发任何工具调用</b>就结束回合时，
              网关自动带一条「立即执行」指令续写，最多 N 次（默认 1）。治 1214 快照的规划空转：
              不加护栏时空转一回合计费方要重放整个上下文（实测一天 1.2 亿输入 token）。
              判定保守：有工具调用、纯报告（「已完成…」）或等你确认（"Shall I..."）的回合不触发。
              每次触发在日志留 <code>commit guard:</code> 一行。
            </div>
          </td>
        </tr>
        <tr>
          <th>工具名大小写</th>
          <td>
            <button class="btn" onclick="setToolsNameCase(${(SETTINGS.runtime || {}).tools_name_case === 'lower' ? 'client' : 'lower'})">
              ${(SETTINGS.runtime || {}).tools_name_case === 'lower' ? '切换为跟随客户端' : '切换为强制小写'}
            </button>
            <span class="tag ${(SETTINGS.runtime || {}).tools_name_case === 'lower' ? 'ok' : ''}">
              当前：${(SETTINGS.runtime || {}).tools_name_case === 'lower' ? '强制小写' : '跟随客户端'}</span>
            ${scopeTag("toolsCase")}
            <span class="hint">客户端声明 Bash 却按 bash 执行时（报 unknown tool "Bash"）切到强制小写</span>
          </td>
        </tr>
      </table>
    </div>

    ${groupStart("activity")}
      <div class="label">自动活跃</div>
      <table>
        <tr>
          <th>自动网页活跃</th>
          <td>
            <button class="btn" onclick="setDailyActivityEnabled(${(SETTINGS.runtime || {}).daily_activity_enabled ? 'false' : 'true'})">
              ${(SETTINGS.runtime || {}).daily_activity_enabled ? '关闭自动活跃' : '开启自动活跃'}
            </button>
            <span class="tag ${(SETTINGS.runtime || {}).daily_activity_enabled ? 'ok' : ''}">
              当前：${(SETTINGS.runtime || {}).daily_activity_enabled ? '已开启' : '已关闭'}</span>
            <input class="input" style="width:80px;margin-left:10px" type="number" min="0" max="23"
              value="${(SETTINGS.runtime || {}).daily_activity_hour ?? 9}"
              onchange="setDailyActivityHour(this.value)">
            <span class="hint">每天该小时之后自动跑一次（每账号每天一次，会消耗少量额度）</span>
          </td>
        </tr>
      </table>
    </div>

    ${groupStart("websettings")}
      <div class="label">WorkBuddy 微调</div>
      <table>
        <tr>
          <th>WorkBuddy 每日活跃模型</th>
          <td>
            <select class="input" style="width:260px" onchange="setDailyActivityModel(this.value)">
              <option value="">默认（deepseek-v4.1-flash）</option>
              ${dailyActivityModelOptions()}
            </select>
            <span class="hint">国际版每日活跃用哪个模型跑；留空用内置的轻量默认值</span>
          </td>
        </tr>
        <tr>
          <th>WorkBuddy 测试默认模型</th>
          <td>
            <select class="input" style="width:260px" onchange="setWorkbuddyTestModel(this.value)">
              <option value="">默认（模型目录第一个）</option>
              ${workbuddyTestModelOptions()}
            </select>
            <span class="hint">点账号行的「测试」或「一键测试」时，workbuddy 账号用哪个模型出词；留空用适配器自挑的模型目录第一个</span>
          </td>
        </tr>
      </table>
    </div>

    ${groupStart("behavior")}
      <div class="label">行为规则</div>
      <table>
        <tr>
          <th style="width:220px">注入规则</th>
          <td>
            <button class="btn" onclick="setAgentRules(${(SETTINGS.runtime || {}).agent_rules_enabled ? "false" : "true"})">
              ${(SETTINGS.runtime || {}).agent_rules_enabled ? "关闭" : "开启"}
            </button>
            <span class="tag ${(SETTINGS.runtime || {}).agent_rules_enabled ? "ok" : ""}">
              ${(SETTINGS.runtime || {}).agent_rules_enabled ? "已开启" : "已关闭"}</span>
            ${scopeTag("agentRules")}
            <span class="hint">把提炼后的编码 agent 行为规则并入 system prompt（27 条）</span>
          </td>
        </tr>
        <tr>
          <th>生效平台</th>
          <td>
            <div class="chipbar">${agentRulePlatformChips()}</div>
            <span class="hint">不选 = 全部平台。规则并入现有 system 文本最前面，不额外增加 system 消息</span>
          </td>
        </tr>
      </table>
      <div class="hint">
        规则来自 Claude Code 的「工具使用 / 谨慎执行 / 任务推进」三段，已去掉平台专有名词，
        每条都能追回原文。开启后即时生效，存在 <code>data/runtime_settings.json</code>。
      </div>
    </div>

<div class="card" id="inject-card" data-group="inject"${SETTINGS_GROUP && SETTINGS_GROUP !== "inject" ? ' style="display:none"' : ""}>
      <div class="label">提示词注入
        <span class="tag">data/injection.json</span></div>
      <div id="inject-root"><div class="empty">加载中…</div></div>
    </div>

    <div class="card" id="memory-card" data-group="inject"${SETTINGS_GROUP && SETTINGS_GROUP !== "inject" ? ' style="display:none"' : ""}>
      <div class="label">记忆维护
        <span class="tag">写入 system 末尾</span></div>
      <table>
        <tr>
          <th style="width:220px">注入记忆指令</th>
          <td>
            <button class="btn" onclick="setMemoryPrompt(${(SETTINGS.runtime || {}).memory_prompt_enabled ? "false" : "true"})">
              ${(SETTINGS.runtime || {}).memory_prompt_enabled ? "关闭" : "开启"}
            </button>
            <span class="tag ${(SETTINGS.runtime || {}).memory_prompt_enabled ? "ok" : ""}">
              ${(SETTINGS.runtime || {}).memory_prompt_enabled ? "已开启" : "已关闭"}</span>
            ${scopeTag("memory")}
            <span class="hint">告诉模型去读三个记忆文件，并在本轮有改动时记录</span>
          </td>
        </tr>
        <tr>
          <th>生效平台</th>
          <td>
            <div class="chipbar">${memoryPlatformChips()}</div>
            <span class="hint">不选 = 全部<b>有记忆系统</b>的平台。Cursor / Kiro / OrcaTerm
              没有记忆子系统，不会收到这段指令</span>
          </td>
        </tr>
      </table>
      <div id="memory-paths"><div class="empty">加载中…</div></div>
      <div id="memory-write" style="margin-top:14px"></div>
      <div class="hint">
        指令放在 system prompt 的<b>最末尾</b>（suffix 槽），因为它是「做完之后该干什么」的规矩，
        而客户端自带的提示词通篇在讲「做之前该干什么」，放前面会被盖过。
        块本身每次请求现生成：三个路径里的项目根逐请求不同。
      </div>
    </div>

    ${groupStart("server")}
      <div class="label">运行参数</div>
      <table>
        <tr><th style="width:220px">监听</th><td class="mono">${esc(server.host)}:${server.port}</td></tr>
        <tr><th>日志级别</th><td>${esc(server.log_level)}</td></tr>
        <tr><th>Mock 上游</th><td>${server.mock_upstream ? "开启" : "关闭"}</td></tr>
        <tr><th>上游空闲超时</th><td>${server.upstream_idle_timeout_seconds} s</td></tr>
      </table>
      <div class="hint">这些在 <code>config.toml</code> 的 <code>[server]</code> 段，重启生效。</div>
    </div>

    ${accountLimitsCard()}`;
  // The injection card fetches its own state and paints into its own subtree.
  // It cannot be part of the template above: renderSettings() is rebuilt by the
  // 15 s poll, and anything the operator has typed into a textarea would be
  // wiped mid-edit.
  mountInjection();
  loadMemoryState();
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

async function loadInjection() {
  try {
    const response = await fetch("/api/console/injection");
    const data = await response.json().catch(() => ({}));
    if (!response.ok) {
      INJECT = { error: data.detail || ("HTTP " + response.status) };
      return;
    }
    INJECT = data;
    INJECT_DRAFT = (data.blocks || []).map((block) => ({ ...block }));
  } catch (error) {
    INJECT = { error: String(error) };
  }
}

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

function renderInjection() {
  const root = document.getElementById("inject-root");
  if (!root) return;
  if (INJECT.error) {
    root.innerHTML = '<div class="err">读取失败：' + esc(INJECT.error) + '</div>';
    return;
  }
  const limits = INJECT.limits || {};
  root.innerHTML = `
    <div class="inj-tools">
      <button class="op" onclick="injectAdd()">新增块</button>
      <button class="op" onclick="injectAddExample()">从示例新增</button>
      <span class="grow"></span>
      <select class="inj-select" onchange="injectSetPlatform(this.value)">
        ${injectPlatformOptions()}
      </select>
      <select class="inj-select" onchange="injectSetKey(this.value)">
        ${injectKeyOptions()}
      </select>
      <button class="btn" onclick="injectSave()" ${INJECT_SAVING ? "disabled" : ""}>
        ${INJECT_SAVING ? "保存中…" : "保存"}</button>
    </div>
    <div class="inj-split">
      <div class="inj-pane" id="inject-out">
        <div class="inj-head"><b>成品</b>
          <span class="sub">上游模型实际读到的顺序</span></div>
        ${injectOutputHtml()}
      </div>
      <div class="inj-pane">
        <div class="inj-head"><b>编辑器</b>
          <span class="sub">${INJECT_DRAFT.length} / ${limits.max_blocks || 32} 块 ·
            单块上限 ${Math.round((limits.max_body_chars || 16384) / 1024)} K 字符</span></div>
        <div id="inject-blocks">${injectBlocksHtml()}</div>
      </div>
    </div>
    <div class="hint">
      空作用域 = 全部生效。<b>前置</b>与<b>后置</b>并入 system 提示词的首尾，不新增消息；
      <b>首条消息前</b>与<b>首条消息后</b>包在首轮 user 消息外，适合放本轮上下文。
      修改即时预览，点「保存」才落盘。
    </div>`;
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

function switchPlatform(platform) {
  const provider = (DATA.providers || []).find((p) => p.platform === platform);
  if (!provider) return;
  ACTIVE = provider.provider_id;
  renderSidebar();
  renderBody();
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

async function loadAgents() {
  try {
    const response = await fetch("/api/console/client-config");
    AGENTS = response.ok ? await response.json() : { error: "HTTP " + response.status };
  } catch (error) {
    AGENTS = { error: String(error) };
  }
}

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

async function loadExternal() {
  try {
    const response = await fetch("/api/console/ext/providers");
    const data = await response.json().catch(() => ({}));
    EXTERNAL = response.ok ? data : { error: data.detail || ("HTTP " + response.status) };
  } catch (error) {
    // A background poll that fails must keep the last good list: overwriting
    // it with an error object turns a live page into 「读取失败」 on one hiccup.
    if (!EXTERNAL || EXTERNAL.error) EXTERNAL = { error: String(error) };
  }
}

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

function renderExternalModelEdit() {
  const mask = document.getElementById("ext-model-mask");
  if (!mask) return;
  const state = EXT_MODEL_EDIT;
  if (!state) { mask.style.display = "none"; return; }
  mask.style.display = "flex";
  const body = document.getElementById("ext-model-body");
  if (!body) return;
  const heading = state.previous ? "编辑模型" : "添加模型";
  document.getElementById("ext-model-title").textContent =
    heading + " · " + state.providerId;
  const fetched = state.fetched || [];
  // kilo alone declares 475 models.  Without a filter the list is unusable and
  // without the count the operator cannot tell a narrow filter from a small
  // endpoint.  ``state.pickQuery`` survives the re-render that a pick triggers,
  // which is what keeps the list from collapsing back to the top mid-selection.
  const query = String(state.pickQuery || "").trim().toLowerCase();
  const shown = query
    ? fetched.filter((item) => String(item.id || "").toLowerCase().includes(query))
    : fetched;
  const pickBar = fetched.length ? `
    <div class="ext-pickfilter">
      <input type="text" id="ext-pick-query" placeholder="过滤模型名，如 deepseek / flash"
             value="${esc(state.pickQuery || "")}"
             oninput="extModelFilter(this.value)">
      <span class="sub" id="ext-pick-count">${shown.length} / ${fetched.length}</span>
    </div>` : "";
  const fetchBar = `
    <div class="ext-modelfetch">
      <button class="op" onclick="extModelFetch()" ${state.fetching ? "disabled" : ""}>
        ${state.fetching ? "询问端点…" : "从端点获取模型"}</button>
      <span class="sub">拉到的清单填进来，能力开关仍由你决定 —— 端点不声明这些。</span>
    </div>
    ${pickBar}
    ${fetched.length ? `<div class="ext-picklist" id="ext-pick-list">${shown.length
      ? shown.map((item) => {
          const current = String(state.row.id || "").trim() === item.id;
          return `<button class="ext-pickchip${current ? " on" : ""}"
            onclick="extModelPick('${esc(item.id)}')">${esc(item.id)}</button>`;
        }).join("")
      : `<span class="sub">没有匹配「${esc(state.pickQuery || "")}」的模型</span>`}</div>` : ""}
    ${state.fetchError ? `<div class="err" style="margin:8px 0">${esc(state.fetchError)}</div>` : ""}`;
  // Remember where the list was scrolled to before the innerHTML swap below.
  const prevList = document.getElementById("ext-pick-list");
  const prevScroll = prevList ? prevList.scrollTop : 0;
  // Focus belongs to the filter while someone is typing in it; re-rendering on
  // every keystroke would otherwise drop the caret after the first character.
  const prevFocus = document.activeElement;
  const typing = prevFocus && prevFocus.id === "ext-pick-query";
  const caret = typing ? prevFocus.selectionStart : null;
  body.innerHTML = `
    <div class="ext-model-edit">
      ${fetchBar}
      ${extModelFields(state.row, 0, { dialog: true })}
    </div>
    <div class="ext-actions">
      <span class="grow msg ${state.error ? "bad" : ""}">${esc(state.error || "")}</span>
      <button class="op" onclick="extModelClose()" ${state.saving ? "disabled" : ""}>取消</button>
      <button class="btn" onclick="extModelSave()" ${state.saving ? "disabled" : ""}>
        ${state.saving ? "保存中…" : "保存"}</button>
    </div>`;

  // Put the scroll position and the caret back.  Without this, picking a chip
  // (or typing a second character) rebuilt the list from the top, and on a
  // 475-model endpoint that means hunting for the same row again every time.
  const list = document.getElementById("ext-pick-list");
  if (list && prevScroll) list.scrollTop = prevScroll;
  if (typing) {
    const input = document.getElementById("ext-pick-query");
    if (input) {
      input.focus();
      if (caret !== null) {
        try { input.setSelectionRange(caret, caret); } catch (error) { /* not fatal */ }
      }
    }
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

function renderExternalPick() {
  const mask = document.getElementById("ext-pick-mask");
  if (!mask) return;
  if (!EXT_PICK) { mask.style.display = "none"; return; }
  mask.style.display = "flex";
  const body = document.getElementById("ext-pick-body");
  if (!body) return;
  if (EXT_PICK.loading) {
    body.innerHTML = '<div class="empty" style="padding:28px 22px">正在询问端点…</div>';
    return;
  }
  if (EXT_PICK.message) {
    body.innerHTML = '<div class="err" style="margin:16px 22px">' + esc(EXT_PICK.message) + '</div>';
    return;
  }
  const allVisibleOn = extPickAllOn();
  body.innerHTML = `
    <div class="ext-pick-search">
      <input type="text" id="ext-pick-search" value="${esc(EXT_PICK.search)}"
        placeholder="搜索模型 ID 或显示名称" oninput="extPickSearch(this.value)">
    </div>
    <div class="ext-pick-tools">
      <button class="op" id="ext-pick-all" onclick="extPickAll()">
        ${allVisibleOn ? "取消全选" : "全选"}</button>
      <span class="grow" id="ext-pick-count">${extPickCountText()}</span>
    </div>
    <div class="ext-pick-list" id="ext-pick-list">${extPickRows()}</div>
    <div class="ext-pick-foot">
      <span class="msg">勾选后点「更新列表」，只改这份草稿，还没保存。</span>
      <span class="grow"></span>
      <button class="op" onclick="extPickClose()">取消</button>
      <button class="btn" id="ext-pick-apply" onclick="extPickApply()"
        ${extPickWouldEmpty() ? "disabled" : ""}>更新列表</button>
    </div>`;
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

function renderExternal(notice) {
  const root = document.getElementById("content");
  if (!EXTERNAL) { root.innerHTML = '<div class="empty">加载中…</div>'; return; }
  if (EXTERNAL.error) {
    root.innerHTML = '<div class="err">读取失败：' + esc(EXTERNAL.error) + '</div>';
    return;
  }
  // Only console-created routes belong on this page.  The config.toml
  // platforms already have their own sidebar views with accounts, quota and
  // health; listing them here again put eight read-only rows above the one
  // route this page exists to manage, and every column of those rows said
  // "look somewhere else".
  const providers = (EXTERNAL.providers || []).filter(
    (provider) => provider.origin === "runtime"
  );
  const rows = providers.map((provider) => `
    <tr>
      <td class="mono">${esc(provider.id)}</td>
      <td class="mono">${esc(provider.base_url)}</td>
      <td>${esc(extProtocolLabel(provider.protocol))}</td>
      <td>${provider.models.length}</td>
      <td>${extAuthCell(provider)}</td>
      <td>${provider.enabled
        ? '<span class="tag ok">已开启</span>'
        : '<span class="tag bad">已关闭</span>'}
        <button class="op" onclick="extToggle('${esc(provider.id)}',${provider.enabled ? "false" : "true"})">${provider.enabled ? "关闭" : "开启"}</button></td>
      <td class="ops">
        <button class="op" onclick="extStartEdit('${esc(provider.id)}')">编辑</button>
        <button class="op danger" onclick="extDelete('${esc(provider.id)}')">删除</button>
      </td>
    </tr>`).join("");

  const draft = EXT_DRAFT;
  const problem = draft ? extDraftProblem(draft) : "";
  const modelRows = draft ? draft.models.map(extModelRow).join("") : "";
  const modeLabel = EXT_MODE === "known" ? "第三方模型提供商" : "自定义模型 API";

  root.innerHTML = `
    <div class="card">
      <div class="label">外接模型
        <span class="tag">${providers.length} 条线路</span></div>
      <div class="hint" style="margin-top:0;margin-bottom:14px">
        这里接入的提供商与八个自研平台并列：模型会出现在 <code>/v1/models</code>，
        用 <code>${esc((providers[0] || {}).id || "provider-id")}/模型名</code> 调用。
        控制台创建的提供商存在 <code>data/providers.json</code>，
        <b>保存即生效、不用重启</b>。
      </div>
      ${providers.length ? `<div class="table-wrap"><table>
        <thead><tr><th>Provider ID</th><th>API 地址</th><th>协议</th><th>模型</th>
          <th>认证</th><th>状态</th><th></th></tr></thead>
        <tbody>${rows}</tbody></table></div>` : '<div class="empty">还没有外接提供商</div>'}
      ${draft ? "" : extTabBar(providers)}
      ${draft ? "" : extTabPanel(providers)}
      ${draft ? "" : '<div style="margin-top:14px"><button class="btn" onclick="extStartNew()">添加模型提供商</button></div>'}
    </div>

    ${draft ? `
    <div class="card">
      <div class="label">${EXT_DRAFT.has_key ? "编辑" : "添加"}模型提供商</div>
      <div class="ext-seg">
        <button class="${EXT_MODE === "known" ? "on" : ""}" onclick="EXT_MODE='known';renderExternal()"
          ${EXT_DRAFT.has_key ? "disabled" : ""}>第三方模型提供商</button>
        <button class="${EXT_MODE === "custom" ? "on" : ""}" onclick="EXT_MODE='custom';renderExternal()"
          ${EXT_DRAFT.has_key ? "disabled" : ""}>自定义模型 API</button>
      </div>
      <p class="ext-purpose">${EXT_MODE === "known"
        ? "从已知的提供商里挑一个：地址自动填好，你只需要补密钥和模型。"
        : "为不在这份名单里的路由手填：中转站、自部署服务，或任何兼容 OpenAI 协议的接口。"}</p>

      ${EXT_MODE === "known" ? extKnownPanel() : extCustomPanel()}
      ${extKeyPanel()}
      ${extProxyPanel()}

      <div class="label" style="margin-top:20px">模型目录
        <button class="op" id="ext-discover" onclick="extDiscover()"
          ${String(EXT_DRAFT.base_url || "").trim() ? "" : "disabled"}
          title="${String(EXT_DRAFT.base_url || "").trim() ? "" : "先填 API 地址"}">获取可用模型</button></div>
      <div class="hint" style="margin-top:0">
        获取只是省手：端点不可达、或在 401/403 上卡住时，直接点下面的
        <b>＋ 添加模型</b> 手填 ID 与能力，一样能保存。
      </div>
      <div class="ext-models">
        ${modelRows}
      </div>
      <button class="ext-add" onclick="extModelAdd()">＋ 添加模型</button>

      <div class="ext-actions">
        <span class="grow msg ${notice ? "bad" : ""}">${esc(notice || "")}</span>
        <button class="op" onclick="extCancel()">取消</button>
        <button class="btn" onclick="extSave()" ${EXT_SAVING ? "disabled" : ""}>
          ${EXT_SAVING ? "保存中…" : "保存"}</button>
      </div>
      <div class="hint">${problem
        ? "还差一步：" + esc(problem)
        : "保存后立即生效，不用重启网关。"}</div>
    </div>` : ""}`;

  renderExternalPick();
  renderExternalModelEdit();
}

function renderAgents() {
  const root = document.getElementById("content");
  if (!AGENTS) {
    root.innerHTML = '<div class="empty">加载中…</div>';
    loadAgents().then(renderAgents);
    return;
  }
  if (AGENTS.error) {
    root.innerHTML = '<div class="err">读取失败：' + esc(AGENTS.error) + "</div>";
    return;
  }
  // Older gateways do not send `installed`; fall back to file evidence so a
  // stale backend never shows every client as "未检测到".
  function isInstalled(target) {
    if (target.installed !== undefined) return target.installed;
    return !!(target.exists || target.configured);
  }
  const targets = AGENTS.targets || [];
  const installed = targets.filter(isInstalled);
  const missing = targets.filter(function (target) { return !isInstalled(target); });

  function card(target) {
    const writable = target.writable !== false;
    let badge;
    if (!isInstalled(target)) badge = '<span class="badge">未检测到</span>';
    else if (!writable) badge = '<span class="badge warn">仅识别</span>';
    else if (target.configured) badge = '<span class="badge ok">已配置</span>';
    else badge = '<span class="badge">未配置</span>';
    const actions = writable
      ? '<div class="agent-actions">' +
        '<button class="btn" onclick="oneClickAgent(\'' + esc(target.id) + '\')">一键配置</button>' +
        '<button class="op" onclick="openModelPicker(\'' + esc(target.id) + '\')">模型选择</button>' +
        "</div>"
      : '<div class="agent-actions"><span class="hint">该客户端暂不支持自动写入，仅识别路径</span></div>';
    return '<div class="pcard agent-card' + (isInstalled(target) ? "" : " dim") + '">' +
      '<div class="pcard-head"><span class="badge soft">' + esc(target.kind) + "</span>" +
      '<span class="pname">' + esc(target.id) + "</span>" + badge + "</div>" +
      '<div class="agent-path mono" title="' + esc(target.path) + '">' + esc(target.path) + "</div>" +
      '<div class="agent-meta">' + (target.exists ? "配置文件存在" : "配置文件不存在") + "</div>" +
      actions + "</div>";
  }

  root.innerHTML =
    '<div class="region"><div class="region-head">智能体配置' +
    '<span class="hint">已自动检测本机客户端；一键配置 = 写入全部平台免费可用模型；写入前自动备份，失败整体回滚；Node 运行时与桌面客户端需重启生效</span>' +
    "</div>" +
    (installed.length
      ? '<div class="region-grid">' + installed.map(card).join("") + "</div>"
      : '<div class="empty">没有检测到已安装的客户端</div>') +
    "</div>" +
    (missing.length
      ? '<div class="region"><div class="region-head">未检测到' +
        '<span class="hint">目录不存在，可能未安装；安装后刷新即可识别</span></div>' +
        '<div class="region-grid">' + missing.map(card).join("") + "</div></div>"
      : "");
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

function renderModelPicker(filter) {
  const keyword = String(filter || "").toLowerCase();
  const providers = (DATA && DATA.providers) || [];
  let html = '<div class="model-tools">' +
    '<input id="model-search" placeholder="搜索模型" value="' + esc(filter || "") + '" ' +
    'oninput="renderModelPicker(this.value)">' +
    '<button class="op" onclick="toggleAllModels(true)">全选</button>' +
    '<button class="op" onclick="toggleAllModels(false)">全不选</button></div>';
  html += '<div class="model-list">';
  let shown = 0;
  for (let i = 0; i < providers.length; i++) {
    const provider = providers[i];
    const models = (provider.models || []).filter(function (model) {
      return !keyword || String(model.id || "").toLowerCase().indexOf(keyword) >= 0;
    });
    if (!models.length) continue;
    shown += models.length;
    html += '<div class="model-group"><div class="model-group-head">' +
      esc(provider.provider_id) + (isNativeProvider(provider) ? " · 原生" : " · sidecar") +
      "</div>";
    for (let j = 0; j < models.length; j++) {
      const model = models[j];
      const checked = PICK_SELECTED.has(model.id) ? " checked" : "";
      const tag = model.requires_plan === true ? '<span class="badge warn">需套餐</span>' : "";
      html += '<label class="model-row"><input type="checkbox" value="' + esc(model.id) + '"' + checked +
        ' onchange="toggleModel(this.value, this.checked)">' +
        '<span class="mono">' + esc(model.id) + "</span>" + tag + "</label>";
    }
    html += "</div>";
  }
  if (!shown) html += '<div class="empty">没有匹配的模型</div>';
  html += "</div>";
  html += '<div class="cfg-actions"><button class="btn" onclick="applyPickedModels()">应用 / 更新</button>' +
    '<button class="op" onclick="closeModelPicker()">取消</button></div>';
  document.getElementById("model-body").innerHTML = html;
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

function renderLogin(data) {
  const body = document.getElementById("login-body");
  if (data.kind === "import") {
    body.innerHTML = '<div class="hint">' + esc(data.message || "") + "</div>" +
      '<table class="form">' +
      '<tr><td>uid</td><td><input id="imp-uid" placeholder="账号 UUID（客户端导出里的 uid）"></td></tr>' +
      '<tr><td>accessToken</td><td><input id="imp-access" placeholder="dt-..."></td></tr>' +
      '<tr><td>refreshToken</td><td><input id="imp-refresh" placeholder="drt-..."></td></tr>' +
      '<tr><td>昵称</td><td><input id="imp-name" placeholder="可选"></td></tr>' +
      "</table><p><button class='btn' onclick='submitImport()'>导入</button></p>";
    return;
  }
  body.innerHTML = '<div class="hint">' + esc(data.message || "在浏览器完成授权") + "</div>" +
    (data.user_code
      ? '<p class="hint">验证码：<strong style="font-size:16px;letter-spacing:2px">' +
        esc(data.user_code) + "</strong>（在打开的页面里输入）</p>"
      : "") +
    // A device-code flow has no url until the first poll mints the code, so the
    // buttons must not be drawn yet.  Rendering them with href="" made
    // 「打开授权页」 reload the console itself and made 「复制链接」 return
    // silently -- measured 2026-12-08 on vibe.  ``loginActions`` fills them in
    // when pollLogin learns the url.
    '<div id="login-actions">' + loginActions(data.url) + "</div>" +
    (data.needs_code
      ? '<p class="hint">授权页会显示一段 code（不是验证码），把它粘贴到这里：</p>' +
        '<p><input id="login-code" placeholder="粘贴授权页显示的 code" ' +
        'style="width:100%;box-sizing:border-box;font-family:monospace"></p>' +
        '<p><button class="btn" onclick="submitLoginCode()">提交授权码</button></p>'
      : "") +
    '<div class="hint" id="login-state">等待授权…</div>';
  LOGIN.url = data.url || "";
  if (LOGIN.timer) clearInterval(LOGIN.timer);
  const every = Math.max(2, Number(data.interval) || 2);
  LOGIN.timer = setInterval(pollLogin, every * 1000);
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

function signature(value) {
  try { return JSON.stringify(value); } catch (error) { return String(Date.now()); }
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
