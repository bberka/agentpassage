// MiniMax (chat.minimax.io) site adapter for apx-webchat.
window.__apxAdapter = (() => {
  const dom = window.__apxDom;

  const COMPOSER_SELECTORS = [
    'textarea[placeholder*="MiniMax"]',
    'textarea[placeholder*="Message"]',
    'div[contenteditable="true"][role="textbox"]',
    "textarea",
  ];

  const SEND_SELECTORS = [
    'button[aria-label*="Send"]',
    'button[type="submit"]',
  ];

  const STOP_SELECTORS = [
    'button[aria-label*="Stop"]',
  ];

  async function listModels() {
    return [{ id: "minimax-m1", display_name: "MiniMax M1" }];
  }

  function assistantNodes() {
    return Array.from(document.querySelectorAll(".markdown-body, .message-content, [data-role='assistant']"));
  }

  async function runTurn({ prompt, attachments, titleHint, onDelta, signal }) {
    const blocker = dom.detectBlocker();
    if (blocker) {
      const err = new Error(blocker.message);
      err.code = blocker.code;
      throw err;
    }

    const composer = await dom.waitForAny(COMPOSER_SELECTORS, 15000, signal);
    const beforeCount = assistantNodes().length;

    if (attachments?.length) {
      await dom.attachFiles(attachments);
    }
    dom.setComposerText(composer, prompt);
    await dom.sleep(150);

    composer.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", code: "Enter", bubbles: true }));
    await dom.sleep(200);
    const sendBtn = document.querySelector(SEND_SELECTORS.join(","));
    if (sendBtn && !sendBtn.disabled) sendBtn.click();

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

  return { id: "minimax", listModels, runTurn };
})();
