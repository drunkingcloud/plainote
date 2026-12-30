const PORT_START = 19527;
const PORT_END = 19531;
const REQUEST_TIMEOUT_MS = 3000;
const PROBE_TIMEOUT_MS = 1200;

const DEFAULT_SETTINGS = {
  enabled: true,
  vaultKey: "",
  defaultTags: "",
  includeSource: true,
  customPort: 0,
  lastPort: PORT_START,
};

async function getSettings() {
  const stored = await chrome.storage.local.get(Object.keys(DEFAULT_SETTINGS));
  return { ...DEFAULT_SETTINGS, ...stored };
}

async function fetchWithTimeout(url, options = {}, timeoutMs = REQUEST_TIMEOUT_MS) {
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), timeoutMs);
  try {
    return await fetch(url, { ...options, signal: controller.signal });
  } finally {
    clearTimeout(timer);
  }
}

async function checkPort(port) {
  try {
    const resp = await fetchWithTimeout(
      `http://127.0.0.1:${port}/api/health`,
      { method: "GET", cache: "no-store" },
      PROBE_TIMEOUT_MS
    );
    if (!resp.ok) return null;
    const data = await resp.json();
    if (data && data.ok === true && data.app === "Plainote") {
      return { port, health: data };
    }
  } catch (_) {
    // Port unreachable or not Plainote.
  }
  return null;
}

async function discoverPlainote(settings) {
  if (settings.customPort && settings.customPort > 0) {
    const hit = await checkPort(settings.customPort);
    if (hit) return hit;
    return null;
  }

  // Fast path: check cached last successful port first.
  if (settings.lastPort >= PORT_START && settings.lastPort <= PORT_END) {
    const fast = await checkPort(settings.lastPort);
    if (fast) return fast;
  }

  // Probe the fixed port range concurrently.
  const candidates = [];
  for (let p = PORT_START; p <= PORT_END; p++) {
    if (p !== settings.lastPort) candidates.push(p);
  }
  const results = await Promise.all(candidates.map(checkPort));
  const found = results.find(Boolean);
  if (found) {
    await chrome.storage.local.set({ lastPort: found.port });
    return found;
  }
  return null;
}

async function getStatusAndVaults() {
  const settings = await getSettings();
  const found = await discoverPlainote(settings);
  if (!found) {
    return { connected: false, settings };
  }
  let vaults = [];
  try {
    const resp = await fetchWithTimeout(
      `http://127.0.0.1:${found.port}/api/vaults`,
      { method: "GET", cache: "no-store" },
      REQUEST_TIMEOUT_MS
    );
    if (resp.ok) {
      const data = await resp.json();
      if (Array.isArray(data.vaults)) {
        vaults = data.vaults;
      }
    }
  } catch (_) {
    // Non-fatal: health already succeeded.
  }
  return {
    connected: true,
    port: found.port,
    health: found.health,
    vaults,
    settings,
  };
}

async function clipToPlainote(payload) {
  const text = (payload.text || "").trim();
  if (!text) {
    return { ok: false, error: "未选中任何文本" };
  }

  const settings = await getSettings();
  const found = await discoverPlainote(settings);
  if (!found) {
    return { ok: false, error: "未连接到本地 Plainote，请先启动 Plainote" };
  }

  try {
    const resp = await fetchWithTimeout(
      `http://127.0.0.1:${found.port}/api/clip`,
      {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          "X-Plainote-Client": "chrome-clipper",
        },
        body: JSON.stringify({
          text,
          title: payload.title || "",
          url: payload.url || "",
          tags: settings.defaultTags || "",
          includeSource: Boolean(settings.includeSource),
          vaultKey: settings.vaultKey || "",
        }),
      },
      REQUEST_TIMEOUT_MS
    );

    const data = await resp.json().catch(() => ({}));
    if (!resp.ok || !data.ok) {
      return { ok: false, error: data.error || `导入失败 (HTTP ${resp.status})` };
    }
    return {
      ok: true,
      id: data.id,
      date: data.date,
      vaultName: data.vaultName || "",
      port: found.port,
    };
  } catch (err) {
    if (err && err.name === "AbortError") {
      return { ok: false, error: "连接本地 Plainote 超时，请检查是否正在运行" };
    }
    return { ok: false, error: "未连接到本地 Plainote，请先启动 Plainote" };
  }
}

function flashBadge(ok) {
  chrome.action.setBadgeText({ text: ok ? "OK" : "!" });
  chrome.action.setBadgeBackgroundColor({ color: ok ? "#16a34a" : "#dc2626" });
  setTimeout(() => {
    chrome.action.setBadgeText({ text: "" });
  }, 2200);
}

function setupContextMenu() {
  chrome.contextMenus.removeAll(() => {
    chrome.contextMenus.create({
      id: "plainote-clip-selection",
      title: "保存到 Plainote",
      contexts: ["selection"],
    });
  });
}

chrome.runtime.onInstalled.addListener(setupContextMenu);
chrome.runtime.onStartup.addListener(setupContextMenu);

chrome.contextMenus.onClicked.addListener(async (info, tab) => {
  if (info.menuItemId !== "plainote-clip-selection") return;
  const text = (info.selectionText || "").trim();
  if (!text) return;

  const res = await clipToPlainote({
    text,
    title: tab && tab.title ? tab.title : "",
    url: info.pageUrl || (tab && tab.url) || "",
  });

  flashBadge(res.ok);
  if (tab && typeof tab.id === "number") {
    chrome.tabs
      .sendMessage(tab.id, {
        type: "plainote-toast",
        ok: res.ok,
        message: res.ok
          ? `已存入 Plainote${res.vaultName ? " · " + res.vaultName : ""}`
          : res.error,
      })
      .catch(() => {
        // Restricted pages / PDF viewer cannot receive content script messages; badge already shown.
      });
  }
});

chrome.commands.onCommand.addListener(async (command) => {
  if (command !== "clip-selection") return;
  const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
  if (!tab || typeof tab.id !== "number") return;
  chrome.tabs.sendMessage(tab.id, { type: "plainote-trigger-clip" }).catch(() => {
    flashBadge(false);
  });
});

chrome.runtime.onMessage.addListener((msg, _sender, sendResponse) => {
  if (!msg || typeof msg !== "object") return;
  if (msg.type === "plainote-clip") {
    clipToPlainote(msg.payload || {}).then(sendResponse);
    return true;
  }
  if (msg.type === "plainote-status") {
    getStatusAndVaults().then(sendResponse);
    return true;
  }
});
