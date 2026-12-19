const SETTING_SCOPE = {
  compress: { label: "原生平台", note: "外接线路直通，不压缩" },
  toolsCase: { label: "仅 OrcaTerm", note: "外接线路不经过工具名桥接" },
  agentRules: { label: "全部线路", note: "含外接线路" },
  memory: { label: "部分原生平台", note: "外接线路无记忆子系统" },
};function scopeTag(scope) {
  const item = SETTING_SCOPE[scope];
  if (!item) return "";
  const wide = scope === "agentRules";
  return '<span class="tag ' + (wide ? "ok" : "") + '" title="' + esc(item.note) + '">' +
    "适用于：" + esc(item.label) + "</span>";
}function healthDot(provider) {
  const ok = (provider.health || {}).ok;
  return ok === false ? "bad" : ok ? "ok" : "";
}function navButton(label, id, extra) {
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
}function renderSidebar() {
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
}function switchPlatform(platform) {
  const provider = (DATA.providers || []).find((p) => p.platform === platform);
  if (!provider) return;
  ACTIVE = provider.provider_id;
  renderSidebar();
  renderBody();
}