// Content script bridge connecting site adapters to background.js.
(() => {
  const adapter = window.__apxAdapter;
  if (!adapter) return;

  chrome.runtime.onMessage.addListener((msg, _sender, sendResponse) => {
    if (msg?.type === "list_models") {
      adapter
        .listModels()
        .then((models) => sendResponse({ models }))
        .catch((err) => sendResponse({ models: [], error: String(err?.message || err) }));
      return true;
    }
    return false;
  });

  chrome.runtime.onConnect.addListener((port) => {
    if (!port.name.startsWith("apx-turn-")) return;
    const ac = new AbortController();

    port.onDisconnect.addListener(() => ac.abort());
    port.onMessage.addListener(async (msg) => {
      if (msg?.type === "cancel_turn") {
        ac.abort();
        return;
      }
      if (msg?.type !== "run_turn") return;

      try {
        const res = await adapter.runTurn({
          model: msg.model,
          effort: msg.effort,
          prompt: msg.prompt,
          attachments: msg.attachments || [],
          isNew: Boolean(msg.is_new),
          titleHint: msg.title_hint || "",
          signal: ac.signal,
          onDelta: (delta) => {
            try {
              port.postMessage({ type: "stream_delta", delta });
            } catch {}
          },
        });
        port.postMessage({
          type: "turn_done",
          text: res.text || "",
          url: res.url || window.location.href,
          title: res.title || document.title || "",
        });
      } catch (err) {
        port.postMessage({
          type: "turn_error",
          error_code: err?.code || "dom_error",
          error: String(err?.message || err),
        });
      }
    });
  });
})();
