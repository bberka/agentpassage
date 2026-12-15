// DeepSeek (chat.deepseek.com) site adapter for apx-webchat.
window.__apxAdapter = (() => {
  const dom = window.__apxDom;

  const COMPOSER_SELECTORS = [
    "#chat-input",
    'textarea[placeholder*="DeepSeek"]',
    'textarea[placeholder*="Message"]',
    "textarea",
  ];

  const SEND_SELECTORS = [
    'div[role="button"][aria-disabled="false"]',
    'button[aria-label*="Send"]',
    'button[type="submit"]',
  ];

  const STOP_SELECTORS = [
    'button[aria-label*="Stop"]',
    'div[role="button"][aria-label*="Stop"]',
  ];

  function detectLoginNeeded() {
    if (window.location.pathname.includes("/sign_in")) {
      return {
        code: "needs_login",
        message: "DeepSeek sign-in required. Sign in on the DeepSeek tab, then retry.",
      };
    }
    return null;
  }

  async function listModels() {
    return [
      { id: "deepseek-chat", display_name: "DeepSeek Chat" },
      { id: "deepseek-reasoner", display_name: "DeepSeek Reasoner (R1)" },
    ];
  }

  async function selectModel(modelId) {
    // DeepSeek toggles DeepThink (R1) via a pill button near the composer.
    const wantsReasoner = modelId && (modelId.includes("reasoner") || modelId.includes("r1"));
    const btns = Array.from(document.querySelectorAll('button, div[role="button"]'));
    const deepThinkBtn = btns.find((b) => /deepthink|r1/i.test(b.innerText || ""));
    if (!deepThinkBtn) return;
    const isActive =
      deepThinkBtn.getAttribute("aria-pressed") === "true" ||
      deepThinkBtn.className.toLowerCase().includes("active") ||
      deepThinkBtn.className.toLowerCase().includes("selected");
    if (Boolean(wantsReasoner) !== Boolean(isActive)) {
      deepThinkBtn.click();
      await dom.sleep(200);
    }
  }

  function assistantNodes() {
    return Array.from(document.querySelectorAll(".ds-markdown, .ds-markdown--block"));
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

    // Submit via Enter (most reliable on DeepSeek) or fallback Send button.
    composer.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", code: "Enter", bubbles: true }));
    await dom.sleep(200);
    if (composer.value && composer.value.trim()) {
      const sendBtn = document.querySelector(SEND_SELECTORS.join(","));
      if (sendBtn) sendBtn.click();
    }

    const text = await dom.streamAssistantResponse({
      getLatestText: () => {
        const nodes = assistantNodes();
        if (nodes.length <= beforeCount) return "";
        return (nodes[nodes.length - 1].innerText || "").trim();
      },
      isGenerating: () => Boolean(document.querySelector(STOP_SELECTORS.join(","))),
      onDelta,
      signal,
    });

    if (titleHint && !document.title.includes("[apx:")) {
      document.title = titleHint;
    }
    return { text, url: window.location.href, title: titleHint || document.title || "" };
  }

  return { id: "deepseek", listModels, runTurn };
})();
