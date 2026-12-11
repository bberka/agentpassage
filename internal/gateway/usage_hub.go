package gateway

import (
	"net/http"

	"github.com/bberka/agentpassage/assets"
)

func (s *Server) handleAdminUsage(w http.ResponseWriter, r *http.Request) {
	period := r.URL.Query().Get("period")
	writeJSON(w, http.StatusOK, s.LiveUsagePeriod(period))
}

func (s *Server) handleUsageHub(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(usageHubHTML))
}

func (s *Server) handleFaviconSVG(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(assets.LogoSVG)
}

func (s *Server) handleFaviconICO(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/favicon.svg", http.StatusFound)
}

const usageHubHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>apx — AgentPassage Dashboard</title>
<link rel="icon" type="image/svg+xml" href="/favicon.svg">
<style>
  :root {
    --bg: #0d1117; --surf: #161b22; --elev: #1c2128; --border: #30363d;
    --fg: #e6edf3; --muted: #8b949e; --accent: #58a6ff; --ok: #3fb950;
    --warn: #d29922; --err: #f85149; --radius: 10px;
    --font: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
    --mono: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  }
  * { box-sizing: border-box; margin: 0; padding: 0; }
  body { background: var(--bg); color: var(--fg); font-family: var(--font); font-size: 14px; line-height: 1.45; }
  header {
    background: var(--surf); border-bottom: 1px solid var(--border);
    padding: 10px 24px; display: flex; align-items: center; justify-content: space-between; gap: 12px;
    position: sticky; top: 0; z-index: 10; flex-wrap: wrap;
  }
  .brand { display: flex; align-items: center; gap: 10px; font-weight: 700; font-size: 15px; }
  .pill { background: var(--accent); color: #0d1117; padding: 2px 8px; border-radius: 6px; font-family: var(--mono); font-size: 12px; }
  .controls { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  button, input, select {
    background: var(--elev); color: var(--fg); border: 1px solid var(--border);
    border-radius: 7px; padding: 7px 12px; font-size: 13px; font-family: inherit; min-height: 36px;
  }
  select { cursor: pointer; }
  button { cursor: pointer; }
  button:hover { border-color: var(--accent); }
  button.primary { background: var(--accent); color: #0d1117; border-color: var(--accent); font-weight: 600; }
  main { max-width: 1280px; margin: 20px auto; padding: 0 20px 40px; display: grid; gap: 16px; }
  .kpis { display: grid; grid-template-columns: repeat(auto-fit, minmax(168px, 1fr)); gap: 12px; }
  .card { background: var(--surf); border: 1px solid var(--border); border-radius: var(--radius); padding: 16px; }
  .kpi-label { color: var(--muted); font-size: 12px; text-transform: uppercase; letter-spacing: .04em; }
  .kpi-val { font-size: 26px; font-weight: 700; margin-top: 6px; font-family: var(--mono); font-variant-numeric: tabular-nums; }
  .kpi-sub { color: var(--muted); font-size: 12px; margin-top: 4px; }
  .grid2 { display: grid; grid-template-columns: repeat(2, 1fr); gap: 16px; }
  h2 { font-size: 14px; font-weight: 600; margin-bottom: 12px; display: flex; justify-content: space-between; align-items: baseline; gap: 10px; flex-wrap: wrap; }
  .chart { display: flex; align-items: flex-end; gap: 4px; height: 140px; padding-top: 12px; border-bottom: 1px solid var(--border); }
  .bar-wrap { flex: 1; display: flex; flex-direction: column; align-items: center; height: 100%; justify-content: flex-end; position: relative; }
  .bar { width: 100%; min-height: 2px; background: var(--accent); border-radius: 4px 4px 0 0; transition: height .2s; }
  .bar.err { background: var(--err); }
  .bar-lbl { font-size: 10px; color: var(--muted); margin-top: 6px; font-family: var(--mono); }
  .table-wrap { overflow-x: auto; -webkit-overflow-scrolling: touch; }
  table { width: 100%; border-collapse: collapse; font-size: 13px; min-width: 460px; }
  .table-wrap.wide table { min-width: 620px; }
  th { text-align: left; color: var(--muted); font-weight: 600; font-size: 11px; text-transform: uppercase; padding: 8px 6px; border-bottom: 1px solid var(--border); white-space: nowrap; }
  td { padding: 8px 6px; border-bottom: 1px solid #21262d; font-family: var(--mono); font-size: 12px; white-space: nowrap; }
  tr:last-child td { border-bottom: none; }
  th.num, td.num { text-align: right; font-variant-numeric: tabular-nums; }
  .badge { display: inline-block; padding: 2px 7px; border-radius: 999px; font-size: 11px; font-weight: 600; }
  .b-ok { background: rgba(63,185,80,.15); color: var(--ok); }
  .b-warn { background: rgba(210,153,34,.15); color: var(--warn); }
  .b-err { background: rgba(248,81,73,.15); color: var(--err); }
  .b-muted { background: rgba(139,148,158,.15); color: var(--muted); }
  .share-bg { width: 80px; height: 6px; background: var(--elev); border-radius: 4px; overflow: hidden; display: inline-block; vertical-align: middle; }
  .share-fg { display: block; height: 100%; background: var(--accent); }
  .q-grid { display: grid; grid-template-columns: repeat(3, 1fr); gap: 12px; }
  .q-card { background: var(--elev); border: 1px solid var(--border); border-radius: 8px; padding: 12px; display: grid; gap: 10px; align-content: start; }
  .q-head { display: flex; justify-content: space-between; align-items: center; gap: 8px; }
  .q-name { font-family: var(--mono); font-weight: 600; font-size: 13px; overflow-wrap: anywhere; }
  .q-row { display: grid; gap: 5px; }
  .q-meta { display: flex; justify-content: space-between; gap: 8px; font-size: 12px; font-family: var(--mono); }
  .q-meta .q-reset { color: var(--muted); }
  .q-row.exhausted .q-meta { color: var(--err); font-weight: 600; }
  .q-bar { width: 100%; height: 8px; background: var(--bg); border-radius: 5px; overflow: hidden; }
  .q-fill { height: 100%; border-radius: 5px; transition: width .25s; }
  .q-ok { background: var(--ok); }
  .q-warn { background: var(--warn); }
  .q-err { background: var(--err); }
  .q-spent { background: repeating-linear-gradient(45deg, rgba(248,81,73,.55) 0 6px, rgba(248,81,73,.25) 6px 12px); }
  .q-detail { font-size: 12px; color: var(--muted); font-family: var(--mono); overflow-wrap: anywhere; }
  .q-empty { font-size: 13px; }
  .more-btn { display: block; margin: 12px auto 0; font-size: 12px; padding: 5px 14px; min-height: 32px; }
  #authBox { max-width: 440px; margin: 80px auto; text-align: center; }
  #authBox input { width: 100%; margin: 14px 0 10px; font-family: var(--mono); }
  .muted { color: var(--muted); }
  .hidden { display: none !important; }
  .err-banner { background: rgba(248,81,73,.14); border: 1px solid var(--err); color: var(--err); padding: 10px 14px; border-radius: 8px; margin-bottom: 8px; }
  @media (max-width: 1024px) {
    .kpis { grid-template-columns: repeat(3, 1fr); }
    .q-grid { grid-template-columns: repeat(2, 1fr); }
  }
  @media (max-width: 720px) {
    header { padding: 10px 14px; }
    .brand { flex: 1 1 auto; font-size: 14px; }
    .controls { width: 100%; }
    .controls button, .controls select { flex: 1 1 auto; }
    main { margin: 12px auto; padding: 0 12px 32px; gap: 12px; }
    .grid2 { grid-template-columns: 1fr; }
    .kpi-val { font-size: 22px; }
    #authBox { margin: 40px 12px; }
  }
  @media (max-width: 640px) {
    .kpis { grid-template-columns: repeat(2, 1fr); }
    .q-grid { grid-template-columns: 1fr; }
    #liveDot { flex: 1 1 100%; order: -1; }
  }
</style>
</head>
<body>
<header id="topBar" class="hidden">
  <div class="brand"><img src="/favicon.svg" alt="" width="24" height="24"><span class="pill">apx</span> AgentPassage Dashboard</div>
  <div class="controls">
    <span id="liveDot" class="muted" style="font-size:12px;">localhost</span>
    <select id="periodSel">
      <option value="all">Period: All</option>
      <option value="1h">Last 1h</option>
      <option value="24h">Last 24h</option>
      <option value="7d">Last 7d</option>
      <option value="30d">Last 30d</option>
    </select>
    <button id="refreshQuotaBtn">Refresh Limits</button>
    <button id="checkHealthBtn">Check Health</button>
    <button id="toggleChart">24h / 14d</button>
    <button id="toggleAuto">Auto: ON</button>
    <button id="refreshBtn" class="primary">Refresh</button>
    <button id="logoutBtn" class="hidden">Lock</button>
  </div>
</header>

<div id="authBox" class="card hidden">
  <img src="/favicon.svg" alt="AgentPassage" width="44" height="44" style="margin-bottom:10px;">
  <h2 style="justify-content:center;">API Key Required</h2>
  <p class="muted">Paste your admin or dashboard <code>apx_...</code> key (from the TUI Dashboard or <code>apx keys create</code>).</p>
  <input id="keyInput" type="password" placeholder="apx_...">
  <button id="unlockBtn" class="primary" style="width:100%;">Unlock Dashboard</button>
  <p id="authErr" class="muted" style="color:var(--err);margin-top:8px;"></p>
</div>

<main id="app" class="hidden">
  <div id="banners"></div>
  <section class="kpis">
    <div class="card"><div class="kpi-label">Total Requests</div><div class="kpi-val" id="kReq">0</div><div class="kpi-sub" id="kReqSub">24h: 0 · 7d: 0</div></div>
    <div class="card"><div class="kpi-label">Success Rate</div><div class="kpi-val" id="kRate">100%</div><div class="kpi-sub" id="kErrSub">0 errors</div></div>
    <div class="card"><div class="kpi-label">Input Tokens</div><div class="kpi-val" id="kIn">0</div><div class="kpi-sub" id="kInSub">prompt tokens</div></div>
    <div class="card"><div class="kpi-label">Output Tokens</div><div class="kpi-val" id="kOut">0</div><div class="kpi-sub" id="kOutSub">completion tokens</div></div>
    <div class="card"><div class="kpi-label">Cache Hits</div><div class="kpi-val" id="kCache">0</div><div class="kpi-sub" id="kCacheSub">0% of input</div></div>
    <div class="card"><div class="kpi-label">Avg Latency</div><div class="kpi-val" id="kLat">0 ms</div><div class="kpi-sub" id="kModels">0 models</div></div>
    <div class="card"><div class="kpi-label">Avg Speed</div><div class="kpi-val" id="kTps">—</div><div class="kpi-sub" id="kTpsSub">effective output tok/s</div></div>
    <div class="card"><div class="kpi-label">Est. Cost (Ref)</div><div class="kpi-val" id="kCost">$0.00</div><div class="kpi-sub" id="kCostSub">estimate at list prices</div></div>
  </section>

  <section class="card">
    <h2><span>Subscription Limits &amp; Remaining Quota</span><span id="quotaMeta" class="muted" style="font-size:12px;font-weight:400;"></span></h2>
    <div id="quotaGrid" class="q-grid"></div>
  </section>

  <section class="card">
    <h2><span id="chartTitle">Requests — Last 24 Hours</span><span class="muted" id="chartMeta" style="font-size:12px;font-weight:400;"></span></h2>
    <div id="chart" class="chart"></div>
  </section>

  <section class="grid2">
    <div class="card">
      <h2><span>By Account &amp; Live Health</span><span id="healthMeta" class="muted" style="font-size:12px;font-weight:400;"></span></h2>
      <div class="table-wrap wide">
        <table><thead><tr><th>Account</th><th>State</th><th>Probe</th><th class="num">Reqs</th><th class="num">Err</th><th class="num">In</th><th class="num">Out</th><th class="num">Cache</th><th class="num">Hit</th><th class="num">Tok/s</th></tr></thead><tbody id="acctBody"></tbody></table>
      </div>
      <button class="more-btn hidden" id="more-acct" aria-expanded="false">Show more</button>
    </div>
    <div class="card">
      <h2>By Model</h2>
      <div class="table-wrap">
        <table><thead><tr><th>Model</th><th class="num">Reqs</th><th class="num">In</th><th class="num">Out</th><th class="num">Cache</th><th class="num">Hit</th><th class="num">Tok/s</th><th class="num">Est. Cost</th><th class="num">Share</th></tr></thead><tbody id="modelBody"></tbody></table>
      </div>
      <button class="more-btn hidden" id="more-model" aria-expanded="false">Show more</button>
    </div>
  </section>

  <section class="grid2">
    <div class="card">
      <h2>By API Key</h2>
      <div class="table-wrap">
        <table><thead><tr><th>API Key</th><th class="num">Reqs</th><th class="num">Err</th><th class="num">In</th><th class="num">Out</th><th class="num">Cache</th><th class="num">Hit</th><th class="num">Tok/s</th><th class="num">Est. Cost</th></tr></thead><tbody id="keyBody"></tbody></table>
      </div>
      <button class="more-btn hidden" id="more-key" aria-expanded="false">Show more</button>
    </div>
    <div class="card">
      <h2>By Project</h2>
      <div class="table-wrap">
        <table><thead><tr><th>Project</th><th class="num">Reqs</th><th class="num">Err</th><th class="num">In</th><th class="num">Out</th><th class="num">Cache</th><th class="num">Hit</th><th class="num">Tok/s</th><th class="num">Est. Cost</th></tr></thead><tbody id="projBody"></tbody></table>
      </div>
      <button class="more-btn hidden" id="more-proj" aria-expanded="false">Show more</button>
    </div>
  </section>

  <section class="card">
    <h2>Recent Requests (last 50)</h2>
    <div class="table-wrap wide">
      <table><thead><tr><th>Time</th><th>Endpoint</th><th>Model</th><th>Account</th><th>Status</th><th class="num">In</th><th class="num">Out</th><th class="num">Cache</th><th class="num">Hit</th><th class="num">Tok/s</th><th class="num">Latency</th></tr></thead><tbody id="recentBody"></tbody></table>
    </div>
    <button class="more-btn hidden" id="more-recent" aria-expanded="false">Show more</button>
  </section>
</main>

<script>
const qs = new URLSearchParams(location.search);
if (qs.get('key')) {
  sessionStorage.setItem('apx_key', qs.get('key'));
  history.replaceState({}, '', location.pathname);
}
let apiKey = sessionStorage.getItem('apx_key') || '';
let chartMode = '24h';
let periodMode = 'all';
let autoRefresh = true;
let lastUsage = null;
let lastState = null;
let lastHealth = null;
let lastQuota = null;

const ROW_LIMIT = { acct: 8, model: 8, key: 8, proj: 8, recent: 10 };
const expanded = { acct: false, model: false, key: false, proj: false, recent: false };

const $ = id => document.getElementById(id);
const fmtNum = n => {
  n = Number(n || 0);
  if (n >= 999950000) return (n / 1e9).toFixed(1) + 'B';
  if (n >= 999950) return (n / 1e6).toFixed(1) + 'M';
  if (n >= 1000) return (n / 1000).toFixed(1) + 'k';
  return String(n);
};
const fmtDur = ms => {
  ms = Number(ms || 0);
  if (ms < 1000) return ms + 'ms';
  if (ms < 59950) return (ms / 1000).toFixed(1) + 's';
  const sec = Math.round(ms / 1000);
  if (sec < 3600) return Math.floor(sec / 60) + 'm ' + (sec % 60) + 's';
  return Math.floor(sec / 3600) + 'h ' + Math.floor((sec % 3600) / 60) + 'm';
};
const esc = s => String(s || '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
// Cache hits are prompt tokens served from the prompt cache. The daemon sends
// cache_hit_rate; older payloads fall back to cache_read_tokens / prompt_tokens.
const hitRateOf = o => {
  const prompt = Number(o.prompt_tokens || 0);
  const read = Number(o.cache_read_tokens || 0);
  const r = (o.cache_hit_rate != null) ? Number(o.cache_hit_rate) : (prompt > 0 ? read * 100 / prompt : 0);
  return Math.max(0, Math.min(100, r));
};
const fmtHit = o => hitRateOf(o).toFixed(0) + '%';
const fmtTps = v => {
  const n = Number(v || 0);
  if (n <= 0) return '—';
  return (n >= 100 ? n.toFixed(0) : n.toFixed(1)) + ' tok/s';
};
const fmtTpsCell = v => {
  const n = Number(v || 0);
  if (n <= 0) return '—';
  return (n >= 100 ? n.toFixed(0) : n.toFixed(1)) + '/s';
};
// The shared Input, Output, Cache Hits and hit-rate cells for a breakdown row.
// A trailing ~ on the input marks an estimated count.
const tokenCells = (o, estimated) =>
  '<td class="num">' + fmtNum(o.prompt_tokens) + (estimated ? '~' : '') + '</td>' +
  '<td class="num">' + fmtNum(o.completion_tokens) + '</td>' +
  '<td class="num">' + fmtNum(o.cache_read_tokens) + '</td>' +
  '<td class="num">' + fmtHit(o) + '</td>';

function showAuth(msg) {
  $('topBar').classList.add('hidden');
  $('app').classList.add('hidden');
  $('logoutBtn').classList.add('hidden');
  $('authBox').classList.remove('hidden');
  $('authErr').textContent = msg || '';
}

function showApp() {
  $('authBox').classList.add('hidden');
  $('topBar').classList.remove('hidden');
  $('app').classList.remove('hidden');
  $('logoutBtn').classList.remove('hidden');
}

async function readErrorMessage(res, fallback) {
  try {
    const body = await res.json();
    if (body && body.error && body.error.message) return body.error.message;
  } catch (_) {}
  return fallback;
}

async function fetchData() {
  if (!apiKey) { showAuth(); return; }
  try {
    const h = { 'Authorization': 'Bearer ' + apiKey };
    let sRes;
    if (!lastState) {
      // Verify the key with a single request first so a typo doesn't burn 4 rate-limit attempts at once.
      sRes = await fetch('/admin/state', { headers: h });
      if (sRes.status === 401 || sRes.status === 403) {
        sessionStorage.removeItem('apx_key');
        apiKey = '';
        showAuth(sRes.status === 403 ? 'Admin or dashboard API key required.' : 'Invalid API key.');
        return;
      }
      if (sRes.status === 429) {
        showAuth(await readErrorMessage(sRes, 'Too many failed API key attempts. Please wait and try again.'));
        return;
      }
      if (!sRes.ok) {
        showAuth('Dashboard error (HTTP ' + sRes.status + ').');
        return;
      }
    }
    const [uRes, stateRes, hRes, qRes] = await Promise.all([
      fetch('/admin/usage?period=' + encodeURIComponent(periodMode), { headers: h }),
      sRes ? Promise.resolve(sRes) : fetch('/admin/state', { headers: h }),
      fetch('/admin/health', { headers: h }),
      fetch('/admin/quota', { headers: h }),
    ]);
    if (uRes.status === 401 || stateRes.status === 401 || uRes.status === 403 || stateRes.status === 403) {
      sessionStorage.removeItem('apx_key');
      apiKey = '';
      showAuth(uRes.status === 403 || stateRes.status === 403 ? 'Admin or dashboard API key required.' : 'Invalid API key.');
      return;
    }
    if (uRes.status === 429 || stateRes.status === 429) {
      const msg = await readErrorMessage(uRes.status === 429 ? uRes : stateRes, 'Too many failed API key attempts. Please wait and try again.');
      if (!lastState) { showAuth(msg); } else { $('liveDot').textContent = '○ ' + msg; }
      return;
    }
    if (!uRes.ok || !stateRes.ok) {
      $('liveDot').textContent = '○ error: HTTP ' + (!uRes.ok ? uRes.status : stateRes.status);
      return;
    }
    lastUsage = await uRes.json();
    lastState = await stateRes.json();
    lastHealth = hRes.ok ? await hRes.json() : null;
    lastQuota = qRes.ok ? await qRes.json() : null;
    showApp();
    render();
    $('liveDot').textContent = '● ' + (lastState.address || '127.0.0.1') + ' · updated ' + new Date().toLocaleTimeString();
  } catch (e) {
    $('liveDot').textContent = '○ offline: ' + e.message;
  }
}

function stateBadge(st) {
  if (st === 'ready') return '<span class="badge b-ok">ready</span>';
  if (st === 'busy') return '<span class="badge b-warn">busy</span>';
  if (st === 'cooling_down' || st === 'login_needed') return '<span class="badge b-warn">' + esc(st) + '</span>';
  return '<span class="badge b-err">' + esc(st || 'unknown') + '</span>';
}

function fmtReset(iso) {
  if (!iso) return '';
  const diffMs = new Date(iso).getTime() - Date.now();
  if (diffMs <= 0) return 'resets now';
  const mins = Math.round(diffMs / 60000);
  if (mins < 60) return 'resets in ' + mins + 'm';
  const hrs = Math.floor(mins / 60);
  if (hrs < 48) return 'resets in ' + hrs + 'h ' + (mins % 60) + 'm';
  return 'resets in ' + Math.floor(hrs / 24) + 'd ' + (hrs % 24) + 'h';
}

function renderQuotaWindow(w) {
  if (!w) return '';
  const used = Math.max(0, Math.min(100, Number(w.used_percent || 0)));
  const left = Math.max(0, Math.min(100, Number(w.left_percent != null ? w.left_percent : (100 - used))));
  const label = esc(w.label || 'Limit');
  const reset = fmtReset(w.resets_at);
  const resetTxt = reset ? '<span class="q-reset"> · ' + esc(reset) + '</span>' : '';
  const countTxt = w.limit_count ? ' (' + fmtNum(w.used_count) + '/' + fmtNum(w.limit_count) + ')' : '';
  if (left <= 0) {
    return '<div class="q-row exhausted">' +
      '<div class="q-meta"><span>' + label + countTxt + '</span><span>Exhausted' + resetTxt + '</span></div>' +
      '<div class="q-bar"><div class="q-fill q-spent" style="width:100%"></div></div>' +
      '</div>';
  }
  const cls = left <= 10 ? 'q-err' : (left <= 30 ? 'q-warn' : 'q-ok');
  return '<div class="q-row">' +
    '<div class="q-meta"><span>' + label + countTxt + '</span><span>' + Math.round(left) + '% left' + resetTxt + '</span></div>' +
    '<div class="q-bar"><div class="q-fill ' + cls + '" style="width:' + left + '%"></div></div>' +
    '</div>';
}

function quotaBadge(q) {
  if (q.source === 'unavailable') return '<span class="badge b-err">unavailable</span>';
  const live = q.source && (q.source.endsWith('-live') || q.source === 'claude-logs');
  if (live) return '<span class="badge b-ok">' + esc(q.plan_type || (q.source === 'claude-logs' ? 'claude' : 'live')) + '</span>';
  if (q.source === 'local-budget') return '<span class="badge b-warn">budget</span>';
  return '<span class="badge b-muted">local</span>';
}

function quotaDetails(q) {
  const parts = [];
  if (q.credits) {
    parts.push(esc(q.credits));
  } else if ((q.groups || []).some(g => g.primary)) {
    const summary = q.groups.filter(g => g.primary).map(g =>
      esc(g.name || g.id) + ' ' + Math.round(Number(g.primary.left_percent || 0)) + '%'
    ).join(' · ');
    if (summary) parts.push(summary);
  }
  (q.balances || []).forEach(b => {
    const amt = Number(b.amount || 0);
    parts.push(esc(b.currency === 'USD' || !b.currency ? '$' + amt.toFixed(2) : amt.toFixed(2) + ' ' + b.currency));
  });
  return parts.length ? '<div class="q-detail">' + parts.join(' · ') + '</div>' : '';
}

function renderQuotaCard(q) {
  const windows = renderQuotaWindow(q.primary) + renderQuotaWindow(q.secondary);
  let body = windows;
  if (!windows) {
    body = '<div class="q-empty muted">No live quota</div>';
  }
  body += quotaDetails(q);
  return '<div class="q-card"><div class="q-head"><span class="q-name">' + esc(q.account_name) + '</span>' + quotaBadge(q) + '</div>' + body + '</div>';
}

function renderTable(key, tbodyId, rows, emptyHtml) {
  const max = ROW_LIMIT[key];
  const list = expanded[key] ? rows : rows.slice(0, max);
  $(tbodyId).innerHTML = list.length ? list.join('') : emptyHtml;
  const btn = $('more-' + key);
  if (rows.length > max) {
    btn.classList.remove('hidden');
    btn.textContent = expanded[key] ? 'Show less' : 'Show more (' + (rows.length - max) + ')';
    btn.setAttribute('aria-expanded', expanded[key] ? 'true' : 'false');
  } else {
    btn.classList.add('hidden');
  }
}

function applyRole(role) {
  const readOnly = role === 'dashboard';
  $('refreshQuotaBtn').classList.toggle('hidden', readOnly);
  $('checkHealthBtn').classList.toggle('hidden', readOnly);
}

function render() {
  const u = lastUsage || {};
  const s = lastState || {};
  applyRole(s.role);

  const qList = (lastQuota && lastQuota.accounts) || [];
  if (lastQuota && lastQuota.updated_at && !String(lastQuota.updated_at).startsWith('0001-')) {
    $('quotaMeta').textContent = 'updated ' + new Date(lastQuota.updated_at).toLocaleTimeString();
  }
  $('quotaGrid').innerHTML = qList.map(renderQuotaCard).join('') || '<div class="muted">No accounts configured yet.</div>';

  $('banners').innerHTML = (s.banners || []).map(b =>
    '<div class="err-banner">! ' + esc(b.account_name) + ': ' + esc(b.message) + '</div>'
  ).join('');

  $('kReq').textContent = fmtNum(u.total_requests);
  $('kReqSub').textContent = '24h: ' + fmtNum(u.requests_24h) + ' · 7d: ' + fmtNum(u.requests_7d);
  $('kRate').textContent = (u.total_requests ? u.success_rate.toFixed(1) : '100.0') + '%';
  $('kErrSub').textContent = fmtNum(u.error_requests) + ' errors';
  $('kIn').textContent = fmtNum(u.prompt_tokens);
  $('kInSub').textContent = 'prompt · ' + fmtHit(u) + ' cached';
  $('kOut').textContent = fmtNum(u.completion_tokens);
  $('kOutSub').textContent = 'completion · ' + fmtNum(u.total_tokens) + ' total';
  $('kCache').textContent = fmtNum(u.cache_read_tokens);
  const swSub = u.switch_cache_drops
    ? ' · ' + fmtNum(u.switch_cache_drops) + ' switch cache ' + (u.switch_cache_drops === 1 ? 'drop' : 'drops')
    : (u.account_switches ? ' · ' + fmtNum(u.account_switches) + ' account ' + (u.account_switches === 1 ? 'switch' : 'switches') : '');
  $('kCacheSub').textContent = fmtHit(u) + ' hit rate' +
    (u.cache_write_tokens ? ' · ' + fmtNum(u.cache_write_tokens) + ' written' : '') +
    swSub +
    ' · 24h: ' + fmtNum(u.tokens_24h);
  const fmtCost = c => {
    const n = Number(c || 0);
    if (n <= 0) return '$0.00';
    if (n < 0.01) return '~$' + n.toFixed(4);
    return '~$' + n.toFixed(2);
  };
  $('kLat').textContent = fmtDur(u.avg_latency_ms);
  $('kModels').textContent = fmtNum(s.models_count) + ' exposed models · ' + esc(s.secrets_backend || '');
  $('kTps').textContent = fmtTps(u.avg_tok_per_sec);
  $('kCost').textContent = fmtCost(u.estimated_cost_usd);
  $('kCostSub').textContent = 'estimate at list prices' + (u.unpriced_requests ? ' · ' + fmtNum(u.unpriced_requests) + ' requests unpriced' : '');

  const buckets = chartMode === '24h' ? (u.hourly_24h || []) : (u.daily_14d || []);
  $('chartTitle').textContent = chartMode === '24h' ? 'Requests — Last 24 Hours' : 'Requests — Last 14 Days';
  const maxReq = Math.max(1, ...buckets.map(b => b.requests));
  $('chartMeta').textContent = 'peak: ' + fmtNum(maxReq) + ' reqs';
  $('chart').innerHTML = buckets.map((b, i) => {
    const pct = Math.round((b.requests / maxReq) * 100);
    const showLbl = chartMode === '14d' || i % 3 === 0 || i === buckets.length - 1;
    const tip = b.label + ': ' + b.requests + ' reqs, ' + b.errors + ' errs, ' +
      fmtNum(b.prompt_tokens) + ' in / ' + fmtNum(b.completion_tokens) + ' out, ' +
      fmtNum(b.cache_read_tokens) + ' cache (' + fmtHit(b) + ')';
    return '<div class="bar-wrap" title="' + esc(tip) + '">' +
      '<div class="bar' + (b.errors > 0 && b.errors === b.requests ? ' err' : '') + '" style="height:' + Math.max(pct, b.requests ? 4 : 1) + '%"></div>' +
      '<div class="bar-lbl">' + (showLbl ? esc(b.label) : '&nbsp;') + '</div></div>';
  }).join('');

  const healthByKey = {};
  const disabledAccts = new Set();
  (s.accounts || []).forEach(a => {
    const k = a.backend + '/' + a.name;
    healthByKey[k] = a;
    if (a.enabled === false) disabledAccts.add(k);
  });
  const usageAccts = u.by_account || [];
  const mergedAccts = new Map();
  (s.accounts || []).forEach(a => {
    if (a.enabled === false) return;
    const k = a.backend + '/' + a.name;
    mergedAccts.set(k, { account: k, state: a.state, requests: 0, errors: 0, total_tokens: 0, avg_latency_ms: 0 });
  });
  usageAccts.forEach(a => {
    if (disabledAccts.has(a.account)) return;
    const cur = mergedAccts.get(a.account) || { account: a.account, state: (healthByKey[a.account]||{}).state || 'ready' };
    Object.assign(cur, a);
    mergedAccts.set(a.account, cur);
  });
  const probeByKey = {};
  (lastHealth && lastHealth.accounts || []).forEach(p => { probeByKey[p.account_name] = p; });
  if (lastHealth) {
    $('healthMeta').textContent = lastHealth.healthy_count + '/' + lastHealth.total_count + ' healthy' +
      (lastHealth.last_sweep_at ? ' · ' + new Date(lastHealth.last_sweep_at).toLocaleTimeString() : '');
  }
  const probeBadge = p => {
    if (!p || p.status === 'unknown') return '<span class="muted">—</span>';
    if (p.status === 'healthy') return '<span class="badge b-ok">' + fmtDur(p.latency_ms) + '</span>';
    return '<span class="badge b-err" title="' + esc(p.error || '') + '">' + esc(p.status) + '</span>';
  };
  const acctRows = Array.from(mergedAccts.values()).map(a =>
    '<tr><td>' + esc(a.account) + '</td><td>' + stateBadge(a.state) + '</td><td>' + probeBadge(probeByKey[a.account]) + '</td><td class="num">' + fmtNum(a.requests) + '</td><td class="num">' + fmtNum(a.errors) + '</td>' + tokenCells(a) + '<td class="num">' + fmtTpsCell(a.avg_tok_per_sec) + '</td></tr>'
  );
  renderTable('acct', 'acctBody', acctRows, '<tr><td colspan="10" class="muted">No accounts yet</td></tr>');

  const totalReq = Math.max(1, u.total_requests || 1);
  const modelRows = (u.by_model || []).map(m => {
    const share = Math.round((m.requests / totalReq) * 100);
    return '<tr><td>' + esc(m.model) + '</td><td class="num">' + fmtNum(m.requests) + '</td>' + tokenCells(m) + '<td class="num">' + fmtTpsCell(m.avg_tok_per_sec) + '</td><td class="num">' + esc(fmtCost(m.estimated_cost_usd)) + '</td><td class="num"><span class="share-bg"><span class="share-fg" style="width:' + share + '%"></span></span> ' + share + '%</td></tr>';
  });
  renderTable('model', 'modelBody', modelRows, '<tr><td colspan="9" class="muted">No requests recorded yet</td></tr>');

  const keyRows = (u.by_key || []).map(k =>
    '<tr><td>' + esc(k.key) + '</td><td class="num">' + fmtNum(k.requests) + '</td><td class="num">' + fmtNum(k.errors) + '</td>' + tokenCells(k) + '<td class="num">' + fmtTpsCell(k.avg_tok_per_sec) + '</td><td class="num">' + esc(fmtCost(k.estimated_cost_usd)) + '</td></tr>'
  );
  renderTable('key', 'keyBody', keyRows, '<tr><td colspan="9" class="muted">No API-key traffic yet</td></tr>');

  const projRows = (u.by_project || []).map(p =>
    '<tr><td>' + esc(p.project) + '</td><td class="num">' + fmtNum(p.requests) + '</td><td class="num">' + fmtNum(p.errors) + '</td>' + tokenCells(p) + '<td class="num">' + fmtTpsCell(p.avg_tok_per_sec) + '</td><td class="num">' + esc(fmtCost(p.estimated_cost_usd)) + '</td></tr>'
  );
  renderTable('proj', 'projBody', projRows, '<tr><td colspan="9" class="muted">No project traffic yet</td></tr>');

  const recentRows = (u.recent || []).map(r => {
    const ok = r.status >= 200 && r.status < 400;
    const t = new Date(r.time).toLocaleTimeString();
    const tps = (r.completion_tokens > 0 && r.duration_ms > 0) ? (r.completion_tokens * 1000 / r.duration_ms) : 0;
    const swDrop = r.account_switched && (r.prompt_tokens || 0) >= 8000 && !(r.cache_read_tokens || 0);
    const swTitle = r.prev_account ? 'Switched from ' + r.prev_account : 'Account switched';
    const swBadge = r.account_switched
      ? ' <span class="badge ' + (swDrop ? 'b-warn' : 'b-muted') + '" title="' + esc(swTitle) + '">' + (swDrop ? 'switch drop' : 'switched') + '</span>'
      : '';
    return '<tr><td>' + esc(t) + '</td><td>' + esc(r.endpoint) + '</td><td>' + esc(r.model) + '</td><td>' + esc(r.account) + swBadge + '</td><td><span class="badge ' + (ok ? 'b-ok' : 'b-err') + '">' + r.status + '</span></td>' + tokenCells(r, r.estimated) + '<td class="num">' + fmtTpsCell(tps) + '</td><td class="num">' + fmtDur(r.duration_ms) + '</td></tr>';
  });
  renderTable('recent', 'recentBody', recentRows, '<tr><td colspan="11" class="muted">Waiting for traffic...</td></tr>');
}

$('unlockBtn').onclick = () => {
  apiKey = $('keyInput').value.trim();
  if (apiKey) { sessionStorage.setItem('apx_key', apiKey); fetchData(); }
};
$('keyInput').onkeydown = e => { if (e.key === 'Enter') $('unlockBtn').click(); };
$('logoutBtn').onclick = () => { sessionStorage.removeItem('apx_key'); apiKey = ''; lastState = null; showAuth(); };
$('refreshBtn').onclick = fetchData;
$('refreshQuotaBtn').onclick = async () => {
  if (!apiKey) return;
  $('refreshQuotaBtn').textContent = 'Refreshing...';
  try {
    const res = await fetch('/admin/quota/refresh', { method: 'POST', headers: { 'Authorization': 'Bearer ' + apiKey } });
    if (res.status === 403) applyRole('dashboard');
    await fetchData();
  } finally {
    $('refreshQuotaBtn').textContent = 'Refresh Limits';
  }
};
$('checkHealthBtn').onclick = async () => {
  if (!apiKey) return;
  $('checkHealthBtn').textContent = 'Checking...';
  try {
    const res = await fetch('/admin/health/check', { method: 'POST', headers: { 'Authorization': 'Bearer ' + apiKey } });
    if (res.status === 403) applyRole('dashboard');
    await fetchData();
  } finally {
    $('checkHealthBtn').textContent = 'Check Health';
  }
};
$('periodSel').onchange = e => { periodMode = e.target.value; fetchData(); };
$('toggleChart').onclick = () => { chartMode = chartMode === '24h' ? '14d' : '24h'; render(); };
$('toggleAuto').onclick = () => { autoRefresh = !autoRefresh; $('toggleAuto').textContent = 'Auto: ' + (autoRefresh ? 'ON' : 'OFF'); };
['acct', 'model', 'key', 'proj', 'recent'].forEach(k => {
  $('more-' + k).onclick = () => { expanded[k] = !expanded[k]; render(); };
});

fetchData();
setInterval(() => { if (autoRefresh && apiKey) fetchData(); }, 3000);
</script>
</body>
</html>
`
