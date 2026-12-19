function esc(value) {
  return String(value == null ? "" : value)
    .replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;");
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

function maskKey(value) {
  const text = String(value || "");
  if (!text) return "-";
  return text.length <= 10 ? text : text.slice(0, 4) + "…" + text.slice(-4);
}

function signature(value) {
  try { return JSON.stringify(value); } catch (error) { return String(Date.now()); }
}

