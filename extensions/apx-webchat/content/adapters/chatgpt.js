// ChatGPT (chatgpt.com) site adapter for apx-webchat.
window.__apxAdapter = (() => {
  const dom = window.__apxDom;

  const COMPOSER_SELECTORS = [
    "#prompt-textarea",
    'div[contenteditable="true"][id="prompt-textarea"]',
    'textarea[name="prompt-textarea"]',
  ];

  const SEND_SELECTORS = [
    'button[data-testid="send-button"]',
    'button[aria-label="Send prompt"]',
    'button[aria-label="Send message"]',
  ];

  const STOP_SELECTORS = [
    'button[data-testid="stop-button"]',
    'button[aria-label="Stop streaming"]',
    'button[aria-label="Stop generating"]',
  ];

  const MODEL_BUTTON_SELECTORS = [
    'button[data-testid="model-switcher-dropdown-button"]',
    'button[aria-label*="Model selector"]',
  ];

  function detectLoginNeeded() {
    const loginBtn = document.querySelector('button[data-testid="login-button"]');
    if (loginBtn) {
      return {
        code: "needs_login",
        message: "ChatGPT sign-in required. Sign in on the ChatGPT tab, then retry.",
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

    // Open model menu briefly to inspect options.
    btn.click();
    await dom.sleep(300);
    const items = document.querySelectorAll('[role="menuitem"], [role="option"], [data-testid^="model-switcher-"]');
    for (const item of items) {
      const text = (item.innerText || "").split("\n")[0].trim();
      if (!text || text.length > 48) continue;
      const id = slugifyModel(text);
      if (!id || seen.has(id)) continue;
      seen.add(id);
      found.push({ id, display_name: text });
    }
    // Close menu.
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
      document.querySelectorAll('[role="menuitem"], [role="option"], [data-testid^="model-switcher-"]')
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

  function assistantNodes() {
    return Array.from(document.querySelectorAll('[data-message-author-role="assistant"]'));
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
    const beforeCount = assistantNodes().length;

    if (attachments?.length) {
      await dom.attachFiles(attachments);
    }
    dom.setComposerText(composer, prompt);
    await dom.sleep(150);

    const sendBtn = await dom.waitForAny(SEND_SELECTORS, 5000, signal);
    if (sendBtn.disabled) {
      await dom.sleep(300);
    }
    sendBtn.click();

    const text = await dom.streamAssistantResponse({
      getLatestText: () => {
        const nodes = assistantNodes();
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

  return { id: "chatgpt", listModels, runTurn };
})();
