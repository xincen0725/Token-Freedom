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
}function renderLogRows() {
  const tbody = document.querySelector("#logs-card table.logs tbody");
  if (!tbody) { renderLogs(); return; }
  tbody.innerHTML = logRowsHtml();
}function renderLogs() {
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
}function renderMetrics() {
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
}function renderActivity() {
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
}function renderUsage() {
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
}function renderEgress() {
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
}function renderMemoryPaths() {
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
}function renderFallbackHint() {
  const fb = MEMORY_STATE && MEMORY_STATE.fallback;
  if (!fb) return "";
  const real = (MEMORY_STATE.fallback_resolved || {}).project || "";
  return '<div class="hint" style="margin-top:6px">上面这些都找不到时，模型会退到网关目录下的 <span class="mono">' +
    esc(fb.project || "") + "</span> 新建" +
    (real ? '（网关本机：<span class="mono">' + esc(real) + "</span>）" : "") +
    "。</div>";
}function renderMemoryWriter() {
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
}function renderSettings() {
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
}function renderInjection() {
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
}function renderExternalModelEdit() {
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
}function renderExternalPick() {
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
}function renderExternal(notice) {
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
}function renderAgents() {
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
}function renderModelPicker(filter) {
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
}function renderLogin(data) {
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