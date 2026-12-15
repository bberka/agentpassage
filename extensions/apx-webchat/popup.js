const statusEl = document.getElementById("status");
const gatewayInput = document.getElementById("gatewayUrl");
const keyInput = document.getElementById("localKey");
const threadList = document.getElementById("threadList");

function renderState(st) {
  if (!st) return;
  statusEl.textContent = st.connected ? "Connected" : "Disconnected";
  statusEl.className = "badge " + (st.connected ? "on" : "off");
  gatewayInput.value = st.gatewayUrl || "http://127.0.0.1:8787";
  keyInput.value = st.localKey || "";

  const entries = Object.entries(st.threads || {}).sort((a, b) => (b[1].updatedAt || 0) - (a[1].updatedAt || 0));
  if (entries.length === 0) {
    threadList.textContent = "None yet";
    return;
  }
  threadList.innerHTML = "";
  for (const [id, info] of entries.slice(0, 15)) {
    const row = document.createElement("div");
    row.className = "thread";
    const label = document.createElement("span");
    label.textContent = `${info.site}: ${info.title || id}`;
    label.title = info.remoteUrl || id;
    row.appendChild(label);

    const actions = document.createElement("div");
    actions.className = "thread-actions";

    if (typeof info.tabId === "number") {
      const btn = document.createElement("button");
      btn.className = "secondary";
      btn.textContent = "Open";
      btn.onclick = () => chrome.runtime.sendMessage({ type: "popup_focus_tab", tabId: info.tabId });
      actions.appendChild(btn);
    }

    const resetBtn = document.createElement("button");
    resetBtn.className = "danger";
    resetBtn.textContent = "Reset";
    resetBtn.title = "Forget saved tab so next turn starts fresh";
    resetBtn.onclick = () => {
      chrome.runtime.sendMessage({ type: "popup_forget_thread", threadId: id }, () => {
        chrome.runtime.sendMessage({ type: "popup_get_state" }, renderState);
      });
    };
    actions.appendChild(resetBtn);

    row.appendChild(actions);
    threadList.appendChild(row);
  }
}

chrome.runtime.sendMessage({ type: "popup_get_state" }, renderState);

document.getElementById("saveBtn").addEventListener("click", () => {
  chrome.runtime.sendMessage(
    {
      type: "popup_save_config",
      gatewayUrl: gatewayInput.value,
      localKey: keyInput.value,
    },
    () => {
      setTimeout(() => chrome.runtime.sendMessage({ type: "popup_get_state" }, renderState), 600);
    }
  );
});

document.getElementById("refreshBtn").addEventListener("click", () => {
  chrome.runtime.sendMessage({ type: "popup_refresh_models" });
});

document.getElementById("clearAllBtn").addEventListener("click", () => {
  chrome.runtime.sendMessage({ type: "popup_forget_all" }, () => {
    chrome.runtime.sendMessage({ type: "popup_get_state" }, renderState);
  });
});
