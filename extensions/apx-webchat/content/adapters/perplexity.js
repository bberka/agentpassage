// Perplexity (perplexity.ai) site adapter for apx-webchat.
window.__apxAdapter = (() => {
  const dom = window.__apxDom;

  const COMPOSER_SELECTORS = [
    "#ask-input",
    'textarea[placeholder*="Ask"]',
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

  async function listModels() {
    return [
      { id: "sonar-pro", display_name: "Sonar Pro" },
      { id: "sonar-reasoning", display_name: "Sonar Reasoning" },
    ];
  }

  function assistantNodes() {
    return Array.from(document.querySelectorAll('.prose, [dir="auto"].break-words'));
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

  return { id: "perplexity", listModels, runTurn };
})();
