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

  const MODEL_NAME_RE = /\b(gemini|hydrogen|neon|carbon|flash|pro|ultra|fast|2\.\d|3\.\d|4)\b/i;
  const SUBMENU_ICON_RE = /(chevron_right|arrow_right|keyboard_arrow_right|navigate_next)/i;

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
    const icons = item.querySelectorAll("mat-icon, [data-mat-icon-name], [fonticon], svg");
    for (const ic of icons) {
      const name = (
        (ic.getAttribute("fonticon") || "") +
        " " +
        (ic.getAttribute("data-mat-icon-name") || "") +
        " " +
        (ic.getAttribute("aria-label") || "") +
        " " +
        (ic.textContent || "")
      ).toLowerCase();
      if (name.includes("lock")) {
        return true;
      }
    }
    return false;
  }

  function isSubmenuTrigger(item, lines) {
    if (item.getAttribute("aria-haspopup") === "menu" || item.getAttribute("aria-haspopup") === "true") {
      return true;
    }
    if (item.classList && item.classList.contains("mat-menu-item-submenu-trigger")) {
      return true;
    }
    const icons = item.querySelectorAll("mat-icon, [data-mat-icon-name], [fonticon]");
    for (const ic of icons) {
      const name = (
        (ic.getAttribute("fonticon") || "") +
        " " +
        (ic.getAttribute("data-mat-icon-name") || "") +
        " " +
        (ic.textContent || "")
      );
      if (SUBMENU_ICON_RE.test(name)) {
        return true;
      }
    }
    const joined = lines.join(" ").toLowerCase();
    if (joined.includes("thinking level")) {
      return true;
    }
    return false;
  }

  function getCleanTextLines(item) {
    const clone = item.cloneNode(true);
    for (const icon of clone.querySelectorAll("mat-icon, svg, [aria-hidden='true']")) {
      icon.remove();
    }
    // Walk text nodes instead of using innerText on a detached clone:
    // detached nodes have no CSS layout, so clone.innerText collapses sibling
    // <div>/<span> lines like "Everyday help" + "4 Hydrogen" into one string.
    const lines = [];
    const walker = document.createTreeWalker(clone, NodeFilter.SHOW_TEXT);
    let node;
    while ((node = walker.nextNode())) {
      const parts = (node.nodeValue || "")
        .split("\n")
        .map((s) => s.trim())
        .filter(Boolean);
      for (const p of parts) {
        lines.push(p);
      }
    }
    return lines;
  }

  function extractModelFromItem(item) {
    if (!item || item.offsetParent === null) return null;
    if (isLockedMenuItem(item)) return null;
    const lines = getCleanTextLines(item);
    if (lines.length === 0) return null;
    if (isSubmenuTrigger(item, lines)) return null;

    let displayName = "";
    if (lines.some((l) => l.toLowerCase() === "auto")) {
      displayName = "Auto";
    } else {
      const candidates = lines.filter((l) => MODEL_NAME_RE.test(l) && l.length <= 32);
      if (candidates.length === 0) {
        return null;
      }
      // Prefer the shortest matching text node (the model title/version rather than any subtitle).
      candidates.sort((a, b) => a.length - b.length);
      displayName = candidates[0];
    }

    if (!displayName || displayName.length > 32) return null;
    const id = slugifyModel(displayName);
    if (!id) return null;
    return { id, display_name: displayName, allText: lines.join(" ") };
  }

  function queryModelMenuItems() {
    const overlayItems = document.querySelectorAll(OVERLAY_ITEM_SELECTORS.join(","));
    if (overlayItems.length > 0) {
      return Array.from(overlayItems);
    }
    return Array.from(document.querySelectorAll(FALLBACK_ITEM_SELECTORS.join(",")));
  }

  async function listModels() {
    const btn = document.querySelector(MODEL_BUTTON_SELECTORS.join(","));
    if (!btn) {
      return [];
    }
    const found = [];
    const seen = new Set();

    btn.click();
    await dom.sleep(450);
    const items = queryModelMenuItems();
    for (const item of items) {
      const parsed = extractModelFromItem(item);
      if (!parsed || seen.has(parsed.id)) continue;
      seen.add(parsed.id);
      found.push({ id: parsed.id, display_name: parsed.display_name });
    }
    document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    await dom.sleep(150);

    if (found.length === 0) {
      const current = getCleanTextLines(btn)[0] || "";
      if (current && (current.toLowerCase() === "auto" || MODEL_NAME_RE.test(current))) {
        found.push({ id: slugifyModel(current), display_name: current });
      }
    }
    return found;
  }

  async function selectModel(modelId) {
    if (!modelId || modelId === "auto") return;
    const btn = document.querySelector(MODEL_BUTTON_SELECTORS.join(","));
    if (!btn) return;

    const currentSlug = slugifyModel(getCleanTextLines(btn)[0] || "");
    if (currentSlug && (currentSlug === modelId || currentSlug.includes(modelId) || modelId.endsWith("-" + currentSlug))) {
      return;
    }

    btn.click();
    await dom.sleep(450);
    const items = queryModelMenuItems();
    const target = items.find((item) => {
      const parsed = extractModelFromItem(item);
      if (!parsed) return false;
      const allSlug = slugifyModel(parsed.allText);
      return (
        parsed.id === modelId ||
        parsed.id.includes(modelId) ||
        modelId.includes(parsed.id) ||
        allSlug.includes(modelId)
      );
    });
    if (target) {
      target.click();
      await dom.sleep(250);
    } else {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    }
  }

  function responseNodes() {
    const nodes = document.querySelectorAll("model-response .model-response-text, message-content.model-response-text, model-response");
    return Array.from(nodes);
  }

  async function runTurn({ model, prompt, attachments, isNew, titleHint, onDelta, signal }) {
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

    if (isNew && model) {
      await selectModel(model);
    }

    const composer = await dom.waitForAny(COMPOSER_SELECTORS, 15000, signal);
    const beforeCount = responseNodes().length;

    if (attachments?.length) {
      await dom.attachFiles(attachments);
    }
    dom.setComposerText(composer, prompt);
    await dom.sleep(200);

    const sendBtn = await dom.waitForAny(SEND_SELECTORS, 5000, signal);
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

  return { id: "gemini", listModels, runTurn };
})();
