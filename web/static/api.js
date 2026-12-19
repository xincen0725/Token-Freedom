async function loadMetrics() {
  try {
    const response = await fetch("/api/console/metrics?window=3600");
    METRICS = response.ok ? await response.json() : { error: "HTTP " + response.status };
  } catch (error) {
    METRICS = { error: String(error) };
  }
}async function loadEgress(probe) {
  try {
    const response = await fetch("/api/console/egress" + (probe ? "?probe=1" : ""));
    EGRESS = response.ok ? await response.json() : { error: "HTTP " + response.status };
  } catch (error) {
    EGRESS = { error: String(error) };
  }
}async function loadTavily() {
  try {
    const response = await fetch("/api/console/tavily");
    const data = await response.json().catch(() => ({}));
    TAVILY = response.ok ? data : { error: data.detail || ("HTTP " + response.status) };
  } catch (error) {
    TAVILY = { error: String(error) };
  }
}async function loadLogs() {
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
}async function loadRequests(soft = false) {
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
}async function loadActivity() {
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
}async function loadUsage() {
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
}async function ensureUsageAccounts(force) {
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
}async function loadSettings() {
  try {
    const response = await fetch("/api/console/settings");
    const data = await response.json().catch(() => ({}));
    SETTINGS = response.ok ? data : { error: data.detail || ("HTTP " + response.status) };
  } catch (error) {
    SETTINGS = { error: String(error) };
  }
}async function loadMemoryState(platform) {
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
}async function loadInjection() {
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
}async function loadAgents() {
  try {
    const response = await fetch("/api/console/client-config");
    AGENTS = response.ok ? await response.json() : { error: "HTTP " + response.status };
  } catch (error) {
    AGENTS = { error: String(error) };
  }
}async function loadExternal() {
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