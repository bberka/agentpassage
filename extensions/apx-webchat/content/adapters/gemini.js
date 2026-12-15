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
    'button[aria-label*="model"]',
  ];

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

  async function listModels() {
    const btn = document.querySelector(MODEL_BUTTON_SELECTORS.join(","));
    if (!btn) {
      return [];
    }
    const found = [];
    const seen = new Set();

    btn.click();
    await dom.sleep(300);
    const items = document.querySelectorAll('[role="menuitem"], [role="option"], .bard-mode-list-button');
    for (const item of items) {
      const text = (item.innerText || "").split("\n")[0].trim();
      if (!text || text.length > 48) continue;
      const id = slugifyModel(text);
      if (!id || seen.has(id)) continue;
      seen.add(id);
      found.push({ id, display_name: text });
    }
    document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    await dom.sleep(150);

    if (found.length === 0) {
      const current = (btn.innerText || "").trim();
      if (current) {
        found.push({ id: slugifyModel(current), display_name: current });
      }
    }
    return found;
  }

  async function selectModel(modelId) {
    if (!modelId || modelId === "auto") return;
    const btn = document.querySelector(MODEL_BUTTON_SELECTORS.join(","));
    if (!btn) return;

    const currentSlug = slugifyModel(btn.innerText || "");
    if (currentSlug && (currentSlug === modelId || currentSlug.includes(modelId))) {
      return;
    }

    btn.click();
    await dom.sleep(300);
    const items = Array.from(
      document.querySelectorAll('[role="menuitem"], [role="option"], .bard-mode-list-button')
    );
    const target = items.find((item) => {
      const label = (item.innerText || "").split("\n")[0].trim();
      const slug = slugifyModel(label);
      return slug === modelId || slug.includes(modelId) || modelId.includes(slug);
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
