(() => {
  if (window.__plainoteClipperLoaded) return;
  window.__plainoteClipperLoaded = true;

  let enabled = true;
  let sending = false;
  let pendingSelection = null;
  let lastSentKey = "";
  let lastSentAt = 0;
  let toastTimer = null;

  let hostEl = null;
  let shadow = null;
  let btnEl = null;
  let toastEl = null;

  chrome.storage.local.get({ enabled: true }, (res) => {
    enabled = Boolean(res.enabled);
    if (!enabled) hideButton();
  });

  chrome.storage.onChanged.addListener((changes, area) => {
    if (area === "local" && changes.enabled) {
      enabled = Boolean(changes.enabled.newValue);
      if (!enabled) hideButton();
    }
  });

  function isEditableElement(node) {
    if (!node) return false;
    const el = node.nodeType === Node.ELEMENT_NODE ? node : node.parentElement;
    if (!el) return false;
    const tag = el.tagName;
    if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT") return true;
    if (el.isContentEditable) return true;
    return Boolean(el.closest && el.closest('[contenteditable="true"], [contenteditable=""], [role="textbox"]'));
  }

  function ensureUI() {
    if (hostEl && document.documentElement.contains(hostEl)) return;
    hostEl = document.createElement("div");
    hostEl.setAttribute("data-plainote-clipper", "1");
    hostEl.style.all = "initial";
    hostEl.style.position = "fixed";
    hostEl.style.zIndex = "2147483647";
    hostEl.style.top = "0";
    hostEl.style.left = "0";
    hostEl.style.width = "0";
    hostEl.style.height = "0";
    hostEl.style.pointerEvents = "none";

    shadow = hostEl.attachShadow({ mode: "closed" });
    const style = document.createElement("style");
    style.textContent = `
      .pn-btn {
        position: fixed;
        display: none;
        align-items: center;
        gap: 6px;
        padding: 5px 10px 5px 8px;
        border: 1px solid rgba(15, 23, 42, 0.14);
        border-radius: 999px;
        background: #ffffff;
        color: #111827;
        font: 500 12.5px/1.2 -apple-system, BlinkMacSystemFont, "Segoe UI", "Microsoft YaHei", sans-serif;
        box-shadow: 0 4px 14px rgba(0, 0, 0, 0.16);
        cursor: pointer;
        user-select: none;
        pointer-events: auto;
        transition: transform 0.1s ease, background 0.12s ease;
        white-space: nowrap;
      }
      .pn-btn:hover {
        background: #f3f4f6;
        transform: translateY(-1px);
      }
      .pn-btn:active {
        transform: translateY(0);
      }
      .pn-btn[data-busy="1"] {
        opacity: 0.7;
        cursor: wait;
      }
      .pn-dot {
        width: 8px;
        height: 8px;
        border-radius: 50%;
        background: #22c55e;
        flex: none;
      }
      .pn-toast {
        position: fixed;
        top: 18px;
        right: 18px;
        display: none;
        align-items: center;
        gap: 8px;
        max-width: 320px;
        padding: 9px 14px;
        border-radius: 10px;
        font: 500 13px/1.4 -apple-system, BlinkMacSystemFont, "Segoe UI", "Microsoft YaHei", sans-serif;
        color: #ffffff;
        background: #16a34a;
        box-shadow: 0 8px 24px rgba(0, 0, 0, 0.22);
        pointer-events: none;
        z-index: 2147483647;
      }
      .pn-toast[data-type="error"] {
        background: #dc2626;
      }
      @media (prefers-color-scheme: dark) {
        .pn-btn {
          background: #1f2937;
          color: #f9fafb;
          border-color: rgba(255, 255, 255, 0.16);
        }
        .pn-btn:hover {
          background: #374151;
        }
      }
    `;

    btnEl = document.createElement("button");
    btnEl.type = "button";
    btnEl.className = "pn-btn";
    btnEl.innerHTML = `<span class="pn-dot"></span><span>记入 Plainote</span>`;

    // Prevent browser from collapsing window selection on mousedown.
    btnEl.addEventListener("mousedown", (e) => {
      e.preventDefault();
      e.stopPropagation();
    });
    btnEl.addEventListener("click", (e) => {
      e.preventDefault();
      e.stopPropagation();
      if (pendingSelection) {
        submitClip(pendingSelection);
      }
    });

    toastEl = document.createElement("div");
    toastEl.className = "pn-toast";

    shadow.appendChild(style);
    shadow.appendChild(btnEl);
    shadow.appendChild(toastEl);
    (document.body || document.documentElement).appendChild(hostEl);
  }

  function hideButton() {
    pendingSelection = null;
    if (btnEl) {
      btnEl.style.display = "none";
      btnEl.removeAttribute("data-busy");
    }
  }

  function showToast(message, ok = true) {
    ensureUI();
    toastEl.textContent = message;
    toastEl.setAttribute("data-type", ok ? "ok" : "error");
    toastEl.style.display = "flex";
    if (toastTimer) clearTimeout(toastTimer);
    toastTimer = setTimeout(() => {
      if (toastEl) toastEl.style.display = "none";
    }, ok ? 2000 : 3200);
  }

  function showButtonNear(rect, mouseX, mouseY, payload) {
    ensureUI();
    pendingSelection = payload;
    btnEl.style.display = "inline-flex";

    const btnW = btnEl.offsetWidth || 120;
    const btnH = btnEl.offsetHeight || 30;
    const margin = 10;

    let x = rect && rect.width > 0 ? rect.right - btnW / 2 : mouseX;
    let y = rect && rect.height > 0 ? rect.bottom + 8 : mouseY + 12;

    if (y + btnH + margin > window.innerHeight) {
      y = (rect && rect.height > 0 ? rect.top - btnH - 8 : mouseY - btnH - 12);
    }
    x = Math.max(margin, Math.min(x, window.innerWidth - btnW - margin));
    y = Math.max(margin, Math.min(y, window.innerHeight - btnH - margin));

    btnEl.style.left = `${Math.round(x)}px`;
    btnEl.style.top = `${Math.round(y)}px`;
  }

  function getSelectionSnapshot() {
    const sel = window.getSelection();
    if (!sel || sel.isCollapsed || sel.rangeCount === 0) return null;
    const text = sel.toString().trim();
    if (text.length < 2) return null;
    if (isEditableElement(sel.anchorNode) || isEditableElement(sel.focusNode)) {
      return null;
    }
    const range = sel.getRangeAt(0);
    const rect = range.getBoundingClientRect();
    return {
      rect,
      payload: {
        text,
        title: document.title || "",
        url: window.location.href || "",
      },
    };
  }

  async function submitClip(payload) {
    if (sending) return;
    const dedupKey = `${payload.url}\0${payload.text}`;
    const now = Date.now();
    if (dedupKey === lastSentKey && now - lastSentAt < 3000) {
      hideButton();
      showToast("刚刚已导入过这段内容", true);
      return;
    }

    sending = true;
    if (btnEl) btnEl.setAttribute("data-busy", "1");

    try {
      const res = await chrome.runtime.sendMessage({
        type: "plainote-clip",
        payload,
      });
      if (res && res.ok) {
        lastSentKey = dedupKey;
        lastSentAt = Date.now();
        hideButton();
        const suffix = res.vaultName ? ` · ${res.vaultName}` : "";
        showToast(`已存入 Plainote${suffix}`, true);
      } else {
        hideButton();
        showToast((res && res.error) || "导入失败，请先启动 Plainote", false);
      }
    } catch (_) {
      hideButton();
      showToast("扩展通信异常，请刷新页面后重试", false);
    } finally {
      sending = false;
    }
  }

  document.addEventListener("mouseup", (e) => {
    if (!enabled || e.button !== 0) return;
    if (hostEl && e.target === hostEl) return;
    if (isEditableElement(e.target)) {
      hideButton();
      return;
    }
    const mouseX = e.clientX;
    const mouseY = e.clientY;
    // Defer one tick so double-click / triple-click selection settles.
    setTimeout(() => {
      if (!enabled) return;
      const snap = getSelectionSnapshot();
      if (!snap) {
        hideButton();
        return;
      }
      showButtonNear(snap.rect, mouseX, mouseY, snap.payload);
    }, 10);
  });

  document.addEventListener("mousedown", (e) => {
    if (hostEl && e.target === hostEl) return;
    hideButton();
  });

  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape") hideButton();
  });

  window.addEventListener("scroll", hideButton, { passive: true, capture: true });

  chrome.runtime.onMessage.addListener((msg) => {
    if (!msg || typeof msg !== "object") return;
    if (msg.type === "plainote-toast") {
      if (window === window.top) {
        showToast(msg.message || "", Boolean(msg.ok));
      }
    } else if (msg.type === "plainote-trigger-clip") {
      const sel = window.getSelection();
      const text = sel ? sel.toString().trim() : "";
      if (text.length > 0) {
        submitClip({
          text,
          title: document.title || "",
          url: window.location.href || "",
        });
      }
    }
  });
})();
