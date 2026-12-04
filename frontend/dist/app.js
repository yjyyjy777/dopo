// dopo 前端交互控制器 (对接 Wails Go Bindings)
(function () {
  const state = {
    devices: [],
    selectedSerials: new Set(),
    focusedSerial: "",
    currentApkPath: "",
    profiles: [],
    isRunning: false,
    pollTimer: null,
  };

  const el = (id) => document.getElementById(id);

  const CTA_DEFAULT_HTML = `
    <svg class="icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2"><polygon points="13 2 3 14 12 14 11 22 21 10 12 10 13 2"/></svg>
    <span>一键部署并激活</span>
  `;

  function appendLog(serial, level, message, timeStr) {
    const container = el("consoleLogContainer");
    if (!container) return;
    const now = timeStr || new Date().toTimeString().slice(0, 8);
    const row = document.createElement("div");
    row.className = "log-line";
    row.innerHTML = `
      <span class="log-time">[${escapeHtml(now)}]</span>
      <span class="log-serial">[${escapeHtml(serial || "SYSTEM")}]</span>
      <span class="log-msg level-${escapeHtml(level || "info")}">${escapeHtml(message)}</span>
    `;
    container.appendChild(row);
    container.scrollTop = container.scrollHeight;
  }

  function escapeHtml(str) {
    return String(str ?? "")
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;");
  }

  function setStatusText(elem, text, stateClass) {
    if (!elem) return;
    elem.textContent = text;
    elem.className = "status-text" + (stateClass ? ` ${stateClass}` : "");
  }

  function getBackend() {
    if (window.go && window.go.main && window.go.main.App) {
      return window.go.main.App;
    }
    return null;
  }

  // 初始化应用状态与配置
  async function initApp() {
    let api = getBackend();
    for (let i = 0; i < 60 && !api; i++) {
      await new Promise((r) => setTimeout(r, 50));
      api = getBackend();
    }
    if (!api) {
      appendLog("SYSTEM", "warn", "当前运行在浏览器预览模式，未检测到 Wails 后端绑定。");
      return;
    }

    // 同步原生 Windows 窗口标题栏主题
    if (api.SetWindowTheme) {
      api.SetWindowTheme(localStorage.getItem("dopo_theme_mode") || "auto");
    }

    // 注册后端实时事件监听
    if (window.runtime && window.runtime.EventsOn) {
      window.runtime.EventsOn("provision:log", (ev) => {
        if (ev) appendLog(ev.serial, ev.level, ev.message, ev.time);
      });
      window.runtime.EventsOn("apk:parsed", (meta) => {
        if (meta) applyApkMetadata(meta);
      });
    }

    try {
      const status = await api.GetStatus();
      if (status) {
        const verShort = (status.adbVersion || "OK").replace(/Android Debug Bridge version\s*/i, "ADB ");
        const lbl = el("adbStatusLabel") || el("adbStatusText");
        if (lbl) lbl.textContent = `${verShort} 就绪`;
        if (el("adbStatusText")) {
          el("adbStatusText").title = `${status.adbVersion || "ADB OK"}\n路径: ${status.adbPath || ""}`;
        }
        applySavedConfig(status.config);
      }
      appendLog("SYSTEM", "info", "dopo 引擎初始化完成，支持直接将自研 MDM .apk 拖入窗口自动解析。");
      appendLog("SYSTEM", "info", "接入 USB 线后：手机若弹出「USB 用途」菜单请选择【传输文件 (MTP)】（勿选仅充电）；弹出「允许 USB 调试」时请勾选【一律允许】并点击【允许】。");
      await refreshDevices();
    } catch (err) {
      appendLog("SYSTEM", "error", "初始化状态失败: " + err);
    }

    setupPolling();
  }

  function applySavedConfig(cfg) {
    if (!cfg) return;
    state.profiles = cfg.profiles || [];
    renderProfileSelect(cfg.activeProfileId);

    if (cfg.currentApkPath) {
      state.currentApkPath = cfg.currentApkPath;
      const parts = cfg.currentApkPath.split(/[\\/]/);
      el("apkFileNameDisplay").textContent = "已关联 APK: " + parts[parts.length - 1];
      el("apkMetaDisplay").textContent = cfg.currentApkPath;
      el("apkDropzone").classList.add("has-apk");
    }
    if (cfg.currentPackage) {
      el("inputPackageName").value = cfg.currentPackage;
    }
    if (cfg.currentReceiver) {
      el("inputComponentName").value = cfg.currentReceiver;
    }
    if (cfg.concurrency) {
      el("inputConcurrency").value = cfg.concurrency;
    }
    if (cfg.options) {
      setModeRadio(cfg.options.mode || "device-owner");
      el("inputUserId").value = cfg.options.userId ?? 0;
      if (el("chkAutoSolidifyDev")) {
        el("chkAutoSolidifyDev").checked = cfg.options.autoSolidifyDev !== false;
      }
      el("chkInstallApk").checked = !!cfg.options.installApk;
      el("chkAutoFreezeAccounts").checked = !!cfg.options.autoFreezeAccounts;
      el("chkAutoRemoveCloneUsers").checked = !!cfg.options.autoRemoveCloneUsers;
      el("chkGrantKeepAlive").checked = !!cfg.options.grantKeepAlive;
      el("chkGrantSecureSettings").checked = !!cfg.options.grantSecureSettings;
    }
  }

  function applyApkMetadata(meta) {
    if (!meta) return;
    state.currentApkPath = meta.filePath || "";
    el("apkFileNameDisplay").textContent = `${meta.fileName} (${meta.packageName})`;
    el("apkMetaDisplay").textContent = `版本: ${meta.versionName || "-"} (Code ${meta.versionCode || 0}) · TestOnly: ${meta.testOnly ? "是" : "否"} · ${meta.filePath}`;
    el("apkDropzone").classList.add("has-apk");

    if (meta.packageName) {
      el("inputPackageName").value = meta.packageName;
    }
    const datalist = el("receiverCandidatesList");
    datalist.innerHTML = "";
    if (Array.isArray(meta.adminReceivers) && meta.adminReceivers.length > 0) {
      meta.adminReceivers.forEach((comp) => {
        const opt = document.createElement("option");
        opt.value = comp;
        datalist.appendChild(opt);
      });
      el("inputComponentName").value = meta.adminReceivers[0];
    } else {
      appendLog("SYSTEM", "warn", "该 APK 中未解析到标准 BIND_DEVICE_ADMIN Receiver，请确认或手动填写组件名");
    }
  }

  function renderProfileSelect(activeId) {
    const sel = el("profileSelect");
    sel.innerHTML = `<option value="">-- 常用 MDM 模板 (${state.profiles.length}) --</option>`;
    state.profiles.forEach((p) => {
      const opt = document.createElement("option");
      opt.value = p.id;
      opt.textContent = `${p.name} (${p.componentName})`;
      if (p.id === activeId) opt.selected = true;
      sel.appendChild(opt);
    });
  }

  async function refreshDevices() {
    const api = getBackend();
    if (!api || state.isRunning) return;
    try {
      const list = await api.ListDevices();
      state.devices = Array.isArray(list) ? list : [];

      if (state.devices.length > 0 && state.selectedSerials.size === 0) {
        state.devices.forEach((d) => {
          if (d.state === "device") state.selectedSerials.add(d.serial);
        });
      }
      const currentSet = new Set(state.devices.map((d) => d.serial));
      for (const s of Array.from(state.selectedSerials)) {
        if (!currentSet.has(s)) state.selectedSerials.delete(s);
      }

      renderDeviceList();

      if (state.devices.length > 0) {
        const target = currentSet.has(state.focusedSerial) ? state.focusedSerial : state.devices[0].serial;
        if (target !== state.focusedSerial) {
          await inspectFocusedDevice(target);
        }
      } else {
        state.focusedSerial = "";
        el("doctorTargetSerial").textContent = "未选择设备";
        el("doctorQuickTools").style.display = "none";
      }
    } catch (err) {
      appendLog("SYSTEM", "error", "刷新设备列表失败: " + err);
    }
  }

  function renderDeviceList() {
    const container = el("deviceListContainer");
    el("deviceCountBadge").textContent = `${state.devices.length} 台`;

    if (state.devices.length === 0) {
      container.innerHTML = `
        <div class="empty-state">
          <div class="empty-icon-box">
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6"><rect x="5" y="2" width="14" height="20" rx="2"/><line x1="12" y1="18" x2="12.01" y2="18"/></svg>
          </div>
          <div class="empty-title">暂未检测到 Android 设备</div>
          <div class="empty-desc">请插上 USB 线并开启「USB 调试」：<br/>1. USB 用途弹窗选 <strong>「传输文件 (MTP)」</strong>（勿选仅充电）<br/>2. 调试授权弹窗勾选 <strong>「一律允许」</strong> 并点 <strong>「允许」</strong></div>
        </div>
      `;
      return;
    }

    container.innerHTML = "";
    state.devices.forEach((dev) => {
      const checked = state.selectedSerials.has(dev.serial);
      const focused = state.focusedSerial === dev.serial;
      const card = document.createElement("div");
      card.className = `device-card ${focused ? "focused" : ""}`;

      let ownerBadge = `<span class="badge badge-unowned">未激活 Owner</span>`;
      if (Array.isArray(dev.owners) && dev.owners.length > 0) {
        const o = dev.owners[0];
        ownerBadge = `<span class="badge badge-owner" title="${escapeHtml(o.componentName)}">${escapeHtml(o.type)}: ${escapeHtml(o.packageName)}</span>`;
      }
      if (dev.state !== "device") {
        ownerBadge = `<span class="badge badge-danger">状态: ${escapeHtml(dev.state)} · 待授权调试</span>`;
      }

      const userBadge = dev.userCount > 1
        ? `<span class="badge badge-warn">${dev.userCount} 用户(含分身)</span>`
        : `<span class="badge badge-unowned">单用户</span>`;

      const accBadge = dev.accountCount > 0
        ? `<span class="badge badge-warn">${dev.accountCount} 个账号</span>`
        : `<span class="badge badge-unowned">无账号</span>`;

      const crashBadge = dev.hasCrashLog
        ? `<span class="badge badge-danger">待恢复冻结账号</span>`
        : "";

      card.innerHTML = `
        <div class="device-card-top">
          <div class="device-title-group">
            <span class="device-name">${escapeHtml(dev.brand || "Android")} ${escapeHtml(dev.model || dev.serial)}</span>
            <span class="device-serial">${escapeHtml(dev.serial)}</span>
          </div>
          <label onclick="event.stopPropagation()" title="开启后纳入批量操作目标">
            <input type="checkbox" class="ui-switch ui-switch-sm dev-check" data-serial="${escapeHtml(dev.serial)}" ${checked ? "checked" : ""} />
          </label>
        </div>
        <div class="device-meta">
          Android ${escapeHtml(dev.androidVersion || "?")} (SDK ${dev.sdkVersion || "?"}) · ${escapeHtml(dev.romName || "AOSP")}
        </div>
        <div class="device-badges">
          ${ownerBadge}
          ${userBadge}
          ${accBadge}
          ${crashBadge}
        </div>
      `;

      const chk = card.querySelector(".dev-check");
      chk.addEventListener("change", (e) => {
        if (e.target.checked) {
          state.selectedSerials.add(dev.serial);
        } else {
          state.selectedSerials.delete(dev.serial);
        }
      });

      card.addEventListener("click", () => {
        inspectFocusedDevice(dev.serial);
      });

      container.appendChild(card);
    });
  }

  async function inspectFocusedDevice(serial) {
    state.focusedSerial = serial;
    renderDeviceList();
    el("doctorTargetSerial").textContent = serial;
    el("doctorQuickTools").style.display = "grid";

    const api = getBackend();
    if (!api) return;

    const box = el("doctorContent");
    box.innerHTML = `<div class="empty-state"><div class="empty-desc">正在对设备 ${escapeHtml(serial)} 执行环境预检...</div></div>`;

    try {
      const report = await api.InspectDevice(serial);
      if (!report || !Array.isArray(report.checks)) return;

      box.innerHTML = "";
      report.checks.forEach((item) => {
        const div = document.createElement("div");
        div.className = `check-card status-${escapeHtml(item.status)}`;
        div.innerHTML = `
          <div class="check-card-title">
            <span class="status-indicator"></span>
            <span>${escapeHtml(item.title)}</span>
          </div>
          <div class="check-card-detail">${escapeHtml(item.detail)}</div>
          ${item.suggestion ? `<div class="check-card-suggest">建议：${escapeHtml(item.suggestion)}</div>` : ""}
        `;
        box.appendChild(div);
      });
    } catch (err) {
      box.innerHTML = `<div class="empty-state"><div class="empty-desc">预检失败: ${escapeHtml(err)}</div></div>`;
    }
  }

  function setModeRadio(mode) {
    document.querySelectorAll(".mode-card").forEach((card) => {
      const m = card.getAttribute("data-mode");
      const radio = card.querySelector("input[type=radio]");
      if (m === mode) {
        card.classList.add("active");
        if (radio) radio.checked = true;
      } else {
        card.classList.remove("active");
        if (radio) radio.checked = false;
      }
    });
  }

  function getSelectedMode() {
    const checked = document.querySelector("input[name=provisionMode]:checked");
    return checked ? checked.value : "device-owner";
  }

  function setupPolling() {
    if (state.pollTimer) clearInterval(state.pollTimer);
    state.pollTimer = setInterval(() => {
      const chk = el("chkAutoRefresh");
      if (chk && chk.checked && !state.isRunning) {
        refreshDevices();
      }
    }, 4500);
  }

  // 绑定所有按钮事件
  document.addEventListener("DOMContentLoaded", () => {
    document.querySelectorAll(".mode-card").forEach((card) => {
      card.addEventListener("click", () => {
        setModeRadio(card.getAttribute("data-mode"));
      });
    });

    el("btnRefreshDevices").addEventListener("click", () => refreshDevices());

    el("btnSelectAll").addEventListener("click", () => {
      state.devices.forEach((d) => state.selectedSerials.add(d.serial));
      renderDeviceList();
    });

    el("btnSelectNone").addEventListener("click", () => {
      state.selectedSerials.clear();
      renderDeviceList();
    });

    // 选择本地 APK
    el("btnPickApk").addEventListener("click", async () => {
      const api = getBackend();
      if (!api) return;
      try {
        const meta = await api.SelectAndParseApk();
        if (meta) applyApkMetadata(meta);
      } catch (err) {
        appendLog("SYSTEM", "error", "解析 APK 失败: " + err);
      }
    });

    // 清除 APK 关联
    el("btnClearApk").addEventListener("click", () => {
      state.currentApkPath = "";
      el("apkFileNameDisplay").textContent = "未关联本地 APK（将直接激活手机内已安装的 MDM 应用）";
      el("apkMetaDisplay").textContent = "可随时点击右侧按钮重新选择 .apk，或将 .apk 拖入窗口";
      el("apkDropzone").classList.remove("has-apk");
      el("chkInstallApk").checked = false;
    });

    // 从当前选中手机扫描已装 AdminReceiver
    el("btnScanPhoneReceivers").addEventListener("click", async () => {
      const api = getBackend();
      if (!api) return;
      const target = state.focusedSerial || Array.from(state.selectedSerials)[0];
      if (!target) {
        appendLog("SYSTEM", "warn", "请先连接并选择一台设备后再扫描手机内应用组件");
        return;
      }
      try {
        const list = await api.ScanDeviceAdminReceivers(target);
        const datalist = el("receiverCandidatesList");
        datalist.innerHTML = "";
        if (Array.isArray(list) && list.length > 0) {
          list.forEach((comp) => {
            const opt = document.createElement("option");
            opt.value = comp;
            datalist.appendChild(opt);
          });
          el("inputComponentName").value = list[0];
          el("inputPackageName").value = list[0].split("/")[0];
        } else {
          appendLog(target, "warn", "未在手机内扫描到支持 DEVICE_ADMIN_ENABLED 的第三方组件");
        }
      } catch (err) {
        appendLog(target, "error", "扫描失败: " + err);
      }
    });

    // 模板切换与保存
    el("profileSelect").addEventListener("change", (e) => {
      const id = e.target.value;
      const found = state.profiles.find((p) => p.id === id);
      if (found) {
        state.currentApkPath = found.apkPath || "";
        el("inputPackageName").value = found.packageName || "";
        el("inputComponentName").value = found.componentName || "";
        if (found.apkPath) {
          el("apkFileNameDisplay").textContent = `模板 APK: ${found.name}`;
          el("apkMetaDisplay").textContent = found.apkPath;
          el("apkDropzone").classList.add("has-apk");
        }
        appendLog("SYSTEM", "info", `已切换至 MDM 模板: ${found.name} (${found.componentName})`);
      }
    });

    el("btnSaveProfile").addEventListener("click", async () => {
      const api = getBackend();
      if (!api) return;
      const comp = el("inputComponentName").value.trim();
      const pkg = el("inputPackageName").value.trim() || comp.split("/")[0];
      if (!comp) {
        appendLog("SYSTEM", "warn", "请先选择 APK 或填写 DeviceAdminReceiver 组件名后再保存模板");
        return;
      }
      const name = window.prompt("请输入该 MDM 配置模板的名称（如：生产版 MDM / 测试版 MDM）：", pkg || "自研 MDM");
      if (!name) return;
      const profiles = await api.SaveProfile({
        id: "",
        name: name.trim(),
        apkPath: state.currentApkPath,
        packageName: pkg,
        componentName: comp,
        testOnly: true,
      });
      state.profiles = profiles || [];
      renderProfileSelect(state.profiles[state.profiles.length - 1]?.id);
      appendLog("SYSTEM", "success", `已保存 MDM 模板: ${name}`);
    });

    el("btnDeleteProfile").addEventListener("click", async () => {
      const api = getBackend();
      const id = el("profileSelect").value;
      if (!api || !id) return;
      state.profiles = (await api.DeleteProfile(id)) || [];
      renderProfileSelect("");
      appendLog("SYSTEM", "info", "已删除选中的 MDM 模板");
    });

    // 核心：一键批量部署并激活 Owner
    el("btnRunBatchProvision").addEventListener("click", async () => {
      const api = getBackend();
      if (!api || state.isRunning) return;
      const serials = Array.from(state.selectedSerials);
      if (serials.length === 0) {
        appendLog("SYSTEM", "warn", "请在左侧至少勾选一台目标设备！");
        return;
      }
      const comp = el("inputComponentName").value.trim();
      const pkg = el("inputPackageName").value.trim() || comp.split("/")[0];
      if (!comp) {
        appendLog("SYSTEM", "warn", "请先选择自研 MDM APK 或填写 DeviceAdminReceiver 组件路径！");
        return;
      }

      state.isRunning = true;
      el("btnRunBatchProvision").disabled = true;
      el("btnRunBatchProvision").innerHTML = `<span>正在并发执行部署流水线...</span>`;

      try {
        const req = {
          serials,
          apkPath: state.currentApkPath,
          packageName: pkg,
          componentName: comp,
          concurrency: parseInt(el("inputConcurrency").value, 10) || 4,
          options: {
            mode: getSelectedMode(),
            userId: parseInt(el("inputUserId").value, 10) || 0,
            autoSolidifyDev: el("chkAutoSolidifyDev") ? el("chkAutoSolidifyDev").checked : true,
            installApk: el("chkInstallApk").checked,
            autoFreezeAccounts: el("chkAutoFreezeAccounts").checked,
            autoRemoveCloneUsers: el("chkAutoRemoveCloneUsers").checked,
            grantKeepAlive: el("chkGrantKeepAlive").checked,
            grantSecureSettings: el("chkGrantSecureSettings").checked,
          },
        };
        const results = await api.RunBatchProvision(req);
        const okCount = (results || []).filter((r) => r.success).length;
        appendLog("SYSTEM", okCount === serials.length ? "success" : "warn",
          `批量任务结束: 成功 ${okCount} / 总计 ${serials.length} 台`);
      } catch (err) {
        appendLog("SYSTEM", "error", "批量部署异常: " + err);
      } finally {
        state.isRunning = false;
        el("btnRunBatchProvision").disabled = false;
        el("btnRunBatchProvision").innerHTML = CTA_DEFAULT_HTML;
        await refreshDevices();
        if (state.focusedSerial) await inspectFocusedDevice(state.focusedSerial);
      }
    });

    // 未激活：解除 DO/PO / 解权并卸载
    async function handleDeprovision(uninstallAfter) {
      const api = getBackend();
      if (!api || state.isRunning) return;
      const serials = Array.from(state.selectedSerials);
      if (serials.length === 0) {
        appendLog("SYSTEM", "warn", "请先勾选目标设备");
        return;
      }
      const comp = el("inputComponentName").value.trim();
      state.isRunning = true;
      try {
        await api.DeprovisionDevices(serials, comp, uninstallAfter);
      } catch (err) {
        appendLog("SYSTEM", "error", "解绑操作异常: " + err);
      } finally {
        state.isRunning = false;
        await refreshDevices();
        if (state.focusedSerial) await inspectFocusedDevice(state.focusedSerial);
      }
    }

    el("btnDeprovisionOnly").addEventListener("click", () => handleDeprovision(false));
    el("btnDeprovisionUninstall").addEventListener("click", () => handleDeprovision(true));

    // 取消激活密码退管模式弹窗
    if (el("btnOpenCancelPwdModal")) {
      el("btnOpenCancelPwdModal").addEventListener("click", () => {
        el("cancelPwdModal").style.display = "flex";
      });
    }
    if (el("btnCloseCancelPwdModal")) {
      el("btnCloseCancelPwdModal").addEventListener("click", () => {
        el("cancelPwdModal").style.display = "none";
      });
    }
    if (el("btnFetchMdmInfo")) {
      el("btnFetchMdmInfo").addEventListener("click", async () => {
        const api = getBackend();
        const target = state.focusedSerial || Array.from(state.selectedSerials)[0];
        if (!api || !target) {
          window.alert("请先连接并勾选一台手机！");
          return;
        }
        el("btnFetchMdmInfo").disabled = true;
        el("btnFetchMdmInfo").textContent = "正在读取...";
        try {
          const pkg = el("inputPackageName").value.trim() || "com.cy.mdm";
          const info = await api.FetchMdmBindingInfo(target, pkg);
          if (info) {
            if (info.userName) el("inputBoundUser").value = info.userName;
            if (info.serverUrl) el("inputUemServerUrl").value = info.serverUrl;
            if (info.pageState === "login") {
              appendLog(target, "warn", "手机当前处于未登录的 LoginActivity，已读出账号名；如需查看「关于我们」服务器地址或输入取消激活密码，请先在手机上登录账号进入工作台。");
            }
          }
        } catch (err) {
          appendLog(target, "error", "读取 MDM 绑定信息失败: " + err);
        } finally {
          el("btnFetchMdmInfo").disabled = false;
          el("btnFetchMdmInfo").textContent = "从手机自动读取";
        }
      });
    }
    if (el("btnOpenUemBrowser")) {
      el("btnOpenUemBrowser").addEventListener("click", async () => {
        const api = getBackend();
        const url = el("inputUemServerUrl").value.trim();
        if (!url) {
          window.alert("请先点击「从手机自动读取」或手动填入 UEM 服务器地址");
          return;
        }
        if (api && api.OpenBrowserURL) await api.OpenBrowserURL(url);
      });
    }
    async function tryAutoFetchPassword() {
      const api = getBackend();
      if (!api || !api.TryAutoFetchUemCancelPassword) return false;
      const serverUrl = el("inputUemServerUrl").value.trim();
      const targetAccount = el("inputBoundUser").value.trim();
      const adminUser = el("inputUemAdminUser").value.trim() || "admin";
      const adminPass = el("inputUemAdminPass").value.trim() || "Cncy@1218";
      const statusEl = el("autoFetchStatusText");
      if (!serverUrl || !targetAccount) {
        setStatusText(statusEl, "请先完成第 1 步读取 UEM 服务器地址和绑定账号", "is-warn");
        return false;
      }
      el("btnTryAutoFetchPwd").disabled = true;
      el("btnTryAutoFetchPwd").textContent = "正在登录获取...";
      setStatusText(statusEl, "正在自动连接 UEM 后台...", "is-info");
      try {
        const targetSerial = state.focusedSerial || Array.from(state.selectedSerials)[0] || "";
        const res = await api.TryAutoFetchUemCancelPassword({
          serverUrl,
          adminUser,
          adminPass,
          targetAccount,
          deviceSerial: targetSerial,
          deviceModel: "",
        });
        if (res && res.success && res.cancelPassword) {
          el("inputCancelActivatePwd").value = res.cancelPassword;
          setStatusText(statusEl, "已获取密码：" + res.message, "is-ok");
          return true;
        } else {
          setStatusText(statusEl, res?.message || "自动获取失败，请改用浏览器手动查看", "is-warn");
          return false;
        }
      } catch (err) {
        setStatusText(statusEl, "获取异常: " + err, "is-err");
        return false;
      } finally {
        el("btnTryAutoFetchPwd").disabled = false;
        el("btnTryAutoFetchPwd").textContent = "自动获取密码";
      }
    }
    if (el("btnTryAutoFetchPwd")) {
      el("btnTryAutoFetchPwd").addEventListener("click", () => tryAutoFetchPassword());
    }
    if (el("btnRunFullAutoCancelFlow")) {
      el("btnRunFullAutoCancelFlow").addEventListener("click", async () => {
        const api = getBackend();
        const target = state.focusedSerial || Array.from(state.selectedSerials)[0];
        if (!api || !target) {
          window.alert("请先连接并勾选一台手机！");
          return;
        }
        el("btnRunFullAutoCancelFlow").disabled = true;
        try {
          if (!el("inputUemServerUrl").value.trim() || !el("inputBoundUser").value.trim()) {
            const pkg = el("inputPackageName").value.trim() || "com.cy.mdm";
            const info = await api.FetchMdmBindingInfo(target, pkg);
            if (info) {
              if (info.userName) el("inputBoundUser").value = info.userName;
              if (info.serverUrl) el("inputUemServerUrl").value = info.serverUrl;
            }
          }
          const ok = await tryAutoFetchPassword();
          if (ok && el("inputCancelActivatePwd").value.trim()) {
            el("btnExecuteCancelPwdDeprovision").click();
          }
        } finally {
          el("btnRunFullAutoCancelFlow").disabled = false;
        }
      });
    }
    if (el("btnExecuteCancelPwdDeprovision")) {
      el("btnExecuteCancelPwdDeprovision").addEventListener("click", async () => {
        const api = getBackend();
        const serials = Array.from(state.selectedSerials);
        if (!api || serials.length === 0) {
          window.alert("请先在左侧勾选目标设备！");
          return;
        }
        const cancelPwd = el("inputCancelActivatePwd").value.trim();
        if (!cancelPwd) {
          window.alert("请先填入从 UEM 管理后台获取的「取消激活密码」！");
          return;
        }
        const pkg = el("inputPackageName").value.trim() || "com.cy.mdm";
        const uninstallAfter = el("chkCancelUninstallAfter").checked;

        el("btnExecuteCancelPwdDeprovision").disabled = true;
        el("btnExecuteCancelPwdDeprovision").textContent = "正在自动输密取消激活并卸载...";
        state.isRunning = true;
        try {
          const results = await api.DeprovisionWithPassword(serials, pkg, cancelPwd, uninstallAfter);
          const okCount = (results || []).filter((r) => r.success).length;
          if (okCount === serials.length) {
            el("cancelPwdModal").style.display = "none";
          }
        } catch (err) {
          appendLog("SYSTEM", "error", "取消激活密码退管异常: " + err);
        } finally {
          state.isRunning = false;
          el("btnExecuteCancelPwdDeprovision").disabled = false;
          el("btnExecuteCancelPwdDeprovision").textContent = "开始自动输密取消激活并卸载";
          await refreshDevices();
          if (state.focusedSerial) await inspectFocusedDevice(state.focusedSerial);
        }
      });
    }

    // 右栏诊断快捷工具
    if (el("btnAutoRomSecurity")) {
      el("btnAutoRomSecurity").addEventListener("click", async () => {
        const api = getBackend();
        if (api && state.focusedSerial) {
          el("btnAutoRomSecurity").disabled = true;
          try {
            await api.AutoEnableRomSecurity(state.focusedSerial);
            await inspectFocusedDevice(state.focusedSerial);
          } finally {
            el("btnAutoRomSecurity").disabled = false;
          }
        }
      });
    }
    el("btnOpenDevSettings").addEventListener("click", async () => {
      const api = getBackend();
      if (api && state.focusedSerial) await api.OpenDeveloperSettings(state.focusedSerial);
    });
    el("btnOpenAccSettings").addEventListener("click", async () => {
      const api = getBackend();
      if (api && state.focusedSerial) await api.OpenAccountSettings(state.focusedSerial);
    });
    el("btnCleanUsers").addEventListener("click", async () => {
      const api = getBackend();
      if (api && state.focusedSerial) {
        await api.RemoveExtraUsers(state.focusedSerial);
        await inspectFocusedDevice(state.focusedSerial);
      }
    });
    el("btnRecoverAccounts").addEventListener("click", async () => {
      const api = getBackend();
      if (api && state.focusedSerial) {
        await api.RecoverFrozenAccounts(state.focusedSerial);
        await refreshDevices();
        await inspectFocusedDevice(state.focusedSerial);
      }
    });
    if (el("btnResetDevEnv")) {
      el("btnResetDevEnv").addEventListener("click", async () => {
        const api = getBackend();
        if (api && state.focusedSerial) {
          await api.ResetDevEnvironment(state.focusedSerial, false);
          await inspectFocusedDevice(state.focusedSerial);
        }
      });
    }

    // 顶部 ADB 与规则库操作
    if (el("btnOpenKnowledgeModal")) {
      el("btnOpenKnowledgeModal").addEventListener("click", async () => {
        el("knowledgeModal").style.display = "flex";
        await loadAndRenderKnowledgeBase();
      });
    }
    if (el("btnCloseKnowledgeModal")) {
      el("btnCloseKnowledgeModal").addEventListener("click", () => {
        el("knowledgeModal").style.display = "none";
      });
    }
    if (el("btnModalEditJson")) {
      el("btnModalEditJson").addEventListener("click", async () => {
        const api = getBackend();
        if (api && api.OpenRulesFile) await api.OpenRulesFile();
      });
    }
    if (el("btnLearnFromDevice")) {
      el("btnLearnFromDevice").addEventListener("click", async () => {
        const api = getBackend();
        const target = state.focusedSerial || Array.from(state.selectedSerials)[0];
        if (!api || !target) {
          appendLog("SYSTEM", "warn", "请先连接并选择一台设备后再执行智能嗅探学习");
          return;
        }
        el("btnLearnFromDevice").disabled = true;
        try {
          const rep = await api.LearnRulesFromDevice(target);
          await loadAndRenderKnowledgeBase();
          if (rep && Array.isArray(rep.newlyLearnedApps) && rep.newlyLearnedApps.length > 0) {
            window.alert(`成功从设备 ${rep.model} (${rep.serial}) 自动嗅探并新增 ${rep.newlyLearnedApps.length} 条冲突应用规则至 rules.json！`);
          } else if (rep) {
            window.alert(`扫描完成 (${rep.model})：共检测 ${rep.totalAuthServices} 个同步服务，当前设备所有冲突应用均已在知识库覆盖范围内。`);
          }
        } catch (err) {
          appendLog(target, "error", "嗅探学习失败: " + err);
        } finally {
          el("btnLearnFromDevice").disabled = false;
        }
      });
    }
    document.querySelectorAll(".tab-btn").forEach((btn) => {
      btn.addEventListener("click", () => {
        document.querySelectorAll(".tab-btn").forEach((b) => b.classList.remove("active"));
        document.querySelectorAll(".tab-pane").forEach((p) => (p.style.display = "none"));
        btn.classList.add("active");
        const targetPane = el(btn.getAttribute("data-tab"));
        if (targetPane) targetPane.style.display = "block";
      });
    });
    if (el("btnCaptureScreenNodes")) {
      el("btnCaptureScreenNodes").addEventListener("click", async () => {
        const api = getBackend();
        const target = state.focusedSerial || Array.from(state.selectedSerials)[0];
        if (!api || !target) {
          window.alert("请先连接并选中一台手机！");
          return;
        }
        const box = el("teachNodesContainer");
        box.innerHTML = `<div class="empty-state"><div class="empty-desc">正在抓拍设备 ${escapeHtml(target)} 当前屏幕控件...</div></div>`;
        try {
          const nodes = await api.CaptureScreenControls(target);
          renderCapturedNodesTable(target, nodes || []);
        } catch (err) {
          box.innerHTML = `<div class="empty-state"><div class="empty-desc">抓拍失败: ${escapeHtml(err)}</div></div>`;
        }
      });
    }
    if (el("btnEditRules")) {
      el("btnEditRules").addEventListener("click", async () => {
        const api = getBackend();
        if (api && api.OpenRulesFile) {
          await api.OpenRulesFile();
        }
      });
    }
    el("btnRestartAdb").addEventListener("click", async () => {
      const api = getBackend();
      if (api) {
        await api.RestartAdbServer();
        await refreshDevices();
      }
    });
    el("btnConnectWireless").addEventListener("click", async () => {
      const api = getBackend();
      const addr = el("wirelessAddrInput").value.trim();
      if (!api || !addr) return;
      await api.ConnectWirelessDevice(addr);
      await refreshDevices();
    });

    // 日志操作
    el("btnClearLogs").addEventListener("click", () => {
      el("consoleLogContainer").innerHTML = "";
    });
    el("btnCopyLogs").addEventListener("click", () => {
      const text = el("consoleLogContainer").innerText;
      navigator.clipboard.writeText(text);
      appendLog("SYSTEM", "info", "已将全部控制台日志复制到剪贴板");
    });

    initThemeController();
    initApp();
  });

  function initThemeController() {
    const mq = window.matchMedia("(prefers-color-scheme: light)");
    const savedMode = localStorage.getItem("dopo_theme_mode") || "auto";

    function applyTheme(mode) {
      localStorage.setItem("dopo_theme_mode", mode);
      let resolved = mode;
      if (mode === "auto") {
        resolved = mq.matches ? "light" : "dark";
      }
      document.documentElement.setAttribute("data-theme", resolved);

      document.querySelectorAll(".theme-btn").forEach((b) => {
        b.classList.toggle("active", b.getAttribute("data-theme-mode") === mode);
      });

      const api = getBackend();
      if (api && api.SetWindowTheme) {
        api.SetWindowTheme(mode);
      }
    }

    document.querySelectorAll(".theme-btn").forEach((btn) => {
      btn.addEventListener("click", () => {
        applyTheme(btn.getAttribute("data-theme-mode") || "auto");
      });
    });

    mq.addEventListener("change", () => {
      const cur = localStorage.getItem("dopo_theme_mode") || "auto";
      if (cur === "auto") applyTheme("auto");
    });

    applyTheme(savedMode);
  }

  async function loadAndRenderKnowledgeBase() {
    const api = getBackend();
    if (!api || !api.GetKnowledgeBase) return;
    try {
      const kb = await api.GetKnowledgeBase();
      if (!kb) return;
      el("kbMetaSummary").textContent = `版本: v${kb.schemaVersion || "2.0"} · 更新时间: ${kb.updatedAt || "-"} · 已收录 ${kb.romProfiles?.length || 0} 类 ROM 矩阵、${kb.knownAccountApps?.length || 0} 款冲突账号应用、${kb.mdmDeprovisionRules?.length || 0} 套 MDM 退管规则`;

      const romRows = (kb.romProfiles || []).map((r) => `
        <tr>
          <td><strong>${escapeHtml(r.name)}</strong><br/><span class="device-serial">${escapeHtml(r.id)}</span></td>
          <td>${(r.matchBrands || []).map((b) => `<span class="kb-tag">${escapeHtml(b)}</span>`).join("")}</td>
          <td>${(r.devSwitchKeywords || []).map((k) => `<span class="kb-tag">${escapeHtml(k)}</span>`).join("")}</td>
          <td>${(r.accountDeleteSteps || []).map((s) => `<span class="kb-tag">${escapeHtml(s)}</span>`).join(" → ")}</td>
          <td>${escapeHtml(r.adbSecurityNotes || "-")}</td>
        </tr>
      `).join("");
      el("tab-roms").innerHTML = `
        <table class="kb-table">
          <thead>
            <tr>
              <th style="width:190px;">定制系统 / ROM 名称</th>
              <th style="width:140px;">匹配品牌</th>
              <th style="width:210px;">开发者二级安全开关</th>
              <th style="width:210px;">同步账号移除点击流</th>
              <th>运维注意事项</th>
            </tr>
          </thead>
          <tbody>${romRows}</tbody>
        </table>
      `;

      const appRows = (kb.knownAccountApps || []).map((a) => {
        const badge = a.strategy === "VENDOR_CLOUD_MANUAL"
          ? `<span class="badge badge-warn">需手机端输密码退号</span>`
          : `<span class="badge badge-owner">全自动删同步项+冻结</span>`;
        return `
          <tr>
            <td><strong>${escapeHtml(a.appName)}</strong></td>
            <td><span class="kb-tag">${escapeHtml(a.packageName)}</span></td>
            <td>${(a.accountTypes || []).map((t) => `<span class="kb-tag">${escapeHtml(t)}</span>`).join("")}</td>
            <td>${escapeHtml(a.category)}</td>
            <td>${badge}</td>
            <td>${escapeHtml(a.reason)}</td>
          </tr>
        `;
      }).join("");
      el("tab-accounts").innerHTML = `
        <table class="kb-table">
          <thead>
            <tr>
              <th style="width:120px;">应用名称</th>
              <th style="width:170px;">包名 (Package)</th>
              <th style="width:180px;">AccountType 标识</th>
              <th style="width:140px;">分类</th>
              <th style="width:140px;">自动化处置策略</th>
              <th>处置原理与说明</th>
            </tr>
          </thead>
          <tbody>${appRows}</tbody>
        </table>
      `;

      const mdmRows = (kb.mdmDeprovisionRules || []).map((m) => `
        <tr>
          <td><strong>${escapeHtml(m.appName || m.packageName)}</strong><br/><span class="kb-tag">${escapeHtml(m.packageName)}</span></td>
          <td><span class="kb-tag">${escapeHtml(m.defaultReceiver || "-")}</span></td>
          <td>${(m.logoutNavigationTexts || []).map((n) => `<span class="kb-tag">${escapeHtml(n)}</span>`).join(" → ") || "-"}</td>
          <td>ID: ${(m.longPressResourceIds || []).map((id) => `<span class="kb-tag">${escapeHtml(id)}</span>`).join("")}<br/>文字: ${(m.longPressTextKeywords || []).map((k) => `<span class="kb-tag">${escapeHtml(k)}</span>`).join("")} (${m.longPressDurationMs}ms / 等待 ${m.postWaitMs}ms)</td>
          <td>${escapeHtml(m.description)}</td>
        </tr>
      `).join("");
      el("tab-mdm").innerHTML = `
        <table class="kb-table">
          <thead>
            <tr>
              <th style="width:180px;">MDM 应用与包名</th>
              <th style="width:220px;">默认 AdminReceiver</th>
              <th style="width:160px;">前置退登点击流</th>
              <th style="width:240px;">长按解绑触发器</th>
              <th>说明</th>
            </tr>
          </thead>
          <tbody>${mdmRows}</tbody>
        </table>
      `;
    } catch (err) {
      appendLog("SYSTEM", "error", "加载知识库失败: " + err);
    }
  }

  function renderCapturedNodesTable(serial, nodes) {
    const box = el("teachNodesContainer");
    if (!nodes || nodes.length === 0) {
      box.innerHTML = `<div class="empty-state"><div class="empty-desc">未提取到可交互控件，请确认手机屏幕处于亮屏解锁状态</div></div>`;
      return;
    }

    const rows = nodes.map((n, idx) => {
      const label = n.text || n.contentDesc || "";
      return `
        <tr>
          <td><strong>${escapeHtml(label || "(无文字)")}</strong></td>
          <td><span class="kb-tag">${escapeHtml(n.resourceId || "-")}</span></td>
          <td><span class="device-serial">${escapeHtml(n.packageName || "-")}</span><br/><span class="device-serial">${escapeHtml(n.className || "-")} (${n.centerX}, ${n.centerY})</span></td>
          <td>
            <div style="display:flex; gap:5px; flex-wrap:wrap;">
              ${label ? `<button class="btn btn-xs btn-subtle-primary teach-act" data-idx="${idx}" data-kind="confirm_btn">+ 设为弹窗确认按钮</button>` : ""}
              ${label ? `<button class="btn btn-xs btn-secondary teach-act" data-idx="${idx}" data-kind="account_delete_step">+ 设为删号步骤</button>` : ""}
              ${label ? `<button class="btn btn-xs btn-secondary teach-act" data-idx="${idx}" data-kind="dev_switch">+ 设为开发者开关</button>` : ""}
              <button class="btn btn-xs btn-subtle-amber teach-act" data-idx="${idx}" data-kind="mdm_long_press">+ 设为MDM长按解绑点</button>
            </div>
          </td>
        </tr>
      `;
    }).join("");

    box.innerHTML = `
      <table class="kb-table">
        <thead>
          <tr>
            <th style="width:200px;">控件文字 (Text / Desc)</th>
            <th style="width:230px;">Resource ID</th>
            <th style="width:210px;">所属包名 / 类名 / 坐标</th>
            <th>一键教学写入 rules.json</th>
          </tr>
        </thead>
        <tbody>${rows}</tbody>
      </table>
    `;

    box.querySelectorAll(".teach-act").forEach((btn) => {
      btn.addEventListener("click", async () => {
        const api = getBackend();
        const node = nodes[parseInt(btn.getAttribute("data-idx"), 10)];
        const kind = btn.getAttribute("data-kind");
        if (!api || !node) return;
        const txt = node.text || node.contentDesc || "";
        await api.TeachScreenRule(serial, kind, txt, node.resourceId || "");
        await loadAndRenderKnowledgeBase();
        btn.textContent = "已写入规则库";
        btn.disabled = true;
      });
    });
  }
})();
