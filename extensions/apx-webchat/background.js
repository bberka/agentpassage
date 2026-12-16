// AgentPassage (apx) WebChat Bridge — MV3 Service Worker
// Maintains a localhost WebSocket to apx and routes turns to real browser tabs.

const EXT_VERSION = "0.2.4";
const DEFAULT_GATEWAY = "http://127.0.0.1:8787";

const SITE_HOME = {
  chatgpt: "https://chatgpt.com/",
  gemini: "https://gemini.google.com/app",
  claude: "https://claude.ai/",
  deepseek: "https://chat.deepseek.com/",
  grok: "https://grok.com/",
  perplexity: "https://www.perplexity.ai/",
  minimax: "https://chat.minimax.io/",
};

const SITE_HOST_PREFIX = {
  chatgpt: "https://chatgpt.com",
  gemini: "https://gemini.google.com",
  claude: "https://claude.ai",
  deepseek: "https://chat.deepseek.com",
  grok: "https://grok.com",
  perplexity: "https://www.perplexity.ai",
  minimax: "https://chat.minimax.io",
};

let ws = null;
let wsConnected = false;
let reconnectDelayMs = 1500;
let reconnectTimer = null;
const activePorts = new Map(); // turnId -> chrome.runtime.Port

chrome.runtime.onInstalled.addListener(() => {
  chrome.alarms.create("apx-keepalive", { periodInMinutes: 0.4 });
  connectWS();
});

chrome.runtime.onStartup.addListener(() => {
  chrome.alarms.create("apx-keepalive", { periodInMinutes: 0.4 });
  connectWS();
});

chrome.alarms.onAlarm.addListener((alarm) => {
  if (alarm.name === "apx-keepalive") {
    if (!ws || ws.readyState !== WebSocket.OPEN) {
      connectWS();
    } else {
      sendWS({ type: "ping" });
    }
  }
});

chrome.runtime.onMessage.addListener((msg, _sender, sendResponse) => {
  if (msg?.type === "popup_get_state") {
    chrome.storage.local.get(["gatewayUrl", "localKey", "threads"]).then((st) => {
      sendResponse({
        connected: wsConnected,
        gatewayUrl: st.gatewayUrl || DEFAULT_GATEWAY,
        localKey: st.localKey || "",
        threads: st.threads || {},
      });
    });
    return true;
  }
  if (msg?.type === "popup_save_config") {
    chrome.storage.local
      .set({
        gatewayUrl: (msg.gatewayUrl || DEFAULT_GATEWAY).trim().replace(/\/+$/, ""),
        localKey: (msg.localKey || "").trim(),
      })
      .then(() => {
        reconnectDelayMs = 1000;
        if (ws) {
          try {
            ws.close();
          } catch {}
        }
        connectWS();
        sendResponse({ ok: true });
      });
    return true;
  }
  if (msg?.type === "popup_refresh_models") {
    refreshAllSiteModels().then(() => sendResponse({ ok: true }));
    return true;
  }
  if (msg?.type === "popup_focus_tab" && typeof msg.tabId === "number") {
    chrome.tabs.update(msg.tabId, { active: true }).catch(() => {});
    sendResponse({ ok: true });
    return false;
  }
  if (msg?.type === "popup_forget_thread" && msg.threadId) {
    chrome.storage.local.get("threads").then(({ threads = {} }) => {
      delete threads[msg.threadId];
      return chrome.storage.local.set({ threads });
    }).then(() => {
      sendWS({ type: "forget_thread", thread_id: msg.threadId });
      sendResponse({ ok: true });
    });
    return true;
  }
  if (msg?.type === "popup_forget_all") {
    chrome.storage.local.set({ threads: {} }).then(() => {
      sendWS({ type: "forget_all_threads" });
      sendResponse({ ok: true });
    });
    return true;
  }
  return false;
});

async function connectWS() {
  if (ws && (ws.readyState === WebSocket.OPEN || ws.readyState === WebSocket.CONNECTING)) {
    return;
  }
  const { gatewayUrl, localKey } = await chrome.storage.local.get(["gatewayUrl", "localKey"]);
  const base = (gatewayUrl || DEFAULT_GATEWAY).trim().replace(/\/+$/, "");
  const wsBase = base.replace(/^http:/i, "ws:").replace(/^https:/i, "wss:");
  const tokenParam = localKey ? `?token=${encodeURIComponent(localKey.trim())}` : "";
  const url = `${wsBase}/_apx/webchat/ws${tokenParam}`;

  try {
    ws = new WebSocket(url);
  } catch {
    scheduleReconnect();
    return;
  }

  ws.onopen = () => {
    wsConnected = true;
    reconnectDelayMs = 1500;
    updateBadge("ON", "#16a34a");
    sendWS({
      type: "hello",
      version: EXT_VERSION,
      sites: Object.keys(SITE_HOME),
    });
    refreshAllSiteModels().catch(() => {});
  };

  ws.onmessage = (ev) => {
    let msg;
    try {
      msg = JSON.parse(ev.data);
    } catch {
      return;
    }
    handleGatewayMessage(msg);
  };

  ws.onclose = () => {
    wsConnected = false;
    ws = null;
    updateBadge("OFF", "#dc2626");
    scheduleReconnect();
  };

  ws.onerror = () => {
    // onclose will handle cleanup and reconnect.
  };
}

function scheduleReconnect() {
  if (reconnectTimer) return;
  reconnectTimer = setTimeout(() => {
    reconnectTimer = null;
    reconnectDelayMs = Math.min(reconnectDelayMs * 1.5, 15000);
    connectWS();
  }, reconnectDelayMs);
}

function sendWS(obj) {
  if (ws && ws.readyState === WebSocket.OPEN) {
    ws.send(JSON.stringify(obj));
  }
}

function updateBadge(text, color) {
  chrome.action.setBadgeText({ text }).catch(() => {});
  chrome.action.setBadgeBackgroundColor({ color }).catch(() => {});
}

async function handleGatewayMessage(msg) {
  switch (msg.type) {
    case "list_models":
      await handleListModels(msg);
      break;
    case "run_turn":
      await handleRunTurn(msg);
      break;
    case "cancel_turn": {
      const port = activePorts.get(msg.turn_id);
      if (port) {
        try {
          port.postMessage({ type: "cancel_turn", turn_id: msg.turn_id });
        } catch {}
      }
      break;
    }
    case "ping":
      sendWS({ type: "pong" });
      break;
  }
}

async function refreshAllSiteModels() {
  for (const site of Object.keys(SITE_HOME)) {
    const tab = await findAnyTabForSite(site);
    if (!tab) continue;
    try {
      const resp = await chrome.tabs.sendMessage(tab.id, { type: "list_models", site });
      if (resp?.models?.length) {
        sendWS({ type: "models_update", site, models: resp.models });
      }
    } catch {
      // Content script may not be ready yet.
    }
  }
}

async function handleListModels(msg) {
  const site = msg.site;
  try {
    const tab = await findAnyTabForSite(site);
    if (!tab) {
      sendWS({ type: "list_models_result", request_id: msg.request_id, site, models: [] });
      return;
    }
    const resp = await chrome.tabs.sendMessage(tab.id, { type: "list_models", site });
    sendWS({
      type: "list_models_result",
      request_id: msg.request_id,
      site,
      models: resp?.models || [],
      error: resp?.error || "",
    });
  } catch (err) {
    sendWS({
      type: "list_models_result",
      request_id: msg.request_id,
      site,
      error: String(err?.message || err),
    });
  }
}

async function handleRunTurn(msg) {
  const { turn_id, thread_id, site, model, effort, remote_url, tab_id, title_hint, prompt, attachments, is_new } = msg;
  if (!SITE_HOME[site]) {
    sendWS({
      type: "turn_error",
      turn_id,
      error_code: "unsupported_site",
      error: `No browser adapter installed for site "${site}".`,
    });
    return;
  }

  let tab;
  try {
    tab = await ensureTabForThread({ site, tabId: tab_id, remoteUrl: remote_url, isNew: is_new });
  } catch (err) {
    sendWS({
      type: "turn_error",
      turn_id,
      error_code: "tab_error",
      error: `Failed to open browser tab for ${site}: ${err?.message || err}`,
    });
    return;
  }

  let port;
  try {
    port = chrome.tabs.connect(tab.id, { name: `apx-turn-${turn_id}` });
  } catch (err) {
    sendWS({
      type: "turn_error",
      turn_id,
      error_code: "content_script_unavailable",
      error: `Content script not ready on ${site} tab (${err?.message || err}). Reload the tab and retry.`,
    });
    return;
  }

  activePorts.set(turn_id, port);

  let settled = false;
  port.onMessage.addListener(async (ev) => {
    if (ev.type === "stream_delta") {
      sendWS({ type: "stream_delta", turn_id, delta: ev.delta || "" });
    } else if (ev.type === "turn_done") {
      settled = true;
      activePorts.delete(turn_id);
      const finalUrl = ev.url || tab.url || "";
      const finalTitle = ev.title || title_hint || "";
      await saveThreadMapping(thread_id, { site, tabId: tab.id, remoteUrl: finalUrl, title: finalTitle });
      sendWS({
        type: "turn_done",
        turn_id,
        text: ev.text || "",
        remote_url: finalUrl,
        tab_id: tab.id,
        title: finalTitle,
      });
      try {
        port.disconnect();
      } catch {}
    } else if (ev.type === "turn_error") {
      settled = true;
      activePorts.delete(turn_id);
      if (ev.error_code === "needs_login" || ev.error_code === "captcha_required") {
        // Bring the tab to the user's attention so they can sign in or solve verification.
        chrome.tabs.update(tab.id, { active: true }).catch(() => {});
      }
      sendWS({
        type: "turn_error",
        turn_id,
        error_code: ev.error_code || "dom_error",
        error: ev.error || "Browser turn failed",
      });
      try {
        port.disconnect();
      } catch {}
    }
  });

  port.onDisconnect.addListener(() => {
    activePorts.delete(turn_id);
    if (!settled) {
      sendWS({
        type: "turn_error",
        turn_id,
        error_code: "tab_closed",
        error: "Browser tab was closed or navigated away during generation.",
      });
    }
  });

  port.postMessage({
    type: "run_turn",
    turn_id,
    thread_id,
    site,
    model,
    effort,
    title_hint,
    prompt,
    attachments: attachments || [],
    is_new,
  });
}

async function ensureTabForThread({ site, tabId, remoteUrl, isNew }) {
  const prefix = SITE_HOST_PREFIX[site];
  const home = SITE_HOME[site];

  if (!isNew && tabId) {
    try {
      const existing = await chrome.tabs.get(tabId);
      if (existing && existing.url && existing.url.startsWith(prefix)) {
        if (remoteUrl && existing.url !== remoteUrl) {
          await chrome.tabs.update(tabId, { url: remoteUrl });
          await waitForTabReady(tabId);
        }
        return existing;
      }
    } catch {
      // Tab no longer exists; fall through to remoteUrl recovery.
    }
  }

  if (!isNew && remoteUrl && remoteUrl.startsWith(prefix)) {
    const tabs = await chrome.tabs.query({ url: `${prefix}/*` });
    const match = tabs.find((t) => t.url === remoteUrl);
    if (match) {
      return match;
    }
    const created = await chrome.tabs.create({ url: remoteUrl, active: false });
    await waitForTabReady(created.id);
    return created;
  }

  const created = await chrome.tabs.create({ url: home, active: false });
  await waitForTabReady(created.id);
  return created;
}

async function findAnyTabForSite(site) {
  const prefix = SITE_HOST_PREFIX[site];
  if (!prefix) return null;
  const tabs = await chrome.tabs.query({ url: `${prefix}/*` });
  return tabs[0] || null;
}

function waitForTabReady(tabId, timeoutMs = 20000) {
  return new Promise((resolve, reject) => {
    const timer = setTimeout(() => {
      chrome.tabs.onUpdated.removeListener(onUpdated);
      resolve(); // proceed best-effort after timeout
    }, timeoutMs);

    function onUpdated(id, info) {
      if (id === tabId && info.status === "complete") {
        clearTimeout(timer);
        chrome.tabs.onUpdated.removeListener(onUpdated);
        // Brief settle delay for SPA hydration.
        setTimeout(resolve, 1200);
      }
    }
    chrome.tabs.onUpdated.addListener(onUpdated);
    chrome.tabs.get(tabId).then((t) => {
      if (t?.status === "complete") {
        clearTimeout(timer);
        chrome.tabs.onUpdated.removeListener(onUpdated);
        setTimeout(resolve, 500);
      }
    }).catch((err) => {
      clearTimeout(timer);
      chrome.tabs.onUpdated.removeListener(onUpdated);
      reject(err);
    });
  });
}

async function saveThreadMapping(threadId, info) {
  if (!threadId) return;
  const { threads = {} } = await chrome.storage.local.get("threads");
  threads[threadId] = { ...info, updatedAt: Date.now() };
  await chrome.storage.local.set({ threads });
}

// Connect immediately on worker wake.
connectWS();
