// Gemini (gemini.google.com) site adapter for apx-webchat.
window.__apxAdapter = (() => {
  const dom = window.__apxDom;

  const COMPOSER_SELECTORS = [
    '.ql-editor[contenteditable="true"]',
    'rich-textarea [contenteditable="true"]',
    'div[contenteditable="true"][role="textbox"]',
  ];

  const SEND_SELECTORS = [
    'button.send-button',
    'button[aria-label="Send message"]',
    'button[aria-label*="Send"]',
  ];

  const STOP_SELECTORS = [
    'button[aria-label*="Stop"]',
    'button.stop-button',
    'mat-icon[fonticon="stop"]',
  ];

  const MODEL_BUTTON_SELECTORS = [
    'button[data-test-id="bard-mode-menu-button"]',
    'bard-mode-switcher button',
    'button[aria-label*="model" i]',
    'button[aria-label*="mode" i]',
  ];

  const OVERLAY_ITEM_SELECTORS = [
    '.cdk-overlay-pane [role="menuitemradio"]',
    '.cdk-overlay-pane [role="menuitem"]',
    '.cdk-overlay-pane [role="option"]',
    '.cdk-overlay-pane .bard-mode-list-button',
    '.cdk-overlay-pane button',
  ];

  const FALLBACK_ITEM_SELECTORS = [
    '[role="menuitemradio"]',
    '[role="menuitem"]',
    '[role="option"]',
    '.bard-mode-list-button',
  ];

  const MODEL_NAME_RE = /^(?:(?:gemini\s+)?\d+(?:\.\d+)?\s+(?:hydrogen|neon|carbon|flash(?: lite)?|pro|ultra)|auto|fast|thinking|flash|pro|ultra)$/i;
  const EFFORTS = ["low", "medium", "high"];
  let pickerTask = Promise.resolve();

  // Discovery and turns can land on the same tab. Keep their picker clicks
  // from closing or changing the menu while the other operation is using it.
  function withPicker(action) {
    const result = pickerTask.then(action);
    pickerTask = result.catch(() => {});
    return result;
  }

  function detectLoginNeeded() {
    if (window.location.hostname.includes("accounts.google.com")) {
      return {
        code: "needs_login",
        message: "Google sign-in required. Sign in on the Gemini tab, then retry.",
      };
    }
    const signIn = document.querySelector('a[href*="accounts.google.com/ServiceLogin"]');
    if (signIn && !document.querySelector(COMPOSER_SELECTORS.join(","))) {
      return {
        code: "needs_login",
        message: "Google sign-in required. Sign in on the Gemini tab, then retry.",
      };
    }
    return null;
  }

  function slugifyModel(label) {
    return label
      .toLowerCase()
      .replace(/[^a-z0-9.+-]+/g, "-")
      .replace(/^-+|-+$/g, "");
  }

  function isLockedMenuItem(item) {
    if (item.disabled || item.getAttribute("aria-disabled") === "true") {
      return true;
    }
    const aria = (item.getAttribute("aria-label") || "").toLowerCase();
    if (aria.includes("locked") || aria.includes("upgrade")) {
      return true;
    }
    const hasLockName = (value) => {
      const low = String(value || "").toLowerCase();
      if (!low.includes("lock")) return false;
      // Avoid matching unrelated class/text tokens like "block".
      return /\block\b|lock_|_lock|-lock|lock-|lockoutline|lockfilled|lockopen/.test(low);
    };
    if (hasLockName(aria)) {
      return true;
    }
    const icons = item.querySelectorAll("mat-icon, [data-mat-icon-name], [fonticon], svg, span, i");
    for (const ic of icons) {
      if (hasLockName(ic.getAttribute("fonticon")) ||
          hasLockName(ic.getAttribute("data-mat-icon-name")) ||
          hasLockName(ic.getAttribute("aria-label")) ||
          hasLockName((ic.textContent || "").trim())) {
        return true;
      }
    }
    return false;
  }

  function getCleanTextLines(item) {
    const walker = document.createTreeWalker(item, NodeFilter.SHOW_TEXT, {
      acceptNode(node) {
        return node.parentElement?.closest("mat-icon, svg, [aria-hidden='true']")
          ? NodeFilter.FILTER_REJECT
          : NodeFilter.FILTER_ACCEPT;
      },
    });
    const lines = [];
    while (walker.nextNode()) {
      const text = walker.currentNode.textContent.trim().replace(/\s+/g, " ");
      if (text) lines.push(text);
    }
    return lines;
  }

  function modelName(item) {
    return getCleanTextLines(item).find((line) => MODEL_NAME_RE.test(line));
  }

  function queryModelMenuItems() {
    const overlayItems = document.querySelectorAll(OVERLAY_ITEM_SELECTORS.join(","));
    const items = overlayItems.length ? overlayItems : document.querySelectorAll(FALLBACK_ITEM_SELECTORS.join(","));
    return Array.from(items).filter((item) => item.getClientRects().length > 0);
  }

  function thinkingMenu(items) {
    return items.find((item) => getCleanTextLines(item).some((line) => line.toLowerCase() === "thinking level"));
  }

  function effortItems(items) {
    const found = new Map();
    for (const item of items) {
      if (isLockedMenuItem(item)) continue;
      const effort = getCleanTextLines(item)[0]?.toLowerCase();
      if (EFFORTS.includes(effort)) found.set(effort, item);
    }
    return found;
  }

  async function openThinkingMenu(trigger) {
    if (!trigger || isLockedMenuItem(trigger)) return new Map();
    trigger.click();
    await dom.sleep(250);
    return effortItems(queryModelMenuItems());
  }

  async function closePicker(button) {
    const backdrops = document.querySelectorAll(".cdk-overlay-backdrop.cdk-overlay-backdrop-showing");
    if (backdrops.length) {
      for (const backdrop of backdrops) {
        try {
          backdrop.click();
        } catch {}
      }
    }
    // Also send Escape twice (closes submenu + parent menu if no backdrop matched).
    for (let i = 0; i < 2; i++) {
      const target = document.activeElement || button || document.body;
      target.dispatchEvent(new KeyboardEvent("keydown", {
        key: "Escape",
        code: "Escape",
        bubbles: true,
      }));
      await dom.sleep(80);
    }
    await dom.sleep(150);
  }

  async function listModels() {
    const button = document.querySelector(MODEL_BUTTON_SELECTORS.join(","));
    if (!button) return [];

    button.click();
    await dom.sleep(450);
    try {
      const items = queryModelMenuItems();
      const found = new Map();
      for (const item of items) {
        if (isLockedMenuItem(item)) continue;
        const name = modelName(item);
        if (!name) continue;
        const id = slugifyModel(name);
        found.set(id, { id, display_name: name });
      }
      if (!found.size) return [];

      const choices = await openThinkingMenu(thinkingMenu(items));
      const efforts = EFFORTS.filter((level) => choices.has(level));
      for (const model of found.values()) {
        if (efforts.length) model.efforts = efforts;
      }
      return [...found.values()];
    } finally {
      await closePicker(button);
    }
  }

  async function selectModel(button, modelId) {
    button.click();
    await dom.sleep(450);
    const target = queryModelMenuItems().find((item) => {
      if (isLockedMenuItem(item)) return false;
      const name = modelName(item);
      if (!name) return false;
      const id = slugifyModel(name);
      // Accept the saved IDs from older pickers that included a description.
      return modelId === id || modelId.endsWith("-" + id) || (id === "auto" && modelId === "autoadapts-to-your-needs");
    });
    if (!target) {
      await closePicker(button);
      throw new Error(`Gemini model "${modelId}" is unavailable in the web picker.`);
    }
    if (target.getAttribute("aria-checked") === "true" || target.getAttribute("aria-selected") === "true") {
      await closePicker(button);
      return;
    }
    target.click();
    await dom.sleep(250);
  }

  async function selectEffort(button, effort) {
    button.click();
    await dom.sleep(450);
    const choices = await openThinkingMenu(thinkingMenu(queryModelMenuItems()));
    const target = choices.get(effort);
    if (!target) {
      await closePicker(button);
      throw new Error(`Gemini thinking level "${effort}" is unavailable for the selected model.`);
    }
    target.click();
    await dom.sleep(250);
  }

  async function writePrompt(composer, prompt) {
    const text = prompt.replace(/\r\n?/g, "\n");
    // A native edit updates Quill's document and Gemini's form. A synthetic
    // paste or direct DOM assignment can leave the form holding the first line.
    const body = document.createElement("div");
    for (const line of text.split("\n")) {
      const paragraph = document.createElement("p");
      if (line) paragraph.textContent = line;
      else paragraph.appendChild(document.createElement("br"));
      body.appendChild(paragraph);
    }
    composer.focus();
    const selection = window.getSelection();
    const range = document.createRange();
    range.selectNodeContents(composer);
    selection.removeAllRanges();
    selection.addRange(range);
    if (!document.execCommand("insertHTML", false, body.innerHTML)) {
      throw new Error("Gemini rejected the prompt edit.");
    }
    await dom.sleep(200);

    // Quill renders one block per line, with an empty BR for blank lines.
    const actual = Array.from(composer.childNodes, (node) => node.textContent).join("\n");
    if (actual.replace(/\u00a0/g, " ") !== text.replace(/\u00a0/g, " ")) {
      throw new Error("Gemini kept only part of the prompt. Nothing was sent.");
    }
  }

  function responseNodes() {
    const nodes = document.querySelectorAll("model-response .model-response-text, message-content.model-response-text, model-response");
    return Array.from(nodes);
  }

  async function runTurn({ model, effort, prompt, attachments, titleHint, onDelta, signal }) {
    const login = detectLoginNeeded();
    if (login) {
      const err = new Error(login.message);
      err.code = login.code;
      throw err;
    }
    const blocker = dom.detectBlocker();
    if (blocker) {
      const err = new Error(blocker.message);
      err.code = blocker.code;
      throw err;
    }

    if (model || effort) {
      await withPicker(async () => {
        if (model) {
          const button = await dom.waitForAny(MODEL_BUTTON_SELECTORS, 5000, signal);
          await selectModel(button, model);
        }
        if (effort) {
          const button = await dom.waitForAny(MODEL_BUTTON_SELECTORS, 5000, signal);
          await selectEffort(button, effort);
        }
      });
    }

    const composer = await dom.waitForAny(COMPOSER_SELECTORS, 15000, signal);
    const beforeCount = responseNodes().length;

    if (attachments?.length) {
      await dom.attachFiles(attachments);
    }
    await writePrompt(composer, prompt);

    const sendBtn = await dom.waitForAny(
      SEND_SELECTORS.map((selector) => selector + ':not(:disabled):not([aria-disabled="true"])'),
      5000,
      signal,
    );
    sendBtn.click();

    const text = await dom.streamAssistantResponse({
      getLatestText: () => {
        const nodes = responseNodes();
        if (nodes.length <= beforeCount) return "";
        const last = nodes[nodes.length - 1];
        return (last.innerText || "").trim();
      },
      isGenerating: () => Boolean(document.querySelector(STOP_SELECTORS.join(","))),
      onDelta,
      signal,
    });

    if (titleHint && !document.title.includes("[apx:")) {
      document.title = titleHint;
    }

    return {
      text,
      url: window.location.href,
      title: titleHint || document.title || "",
    };
  }

  return { id: "gemini", listModels: () => withPicker(listModels), runTurn };
})();
