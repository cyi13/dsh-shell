import { Browser, Clipboard, Call, Events } from "/wails/runtime.js";

const $ = (id) => document.getElementById(id);
const isSettings = new URLSearchParams(location.search).has("settings");
$("settings").hidden = !isSettings;
$("splash").hidden = isSettings;
document.body.classList.toggle("settings-mode", isSettings);
if (isSettings) document.title = "DshShell 设置";

// IDs match the Wails ShellService bindings.
const M = {
  SSHHosts: 153702082, TestRemote: 3879143965, ReconnectRemote: 1338663710,
  GetStatus: 1868121791,
  RestartDsh: 2831811313,
  CheckUpdate: 3586644892,
  InstallUpdate: 3957093619,
  CheckShellUpdate: 155555368,
  InstallShellUpdate: 3500678637,
  OpenInBrowser: 4117313204,
  SaveConfig: 1910403504,
  VscodeDshSessionsDetected: 3397065383,
};
const call = (method, ...args) => Call.ByID(M[method], ...args);
const setText = (id, text) => {
  if ($(id).textContent !== text) $(id).textContent = text;
};
const setBadge = (id, text, tone) => {
  setText(id, text);
  $(id).dataset.tone = tone;
};
const address = (url) => {
  try { return new URL(url).origin; } catch { return "—"; }
};
const redact = (text) => text.replace(/([?&]token=)[^&\s"'<>]+/gi, "$1[已隐藏]");

let state;
let refreshing = false;
let action = "";
let baseline;
let saving = false;
const fieldsets = [...$("configForm").querySelectorAll("fieldset")];
const formatCheck = new Intl.DateTimeFormat("zh-CN", { month: "numeric", day: "numeric", hour: "2-digit", minute: "2-digit" });

function render() {
  const { dsh, update: upd } = state;
  const [status, tone] = dsh.running && dsh.url ? ["运行中", "good"]
    : dsh.running ? ["启动中", "pending"]
    : dsh.err ? ["启动失败", "error"] : ["未运行", "neutral"];
  if (!isSettings) {
    const ready = Boolean(dsh.running && dsh.url);
    setText("splashTitle", ready ? "DeepSeek Harness 已就绪" : "正在启动 DeepSeek Harness");
    setText("splashStatus", ready ? "若未自动跳转，请点击返回主界面。" : dsh.err ? "dsh 启动失败，请从菜单栏打开设置。" : "dsh 就绪后将自动打开主界面。");
    $("splashActions").hidden = !ready;
    return;
  }

  setBadge("dshStatus", status, tone);
  setText("dshPid", dsh.pid ? `PID ${dsh.pid}` : "");
  setText("dshVersion", upd.currentVersion || "—");
  setText("dshUrl", address(dsh.url));
  const lastCheck = Date.parse(upd.lastCheck);
  const hasChecked = Number.isFinite(lastCheck) && lastCheck > 0;
  const installing = action === "InstallUpdate" || upd.installing;
  const checking = action === "CheckUpdate" || upd.checking;
  const restarting = action === "RestartDsh";
  const [updateStatus, updateTone] = installing ? ["安装中", "pending"]
    : checking ? ["检查中", "pending"]
    : upd.lastError ? ["更新出错", "error"]
    : upd.updateAvailable ? ["有新版本", "good"]
    : hasChecked ? ["已是最新", "neutral"] : ["未检查", "neutral"];
  setBadge("updateStatus", updateStatus, updateTone);
  setText("updateLatest", upd.latestVersion || "—");
  setText("updateLastCheck", hasChecked ? formatCheck.format(lastCheck) : "—");
  $("btnOpen").disabled = !dsh.url;
  $("btnRestart").disabled = Boolean(action) || installing || saving;
  setText("btnRestart", restarting ? "重启中…" : "重启 dsh");
  $("btnCheck").disabled = Boolean(action) || installing || checking;
  setText("btnCheck", checking ? "检查中…" : "检查更新");
  $("btnInstall").hidden = !upd.updateAvailable && !installing;
  $("btnInstall").disabled = Boolean(action) || installing || checking || saving;
  setText("btnInstall", installing ? "安装中…" : "安装更新");
  const details = [upd.lastError, ...(upd.log || []).slice(-8)].filter(Boolean).join("\n");
  $("updateDetails").hidden = details === "";
  setText("log", redact(details));
  renderShellUpdate();
  if (!baseline && state.config) populateForm(state.config);
  renderRemote();
  updateSaveButton();
}

function renderShellUpdate() {
  const su = state.shellUpdate || {};
  const curVer = su.currentVersion || state.version || "";
  setText("shellVersion", curVer ? `v${curVer.replace(/^v/, "")}` : "—");
  setText("shellLatest", su.latestVersion ? `v${su.latestVersion.replace(/^v/, "")}` : "—");
  const lastCheck = Date.parse(su.lastCheck);
  const hasChecked = Number.isFinite(lastCheck) && lastCheck > 0;
  setText("shellLastCheck", hasChecked ? formatCheck.format(lastCheck) : "—");

  const checking = action === "CheckShellUpdate" || Boolean(su.checking);
  const downloading = Boolean(su.downloading);
  const installing = action === "InstallShellUpdate" || Boolean(su.installing);
  const ready = Boolean(su.readyToInstall);

  const [status, tone] = installing ? ["安装中", "pending"]
    : downloading ? [`下载中 ${su.progress || 0}%`, "pending"]
    : checking ? ["检查中", "pending"]
    : su.lastError ? ["更新出错", "error"]
    : ready ? ["待重启更新", "good"]
    : su.updateAvailable ? ["有新版本", "good"]
    : su.manualOnly ? ["需手动更新", "good"]
    : hasChecked ? ["已是最新", "neutral"] : ["未检查", "neutral"];
  setBadge("shellUpdateStatus", status, tone);

  const busy = Boolean(action) || checking || downloading || installing || saving;
  $("btnShellCheck").disabled = busy;
  setText("btnShellCheck", checking ? "检查中…" : "检查更新");

  const showInstall = Boolean(su.updateAvailable || downloading || installing || ready);
  $("btnShellInstall").hidden = !showInstall;
  $("btnShellInstall").disabled = busy || Boolean(state.update?.installing);
  setText("btnShellInstall", installing ? "安装中…"
    : downloading ? `下载中 ${su.progress || 0}%…`
    : ready ? "重启并更新" : "下载并更新");

  $("btnShellRelease").hidden = !su.releaseUrl;
  $("shellUpdateMsg").hidden = !su.lastError;
  if (su.lastError) {
    $("shellUpdateMsg").dataset.tone = "error";
    setText("shellUpdateMsg", redact(su.lastError));
  }
}

async function refresh() {
  if (refreshing) return;
  refreshing = true;
  try {
    state = await call("GetStatus");
    render();
  } catch {
    if (!isSettings) setText("splashStatus", "暂时无法读取服务状态，请从菜单栏查看设置。");
    else {
      setBadge("dshStatus", "连接失败", "error");
      if (!baseline) showConfigMessage("无法读取配置", "error");
    }
  } finally {
    refreshing = false;
  }
}

function readForm() {
  return {
    keepAwakeOnAC: $("keepAwakeOnAC").checked,
    remoteAccess: {
      enabled: $("remoteEnabled").checked, mode: $("remoteMode").value,
      domain: $("remoteDomain").value.trim().toLowerCase(),
      ssh: { host: $("sshHost").value.trim(), remotePort: Number($("sshPort").value) },
    },
    port: Number($("cfgPort").value),
    homeDir: $("cfgHome").value.trim(),
    dshBin: $("cfgBin").value.trim(),
    channel: $("cfgChannel").value,
    autoUpdate: $("cfgAutoUpdate").checked,
    updateIntervalHours: Number($("cfgInterval").value) || 6,
    closeToTray: $("cfgCloseToTray").checked,
    startMaximized: $("cfgStartMaximized").checked,
    syncVscodeURL: $("cfgSyncVscode").checked,
    postUpdateScript: $("cfgPostUpdate").value.trim(),
  };
}

function populateForm(cfg) {
  const remote = cfg.remoteAccess;
  $("keepAwakeOnAC").checked = Boolean(cfg.keepAwakeOnAC);
  $("remoteEnabled").checked = remote.enabled;
  $("remoteMode").value = remote.mode || "ssh";
  $("remoteDomain").value = remote.domain;
  $("sshHost").value = remote.ssh.host;
  $("sshPort").value = remote.ssh.remotePort || 13080;
  $("cfgPort").value = cfg.port ?? 0;
  $("cfgHome").value = cfg.homeDir || "";
  $("cfgBin").value = cfg.dshBin || "";
  $("cfgChannel").value = cfg.channel === "stable" ? "stable" : "alpha";
  $("cfgAutoUpdate").checked = cfg.autoUpdate !== false;
  $("cfgInterval").value = cfg.updateIntervalHours || 6;
  $("cfgCloseToTray").checked = cfg.closeToTray !== false;
  $("cfgStartMaximized").checked = cfg.startMaximized !== false;
  $("cfgSyncVscode").checked = Boolean(cfg.syncVscodeURL);
  $("cfgPostUpdate").value = cfg.postUpdateScript || "";
  baseline = readForm();
  for (const fieldset of fieldsets) fieldset.disabled = false;
  showConfigMessage("没有未保存的更改");
}

function isDirty() {
  return Boolean(baseline) && JSON.stringify(readForm()) !== JSON.stringify(baseline);
}

function updateSaveButton() {
  $("btnSaveCfg").disabled = !isDirty() || saving || action === "RestartDsh" || action === "InstallUpdate" || Boolean(state?.update.installing);
  setText("btnSaveCfg", saving ? "保存中…" : "保存配置");
}

function showConfigMessage(message, tone = "neutral") {
  $("cfgMsg").dataset.tone = tone;
  setText("cfgMsg", message);
}

async function saveConfig(event) {
  event.preventDefault();
  if ($("btnSaveCfg").disabled) return;
  const cfg = readForm();
  const old = baseline;
  saving = true;
  for (const fieldset of fieldsets) fieldset.disabled = true;
  showConfigMessage("正在保存配置…");
  render();
  try {
    // Read current extra arguments from the backend; this form does not edit them.
    const { config } = await call("GetStatus");
    await call("SaveConfig", { ...cfg, extraArgs: config.extraArgs || [] });
    baseline = cfg;
    const restartChanged = cfg.port !== old.port || cfg.homeDir !== old.homeDir || cfg.dshBin !== old.dshBin;
    showConfigMessage(restartChanged ? "配置已保存，dsh 正在应用服务设置。"
      : cfg.startMaximized !== old.startMaximized ? "配置已保存；最大化将在下次启动时生效。"
      : "配置已保存", "good");
  } catch (err) {
    showConfigMessage(redact(err.message || "保存失败，请检查配置"), "error");
  } finally {
    saving = false;
    for (const fieldset of fieldsets) fieldset.disabled = false;
    render();
    void refresh();
  }
}

function showActionError(message) {
  $("runtimeMsg").hidden = false;
  $("runtimeMsg").dataset.tone = "error";
  setText("runtimeMsg", message);
}

async function openInBrowser() {
  try { await call("OpenInBrowser"); } catch {
    if (isSettings) showActionError("无法打开浏览器。请重试或检查应用日志。");
    else setText("splashStatus", "无法打开浏览器，请从菜单栏重试。");
  }
}

async function runAction(method, failureMessage) {
  if (action || !state) return;
  action = method;
  $("runtimeMsg").hidden = true;
  render();
  try {
    await call(method);
  } catch {
    showActionError(failureMessage);
  } finally {
    await refresh();
    action = "";
    render();
  }
}

let remoteBusy = false;
function renderRemote() {
  const r = readForm().remoteAccess;
  const ssh = r.mode === "ssh";
  $("remoteFields").hidden = !r.enabled;
  $("awakeFields").hidden = !state.awakeStatus;
  setText("awakeStatus", `当前状态：${state.awakeStatus}`);
  $("remoteDomain").disabled = !r.enabled;
  $("sshFields").hidden = !ssh;
  $("sshHost").disabled = $("sshPort").disabled = !r.enabled || !ssh;
  $("remoteActions").hidden = !r.enabled || isDirty();
  $("remoteRetry").hidden = !ssh;
  const status = state.remoteStatus || "等待本地服务";
  setBadge("remoteStatus", status, status === "隧道已连接" ? "good" : /失败|错误|断开/.test(status) ? "error" : "neutral");
  setText("localTarget", `跟随本地服务：127.0.0.1:${state.dsh.port || "—"} · 退出桌面应用时断开`);
  setText("remoteURL", `https://${r.domain}`);
  for (const btn of $("remoteActions").querySelectorAll("button")) btn.disabled = remoteBusy || saving;
}
async function remoteAction(id) {
  if (remoteBusy || isDirty()) return;
  remoteBusy = true;
  renderRemote();
  const url = $("remoteURL").textContent;
  setText("remoteResult", "处理中…");
  try {
    let result = "";
    if (id === "remoteTest") result = await call("TestRemote");
    if (id === "remoteRetry") { await call("ReconnectRemote"); result = "已请求重新连接"; }
    if (id === "remoteCopy") { await Clipboard.SetText(url); result = "已复制地址"; }
    if (id === "remoteOpen") await Browser.OpenURL(url);
    setText("remoteResult", result);
  } catch (err) { setText("remoteResult", redact(err.message || "操作失败")); }
  finally { remoteBusy = false; await refresh(); renderRemote(); }
}

if (isSettings) {
  call("SSHHosts").then(hosts => {
    for (const host of hosts || []) $("sshHosts").append(new Option(host, host));
  }).catch(() => setText("remoteResult", "读取 SSH 别名失败，可手动输入"));
  for (const btn of $("remoteActions").querySelectorAll("button")) btn.onclick = () => remoteAction(btn.id);
  $("configForm").addEventListener("submit", saveConfig);
  $("configForm").addEventListener("input", () => {
    setText("remoteResult", "");
    renderRemote();
    showConfigMessage(isDirty() ? "有未保存的更改" : "没有未保存的更改");
    updateSaveButton();
  });
  $("btnOpen").addEventListener("click", openInBrowser);
  $("btnRestart").addEventListener("click", () => runAction("RestartDsh", "重启失败，请检查应用日志。"));
  $("btnCheck").addEventListener("click", () => runAction("CheckUpdate", "无法开始检查更新。"));
  $("btnInstall").addEventListener("click", () => runAction("InstallUpdate", "无法开始安装更新。"));
  $("btnShellCheck").addEventListener("click", () => runAction("CheckShellUpdate", "无法检查桌面端更新。"));
  $("btnShellInstall").addEventListener("click", () => runAction("InstallShellUpdate", "无法开始下载桌面端更新。"));
  $("btnShellRelease").addEventListener("click", () => {
    const url = state?.shellUpdate?.releaseUrl;
    if (url) void Browser.OpenURL(url);
  });
  document.addEventListener("keydown", (event) => {
    if (event.key === "Escape") Events.Emit("settings:close");
  });
  call("VscodeDshSessionsDetected").then((installed) => {
    setText("vscodeHint", installed ? "已检测到 dsh-sessions 扩展；dsh 就绪时同步。" : "未检测到 dsh-sessions 扩展，同步不会生效。");
  }).catch(() => {});
} else {
  // 历史导航可能直接恢复缓存文档，不会再次触发子进程就绪回调。
  const resume = () => Events.Emit("splash:resume");
  window.addEventListener("pageshow", (event) => {
    const navigation = performance.getEntriesByType("navigation")[0];
    if (event.persisted || navigation?.type === "back_forward" || navigation?.type === "reload") resume();
  });
  $("splashResume").addEventListener("click", resume);
  $("splashOpen").addEventListener("click", openInBrowser);
}
void refresh();
setInterval(refresh, 3000);
