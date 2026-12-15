// Grok (grok.com) site adapter for apx-webchat.
window.__apxAdapter = (() => {
  const dom = window.__apxDom;

  const COMPOSER_SELECTORS = [
    'textarea[aria-label*="Ask Grok"]',
    'div[contenteditable="true"][role="textbox"]',
    "textarea",
  ];

  const SEND_SELECTORS = [
    'button[aria-label="Submit"]',
    'button[aria-label*="Send"]',
    'button[type="submit"]',
  ];

  const STOP_SELECTORS = [
    'button[aria-label*="Stop"]',
    'button[aria-label*="Cancel"]',
  ];

  const MODEL_BUTTON_SELECTORS = [
    'button[aria-label*="Model"]',
    'button[data-testid*="model"]',
  ];

  function slugifyModel(label) {
    return label
      .toLowerCase()
      .replace(/[^a-z0-9.+-]+/g, "-")
      .replace(/^-+|-+$/g, "");
  }

  async function listModels() {
    const btn = document.querySelector(MODEL_BUTTON_SELECTORS.join(","));
    if (!btn) {
      return [
        { id: "grok-4", display_name: "Grok 4" },
        { id: "grok-3", display_name: "Grok 3" },
      ];
    }
    const found = [];
    const seen = new Set();
    btn.click();
    await dom.sleep(300);
    for (const item of document.querySelectorAll('[role="menuitem"], [role="option"]')) {
      const text = (item.innerText || "").split("\n")[0].trim();
      if (!text || text.length > 48) continue;
      const id = slugifyModel(text);
      if (!id || seen.has(id)) continue;
      seen.add(id);
      found.push({ id, display_name: text });
    }
    document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    return found;
  }

  async function selectModel(modelId) {
    if (!modelId || modelId === "auto") return;
    const btn = document.querySelector(MODEL_BUTTON_SELECTORS.join(","));
    if (!btn) return;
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
    return Array.from(document.querySelectorAll(".response-content-markdown, .message-bubble .markdown, article"));
  }

  async function runTurn({ model, prompt, attachments, isNew, titleHint, onDelta, signal }) {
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
      isGenerating: () => Boolean(document.querySelector(STOP_SELECTORS.join(","))),
      onDelta,
      signal,
    });

    if (titleHint && !document.title.includes("[apx:")) {
      document.title = titleHint;
    }
    return { text, url: window.location.href, title: titleHint || document.title || "" };
  }

  return { id: "grok", listModels, runTurn };
})();
