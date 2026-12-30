const statusPill = document.getElementById("statusPill");
const statusText = document.getElementById("statusText");
const offlineHint = document.getElementById("offlineHint");
const enabledToggle = document.getElementById("enabledToggle");
const sourceToggle = document.getElementById("sourceToggle");
const vaultSelect = document.getElementById("vaultSelect");
const tagsInput = document.getElementById("tagsInput");
const openBtn = document.getElementById("openBtn");

let connectedPort = null;
let tagsSaveTimer = null;

function renderVaultOptions(vaults, currentVault, savedVaultKey) {
  vaultSelect.innerHTML = "";
  const defaultOpt = document.createElement("option");
  defaultOpt.value = "";
  const curName = currentVault && currentVault.name ? `（${currentVault.name}）` : "";
  defaultOpt.textContent = `跟随 Plainote 当前库${curName}`;
  vaultSelect.appendChild(defaultOpt);

  let savedFound = savedVaultKey === "";
  for (const v of vaults || []) {
    const opt = document.createElement("option");
    opt.value = v.key;
    let label = v.name || v.key;
    if (v.missing) {
      label += "（路径失效）";
      opt.disabled = true;
    } else if (v.readOnly) {
      label += "（只读）";
      opt.disabled = true;
    }
    opt.textContent = label;
    if (v.key === savedVaultKey) savedFound = true;
    vaultSelect.appendChild(opt);
  }

  if (!savedFound && savedVaultKey) {
    const staleOpt = document.createElement("option");
    staleOpt.value = savedVaultKey;
    staleOpt.textContent = "已选库不可用（请重新选择）";
    vaultSelect.appendChild(staleOpt);
  }
  vaultSelect.value = savedVaultKey || "";
}

async function refresh() {
  const res = await chrome.runtime.sendMessage({ type: "plainote-status" });
  const settings = (res && res.settings) || {};

  enabledToggle.checked = settings.enabled !== false;
  sourceToggle.checked = settings.includeSource !== false;
  tagsInput.value = settings.defaultTags || "";

  if (res && res.connected) {
    connectedPort = res.port;
    statusPill.classList.add("ok");
    statusText.textContent = `已连接 :${res.port}`;
    offlineHint.style.display = "none";
    openBtn.style.display = "inline";
    renderVaultOptions(res.vaults, res.health && res.health.currentVault, settings.vaultKey || "");
  } else {
    connectedPort = null;
    statusPill.classList.remove("ok");
    statusText.textContent = "未启动";
    offlineHint.style.display = "block";
    openBtn.style.display = "none";
    renderVaultOptions([], null, settings.vaultKey || "");
  }
}

enabledToggle.addEventListener("change", () => {
  chrome.storage.local.set({ enabled: enabledToggle.checked });
});

sourceToggle.addEventListener("change", () => {
  chrome.storage.local.set({ includeSource: sourceToggle.checked });
});

vaultSelect.addEventListener("change", () => {
  chrome.storage.local.set({ vaultKey: vaultSelect.value });
});

tagsInput.addEventListener("input", () => {
  if (tagsSaveTimer) clearTimeout(tagsSaveTimer);
  tagsSaveTimer = setTimeout(() => {
    chrome.storage.local.set({ defaultTags: tagsInput.value.trim() });
  }, 200);
});

openBtn.addEventListener("click", () => {
  if (!connectedPort) return;
  const v = vaultSelect.value ? `/?v=${encodeURIComponent(vaultSelect.value)}` : "/";
  chrome.tabs.create({ url: `http://127.0.0.1:${connectedPort}${v}` });
});

refresh();
