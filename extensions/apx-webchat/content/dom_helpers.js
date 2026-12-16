// Shared DOM utilities for apx-webchat site adapters.
window.__apxDom = (() => {
  function sleep(ms) {
    return new Promise((r) => setTimeout(r, ms));
  }

  async function waitForAny(selectors, timeoutMs = 15000, signal = null) {
    const deadline = Date.now() + timeoutMs;
    while (Date.now() < deadline) {
      if (signal?.aborted) throw new Error("aborted");
      for (const sel of selectors) {
        const el = document.querySelector(sel);
        if (el) return el;
      }
      await sleep(200);
    }
    throw new Error(`Timed out waiting for element (${selectors.join(", ")})`);
  }

  function setComposerText(el, text) {
    const normalized = String(text ?? "").replace(/\r\n?/g, "\n");
    el.focus();
    if (el.tagName === "TEXTAREA" || el.tagName === "INPUT") {
      const proto = Object.getOwnPropertyDescriptor(
        el.tagName === "TEXTAREA" ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype,
        "value"
      );
      if (proto?.set) {
        proto.set.call(el, normalized);
      } else {
        el.value = normalized;
      }
      el.dispatchEvent(new Event("input", { bubbles: true }));
      el.dispatchEvent(new Event("change", { bubbles: true }));
      return;
    }

    // Contenteditable composer (ProseMirror / Quill / Slate).
    // Note: document.execCommand("insertText") truncates at the first "\n" in
    // Quill (.ql-editor on Gemini), so we verify full-length insertion and
    // prefer multi-line paste or explicit <p> blocks.
    const expectedLen = normalized.replace(/\s+/g, "").length;
    const insertedEnough = () => {
      const actualLen = (el.innerText || el.textContent || "").replace(/\s+/g, "").length;
      if (expectedLen === 0) return true;
      return actualLen >= Math.floor(expectedLen * 0.9);
    };

    const clearComposer = () => {
      const sel = window.getSelection();
      const range = document.createRange();
      range.selectNodeContents(el);
      sel.removeAllRanges();
      sel.addRange(range);
      document.execCommand("delete", false, null);
    };

    // 1. Try synthetic ClipboardEvent paste (handled natively by Quill, ProseMirror, Slate).
    clearComposer();
    try {
      const dt = new DataTransfer();
      dt.setData("text/plain", normalized);
      const pasteEvt = new ClipboardEvent("paste", {
        bubbles: true,
        cancelable: true,
        clipboardData: dt,
      });
      el.dispatchEvent(pasteEvt);
    } catch {
      // ClipboardEvent constructor unavailable; fall through.
    }
    if (insertedEnough()) {
      el.classList?.remove("ql-blank");
      el.dispatchEvent(new Event("input", { bubbles: true }));
      return;
    }

    // 2. For single-line text, execCommand("insertText") keeps SPA state synced.
    if (!normalized.includes("\n")) {
      clearComposer();
      document.execCommand("insertText", false, normalized);
      if (insertedEnough()) {
        return;
      }
    }

    // 3. Populate <p> blocks directly (matches Quill / ProseMirror DOM structure).
    el.innerHTML = "";
    const lines = normalized.split("\n");
    const frag = document.createDocumentFragment();
    for (const line of lines) {
      const p = document.createElement("p");
      if (line.length === 0) {
        p.appendChild(document.createElement("br"));
      } else {
        p.textContent = line;
      }
      frag.appendChild(p);
    }
    el.appendChild(frag);
    el.classList?.remove("ql-blank");
    el.dispatchEvent(new InputEvent("input", { bubbles: true, inputType: "insertFromPaste", data: normalized }));
    el.dispatchEvent(new Event("change", { bubbles: true }));
  }

  // Detects login walls, CAPTCHAs/Turnstile, or rate-limit banners.
  // Never attempts to bypass them — always returns a blocker code for human action.
  function detectBlocker() {
    if (
      document.querySelector('iframe[src*="challenges.cloudflare.com"]') ||
      document.querySelector('iframe[src*="recaptcha"]') ||
      document.querySelector('#cf-turnstile, .cf-turnstile')
    ) {
      return {
        code: "captcha_required",
        message: "Verification / CAPTCHA required. Complete it in the browser tab, then retry.",
      };
    }

    const bodyText = (document.body?.innerText || "").slice(0, 4000).toLowerCase();
    if (
      bodyText.includes("you've reached your limit") ||
      bodyText.includes("you have reached the current usage cap") ||
      bodyText.includes("too many requests in 1 hour") ||
      bodyText.includes("only one message at a time")
    ) {
      return {
        code: "rate_limited",
        message: "Web chat rate limit or concurrent generation limit reached.",
      };
    }
    return null;
  }

  // Streams incremental text deltas from a response element until generation stops.
  async function streamAssistantResponse({
    getLatestText,
    isGenerating,
    onDelta,
    signal,
    timeoutMs = 300000,
  }) {
    const start = Date.now();
    let prevText = "";
    let sawGenerating = false;
    let stableSince = 0;

    while (Date.now() - start < timeoutMs) {
      if (signal?.aborted) {
        throw new Error("aborted");
      }
      const blocker = detectBlocker();
      if (blocker) {
        const err = new Error(blocker.message);
        err.code = blocker.code;
        throw err;
      }

      const generating = Boolean(isGenerating());
      if (generating) {
        sawGenerating = true;
        stableSince = 0;
      }

      const current = getLatestText() || "";
      if (current.length > prevText.length && current.startsWith(prevText)) {
        const delta = current.slice(prevText.length);
        prevText = current;
        stableSince = 0;
        if (delta) onDelta(delta);
      } else if (current && current !== prevText) {
        // DOM reflow replaced text slightly; emit any net growth.
        if (current.length > prevText.length) {
          onDelta(current.slice(prevText.length));
        }
        prevText = current;
        stableSince = 0;
      }

      if (!generating && prevText.length > 0) {
        if (!stableSince) {
          stableSince = Date.now();
        } else if (Date.now() - stableSince >= (sawGenerating ? 900 : 1800)) {
          return prevText;
        }
      }

      await sleep(150);
    }

    if (prevText.length > 0) {
      return prevText;
    }
    throw new Error("Timed out waiting for web chat response");
  }

  // Uploads plain-text attachments via the page's <input type="file"> when
  // available (used for oversized tool results > max_tool_output_chars).
  async function attachFiles(attachments) {
    if (!Array.isArray(attachments) || attachments.length === 0) return false;
    const input = document.querySelector('input[type="file"]');
    if (!input) return false;
    try {
      const dt = new DataTransfer();
      for (const att of attachments) {
        const file = new File([att.content || ""], att.filename || "apx_tool_result.txt", {
          type: att.mime_type || "text/plain",
        });
        dt.items.add(file);
      }
      input.files = dt.files;
      input.dispatchEvent(new Event("input", { bubbles: true }));
      input.dispatchEvent(new Event("change", { bubbles: true }));
      await sleep(600);
      return true;
    } catch {
      return false;
    }
  }

  return { sleep, waitForAny, setComposerText, detectBlocker, streamAssistantResponse, attachFiles };
})();
