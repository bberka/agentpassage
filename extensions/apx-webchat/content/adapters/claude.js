// Claude (claude.ai) site adapter for apx-webchat.
window.__apxAdapter = (() => {
  const dom = window.__apxDom;

  const COMPOSER_SELECTORS = [
    'div.ProseMirror[contenteditable="true"]',
    'div[contenteditable="true"][aria-label*="Claude"]',
    'div[contenteditable="true"][role="textbox"]',
  ];

  const SEND_SELECTORS = [
    'button[aria-label="Send message"]',
    'button[aria-label="Send Message"]',
    'button[type="submit"]',
  ];

  const STOP_SELECTORS = [
    'button[aria-label="Stop response"]',
    'button[aria-label*="Stop"]',
  ];

  const MODEL_BUTTON_SELECTORS = [
    'button[data-testid="model-selector-dropdown"]',
    'button[aria-label*="Model"]',
  ];

  function detectLoginNeeded() {
    if (window.location.pathname.startsWith("/login")) {
      return {
        code: "needs_login",
        message: "Claude sign-in required. Sign in on the Claude tab, then retry.",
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
    if (!btn) return [];
    const found = [];
    const seen = new Set();

    btn.click();
    await dom.sleep(300);
    const items = document.querySelectorAll('[role="menuitem"], [role="option"]');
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
      const cur = (btn.innerText || "").trim();
      if (cur) found.push({ id: slugifyModel(cur), display_name: cur });
    }
    return found;
  }

  async function selectModel(modelId) {
    if (!modelId || modelId === "auto") return;
    const btn = document.querySelector(MODEL_BUTTON_SELECTORS.join(","));
    if (!btn) return;
    const currentSlug = slugifyModel(btn.innerText || "");
    if (currentSlug && (currentSlug === modelId || currentSlug.includes(modelId))) return;

    btn.click();
    await dom.sleep(300);
    const items = Array.from(document.querySelectorAll('[role="menuitem"], [role="option"]'));
    const target = items.find((item) => {
      const slug = slugifyModel((item.innerText || "").split("\n")[0].trim());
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
    return Array.from(
      document.querySelectorAll('[data-is-streaming], .font-claude-message, [data-testid="chat-message-content"]')
    );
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
    sendBtn.click();

    const text = await dom.streamAssistantResponse({
      getLatestText: () => {
        const nodes = assistantNodes();
        if (nodes.length <= beforeCount) return "";
        return (nodes[nodes.length - 1].innerText || "").trim();
      },
      isGenerating: () =>
        Boolean(document.querySelector(STOP_SELECTORS.join(","))) ||
        Boolean(document.querySelector('[data-is-streaming="true"]')),
      onDelta,
      signal,
    });

    if (titleHint && !document.title.includes("[apx:")) {
      document.title = titleHint;
    }
    return { text, url: window.location.href, title: titleHint || document.title || "" };
  }

  return { id: "claude", listModels, runTurn };
})();
