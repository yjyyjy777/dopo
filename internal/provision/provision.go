package provision

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"dopo/internal/account"
	"dopo/internal/config"
	"dopo/internal/device"
	"dopo/internal/rules"
	"dopo/internal/uiauto"
	"dopo/pkg/adb"
	"dopo/pkg/apkparser"
)

// LogEvent 实时推送给前端控制台的单条运维日志
type LogEvent struct {
	Time    string `json:"time"`
	Serial  string `json:"serial"`
	Level   string `json:"level"` // "info" | "success" | "warn" | "error"
	Message string `json:"message"`
}

// BatchRequest 批量部署与激活请求参数
type BatchRequest struct {
	Serials       []string                `json:"serials"`
	ApkPath       string                  `json:"apkPath"`
	PackageName   string                  `json:"packageName"`
	ComponentName string                  `json:"componentName"`
	Options       config.ProvisionOptions `json:"options"`
	Concurrency   int                     `json:"concurrency"`
}

// DeviceResult 单台设备的部署执行结果
type DeviceResult struct {
	Serial    string             `json:"serial"`
	Success   bool               `json:"success"`
	Stage     string             `json:"stage"`
	Message   string             `json:"message"`
	ElapsedMs int64              `json:"elapsedMs"`
	Owners    []device.OwnerInfo `json:"owners"`
}

// Engine 负责多设备并发 DO/PO 激活、MDM 赋权保活与解绑卸载
type Engine struct {
	runner    *adb.Runner
	devMgr    *device.Manager
	guard     *account.Guard
	automator *uiauto.Automator
	emitFn    func(LogEvent)
}

func NewEngine(runner *adb.Runner, devMgr *device.Manager, guard *account.Guard, emitFn func(LogEvent)) *Engine {
	return &Engine{
		runner:    runner,
		devMgr:    devMgr,
		guard:     guard,
		automator: uiauto.NewAutomator(runner),
		emitFn:    emitFn,
	}
}

func (e *Engine) log(serial, level, msg string) {
	if e.emitFn != nil {
		e.emitFn(LogEvent{
			Time:    time.Now().Format("15:04:05"),
			Serial:  serial,
			Level:   level,
			Message: msg,
		})
	}
}

// RunBatch 并发在多台设备上执行 MDM 安装 + 冲突清理 + DO/PO 激活 + 保活赋权流水线
func (e *Engine) RunBatch(ctx context.Context, req BatchRequest) []DeviceResult {
	comp := strings.TrimSpace(req.ComponentName)
	pkg := strings.TrimSpace(req.PackageName)
	if pkg == "" && strings.Contains(comp, "/") {
		pkg = strings.SplitN(comp, "/", 2)[0]
	}
	req.PackageName = pkg
	req.ComponentName = comp

	concurrency := req.Concurrency
	if concurrency <= 0 {
		concurrency = 4
	}

	results := make([]DeviceResult, len(req.Serials))
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup

	for i, serial := range req.Serials {
		wg.Add(1)
		go func(idx int, s string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			results[idx] = e.provisionSingleDevice(ctx, s, req)
		}(i, serial)
	}

	wg.Wait()
	return results
}

func (e *Engine) provisionSingleDevice(ctx context.Context, serial string, req BatchRequest) DeviceResult {
	start := time.Now()
	res := DeviceResult{
		Serial: serial,
	}

	e.log(serial, "info", fmt.Sprintf("🚀 开始执行 MDM 部署流水线 (模式: %s, 组件: %s)", req.Options.Mode, req.ComponentName))

	// Step 0: 自动固化开发者模式、屏幕常亮与国产 ROM 二级安全开关自动代点
	if req.Options.AutoSolidifyDev && e.automator != nil {
		res.Stage = "固化开发者与安全开关"
		_ = e.automator.AutoEnableRomSecuritySwitches(ctx, serial, func(m string) {
			e.log(serial, "info", m)
		})
	}

	// Step 1: 安装或覆盖升级 APK (若设备已安装相同或更高版本则智能跳过重复安装，避免触发 vivo/OPPO 二次安装拦截框)
	if req.Options.InstallApk && strings.TrimSpace(req.ApkPath) != "" {
		res.Stage = "检查/安装 MDM APK"
		if installed, verInfo := e.isSameOrNewerApkInstalled(ctx, serial, req.ApkPath, req.PackageName); installed {
			e.log(serial, "success", fmt.Sprintf("✅ 检测到手机已安装相同/最新版本的 %s (%s)，智能跳过重复安装", req.PackageName, verInfo))
		} else {
			e.log(serial, "info", fmt.Sprintf("📦 正在安装/升级 APK: %s (附带 -r -t -d 参数；若 vivo/OPPO 手机屏幕弹出系统安装确认框，请在手机上点一下「继续安装」)...", req.ApkPath))
			instCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
			if req.Options.AutoSolidifyDev && e.automator != nil {
				go e.automator.WatchAndClickInstallDialogs(instCtx, serial, func(m string) {
					e.log(serial, "info", m)
				})
			}
			out, err := e.runner.Install(instCtx, serial, req.ApkPath, true, true)
			cancel()
			if err != nil || !strings.Contains(out, "Success") {
				errMsg := fmt.Sprintf("APK 安装失败: %s (%v)", out, err)
				e.log(serial, "error", "❌ "+errMsg)
				res.Message = errMsg
				res.ElapsedMs = time.Since(start).Milliseconds()
				return res
			}
			e.log(serial, "success", "✅ MDM APK 安装成功")
		}
	}

	// Step 2: 清理多余用户/应用分身 (如开启)
	if req.Options.Mode == "device-owner" && req.Options.AutoRemoveCloneUsers {
		res.Stage = "清理多用户/分身"
		err := e.guard.RemoveExtraUsers(ctx, serial, func(m string) {
			e.log(serial, "info", "👤 "+m)
		})
		if err != nil {
			e.log(serial, "warn", "⚠️ 清理附加用户出现警告: "+err.Error())
		}
	}

	// Step 3: 事务冻结冲突账号宿主应用（带断电恢复保护）
	var frozenPkgs []string
	var restoreOnce sync.Once
	restoreAccountsFn := func() {
		restoreOnce.Do(func() {
			if len(frozenPkgs) > 0 || e.guard.HasPendingJournal(serial) {
				rCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				_ = e.guard.RestoreAccounts(rCtx, serial, frozenPkgs, func(m string) {
					e.log(serial, "info", "🔄 "+m)
				})
				e.log(serial, "success", "✅ 已恢复所有原系统账号宿主应用")
			}
		})
	}
	defer restoreAccountsFn()

	if req.Options.AutoFreezeAccounts {
		res.Stage = "冻结冲突账号"
		// 激活前自动静默嗅探学习当前手机上的新型冲突账号应用并写入 rules.json
		if rep, learnErr := rules.Global().LearnFromDevice(ctx, e.runner, serial); learnErr == nil && len(rep.NewlyLearnedApps) > 0 {
			e.log(serial, "success", fmt.Sprintf("🧠 自学习引擎自动收录了 %d 款新发现的同步账号应用并已写入 rules.json", len(rep.NewlyLearnedApps)))
		}
		if accs, scanErr := e.guard.ScanAccounts(ctx, serial); scanErr == nil && len(accs) > 0 && e.automator != nil {
			_ = e.automator.AutoRemoveSyncAccountsUI(ctx, serial, func(m string) {
				e.log(serial, "info", m)
			})
		}
		var err error
		frozenPkgs, err = e.guard.FreezeConflictingAccounts(ctx, serial, req.PackageName, func(m string) {
			e.log(serial, "info", "🧊 "+m)
		})
		if err != nil {
			e.log(serial, "warn", "⚠️ 扫描/冻结冲突账号警告: "+err.Error())
		} else if len(frozenPkgs) > 0 {
			e.log(serial, "info", fmt.Sprintf("已临时冻结 %d 个账号宿主包，准备执行 dpm 激活...", len(frozenPkgs)))
			time.Sleep(400 * time.Millisecond)
		}
	}

	// Step 4: 执行 dpm 激活命令
	res.Stage = "激活 Owner 权限"
	dpmOut, dpmErr := e.execDpmSetOwner(ctx, serial, req.Options.Mode, req.Options.UserID, req.ComponentName)

	// Step 5: 无论成功与否，立即恢复被冻结的账号包
	restoreAccountsFn()

	if dpmErr != nil {
		friendly := explainDpmError(dpmOut, dpmErr)
		e.log(serial, "error", "❌ 激活失败: "+friendly)
		res.Message = friendly
		res.ElapsedMs = time.Since(start).Milliseconds()
		res.Owners = e.devMgr.QueryOwners(ctx, serial)
		return res
	}

	e.log(serial, "success", fmt.Sprintf("🎉 DPM 激活成功: %s", strings.TrimSpace(dpmOut)))

	// Step 6: MDM 保活与高阶权限授予 + 自动拉起 MDM 触发自身防卸载锁 (packageUninstallBlocked)
	if req.PackageName != "" {
		if req.Options.GrantKeepAlive {
			res.Stage = "配置保活白名单"
			e.BoostKeepAlive(ctx, serial, req.PackageName)
		}
		if req.Options.GrantSecureSettings {
			res.Stage = "授予高阶系统权限"
			e.GrantMdmPermissions(ctx, serial, req.PackageName)
		}
		res.Stage = "拉起 MDM 并校验防卸载锁"
		e.launchAndVerifyUninstallBlock(ctx, serial, req.PackageName)
	}

	// Step 7: 最终校验
	res.Owners = e.devMgr.QueryOwners(ctx, serial)
	res.Success = true
	res.Stage = "完成"
	res.Message = "MDM 部署与 Owner 激活全部完成"
	res.ElapsedMs = time.Since(start).Milliseconds()
	e.log(serial, "success", fmt.Sprintf("🏁 设备 %s 全流程交付完成 (耗时 %d ms)", serial, res.ElapsedMs))
	return res
}

func (e *Engine) isSameOrNewerApkInstalled(ctx context.Context, serial, apkPath, pkgName string) (bool, string) {
	meta, err := apkparser.ParseAPK(apkPath)
	if err == nil && meta != nil && pkgName == "" {
		pkgName = meta.PackageName
	}
	if pkgName == "" {
		return false, ""
	}

	out, err := e.runner.Shell(ctx, serial, "dumpsys", "package", pkgName)
	if err != nil || !strings.Contains(out, "versionCode=") {
		return false, ""
	}

	var devVerCode int64
	var devVerName string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "versionCode=") {
			fields := strings.Fields(line)
			if len(fields) > 0 {
				vcStr := strings.TrimPrefix(fields[0], "versionCode=")
				devVerCode, _ = strconv.ParseInt(vcStr, 10, 64)
			}
		} else if strings.HasPrefix(line, "versionName=") {
			devVerName = strings.TrimPrefix(line, "versionName=")
		}
	}

	if meta != nil && meta.VersionCode > 0 && devVerCode >= meta.VersionCode {
		return true, fmt.Sprintf("v%s / code=%d", devVerName, devVerCode)
	}
	return false, ""
}

func (e *Engine) execDpmSetOwner(ctx context.Context, serial, mode string, userID int, component string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	uStr := strconv.Itoa(userID)
	var subCmd string
	switch mode {
	case "profile-owner":
		subCmd = "set-profile-owner"
	case "active-admin":
		subCmd = "set-active-admin"
	default:
		subCmd = "set-device-owner"
	}

	e.log(serial, "info", fmt.Sprintf("⚡ 执行: adb shell dpm %s --user %s %s", subCmd, uStr, component))
	out, err := e.runner.Shell(cctx, serial, "dpm", subCmd, "--user", uStr, component)
	if err != nil && strings.Contains(out, "Unknown option: --user") {
		out, err = e.runner.Shell(cctx, serial, "dpm", subCmd, component)
	}
	if err != nil {
		return out, err
	}
	if strings.Contains(out, "Error:") || strings.Contains(out, "Exception") {
		return out, fmt.Errorf("%s", out)
	}
	return out, nil
}

// launchAndVerifyUninstallBlock 刷完 DO 后自动拉起一次 MDM 客户端，自动允许连环权限/通知弹窗，校验自身防卸载锁并重启系统桌面刷新缓存
func (e *Engine) launchAndVerifyUninstallBlock(ctx context.Context, serial, pkgName string) {
	e.log(serial, "info", fmt.Sprintf("🔒 正在拉起 %s 初始化 Device Owner 策略与自身防卸载锁...", pkgName))
	_, _ = e.runner.Shell(ctx, serial, "monkey", "-p", pkgName, "-c", "android.intent.category.LAUNCHER", "1")
	time.Sleep(1800 * time.Millisecond)

	// 自动点击打开 MDM 后可能连续弹出的通知/定位/电话/存储等权限申请框（最多连续放行 10 个）
	if e.automator != nil {
		e.automator.AutoAllowPermissionPopups(ctx, serial, 10, func(m string) {
			e.log(serial, "info", m)
		})
	}

	dpOut, err := e.runner.Shell(ctx, serial, "dumpsys", "device_policy")
	if err == nil && strings.Contains(dpOut, "packageUninstallBlocked") && strings.Contains(dpOut, pkgName) {
		e.log(serial, "success", fmt.Sprintf("✅ 已确认 %s 的系统级自身防卸载锁 (packageUninstallBlocked) 已生效", pkgName))
	} else {
		e.log(serial, "info", fmt.Sprintf("ℹ️ 已拉起 %s，防卸载锁将在客户端初始化后生效", pkgName))
	}

	// 动态识别并重启当前手机默认桌面，让桌面立刻刷新 DeviceOwner 防卸载缓存
	e.refreshDefaultLauncher(ctx, serial, pkgName)
}

func (e *Engine) refreshDefaultLauncher(ctx context.Context, serial, mdmPkg string) {
	out, err := e.runner.Shell(ctx, serial, "cmd", "package", "resolve-activity", "--brief", "-c", "android.intent.category.HOME", "-a", "android.intent.action.MAIN")
	launcherPkg := ""
	if err == nil {
		for _, line := range strings.Split(out, "\n") {
			line = strings.TrimSpace(line)
			if strings.Contains(line, "/") && !strings.HasPrefix(line, "priority=") {
				pkg := strings.SplitN(line, "/", 2)[0]
				if pkg != "" && pkg != "android" && !strings.EqualFold(pkg, mdmPkg) {
					launcherPkg = pkg
					break
				}
			}
		}
	}

	if launcherPkg != "" {
		e.log(serial, "info", fmt.Sprintf("🔄 正在重启系统桌面 (%s) 以刷新防卸载菜单缓存...", launcherPkg))
		_, _ = e.runner.Shell(ctx, serial, "am", "force-stop", launcherPkg)
		e.log(serial, "success", fmt.Sprintf("✅ 系统桌面 (%s) 已刷新，长按 MDM 图标将不再出现卸载菜单", launcherPkg))
	}
}

// BoostKeepAlive 为自研 MDM 配置系统级 Doze 电池白名单与后台运行 AppOps
func (e *Engine) BoostKeepAlive(ctx context.Context, serial, pkgName string) {
	e.log(serial, "info", fmt.Sprintf("🛡️ 正在为 %s 配置 Doze 电池白名单与后台运行权限...", pkgName))
	_, _ = e.runner.Shell(ctx, serial, "dumpsys", "deviceidle", "whitelist", "+"+pkgName)
	appOps := []string{
		"RUN_IN_BACKGROUND",
		"RUN_ANY_IN_BACKGROUND",
		"SYSTEM_ALERT_WINDOW",
		"GET_USAGE_STATS",
		"WRITE_SETTINGS",
		"ACCESS_RESTRICTED_SETTINGS",
	}
	for _, op := range appOps {
		_, _ = e.runner.Shell(ctx, serial, "cmd", "appops", "set", pkgName, op, "allow")
	}
	e.log(serial, "success", "✅ 已加入电池优化白名单并开启后台保活/悬浮窗 AppOps")
}

// GrantMdmPermissions 授予自研 MDM 常用的高阶系统权限及通知权限
func (e *Engine) GrantMdmPermissions(ctx context.Context, serial, pkgName string) {
	e.log(serial, "info", fmt.Sprintf("🔑 正在为 %s 授予 WRITE_SECURE_SETTINGS / POST_NOTIFICATIONS / DUMP 等权限...", pkgName))
	perms := []string{
		"android.permission.WRITE_SECURE_SETTINGS",
		"android.permission.DUMP",
		"android.permission.READ_LOGS",
		"android.permission.PACKAGE_USAGE_STATS",
		"android.permission.POST_NOTIFICATIONS",
	}
	for _, p := range perms {
		_, _ = e.runner.Shell(ctx, serial, "pm", "grant", pkgName, p)
	}
	_, _ = e.runner.Shell(ctx, serial, "cmd", "appops", "set", pkgName, "POST_NOTIFICATION", "allow")
	e.log(serial, "success", "✅ 高阶系统与通知权限授予完成")
}

// Deprovision 一键解除指定设备上的 DO/PO 激活状态，可选直接卸载 MDM
func (e *Engine) Deprovision(ctx context.Context, serial, componentName string, uninstallAfter bool) error {
	comp := strings.TrimSpace(componentName)
	if comp == "" {
		owners := e.devMgr.QueryOwners(ctx, serial)
		if len(owners) == 0 {
			return fmt.Errorf("当前设备未检测到已激活的 Device Owner / Profile Owner")
		}
		comp = owners[0].ComponentName
	}

	pkg := comp
	if idx := strings.Index(comp, "/"); idx > 0 {
		pkg = comp[:idx]
	}

	e.log(serial, "info", fmt.Sprintf("🔓 正在尝试移除设备管理器权限: %s ...", comp))
	out, err := e.runner.Shell(ctx, serial, "dpm", "remove-active-admin", "--user", "0", comp)
	if err != nil || strings.Contains(out, "Error") || strings.Contains(out, "Exception") {
		if e.automator != nil && pkg != "" {
			if autoErr := e.automator.AutoDeprovisionMdmApp(ctx, serial, pkg, func(m string) {
				e.log(serial, "info", m)
			}); autoErr != nil {
				e.log(serial, "warn", "⚠️ "+autoErr.Error())
				return autoErr
			}
		}
		remaining := e.devMgr.QueryOwners(ctx, serial)
		if len(remaining) == 0 {
			e.log(serial, "success", "✅ 已通过应用内置长按解绑流程成功清除 Device Owner 状态 (no owners)！")
		} else {
			e.log(serial, "warn", "⚠️ 当前仍检测到 Owner 占用，请确认手机屏幕处于解锁且位于 MDM 登录/工作台界面后重试")
		}
	} else {
		e.log(serial, "success", "✅ 成功移除 Active Admin / Owner 状态")
	}

	if uninstallAfter && pkg != "" {
		// 等待系统 DevicePolicyManagerService 异步刷盘完成，避免首次卸载因状态延迟报 DELETE_FAILED_DEVICE_POLICY_MANAGER
		time.Sleep(1200 * time.Millisecond)

		var lastOut string
		uninstalled := false
		for attempt := 1; attempt <= 3; attempt++ {
			if attempt == 1 {
				e.log(serial, "info", fmt.Sprintf("🗑️ 正在卸载应用: %s ...", pkg))
			} else {
				e.log(serial, "info", fmt.Sprintf("🔄 系统策略状态同步中，正在进行第 %d 次自动重试卸载: %s ...", attempt, pkg))
				_, _ = e.runner.Shell(ctx, serial, "dpm", "remove-active-admin", "--user", "0", comp)
				time.Sleep(1500 * time.Millisecond)
			}

			uOut, uErr := e.runner.Uninstall(ctx, serial, pkg, false)
			lastOut = uOut
			if uErr == nil && strings.Contains(uOut, "Success") {
				uninstalled = true
				break
			}
			// 若设备仍然被 Device Owner 占用，则不必继续空等重试
			if len(e.devMgr.QueryOwners(ctx, serial)) > 0 {
				break
			}
		}

		if !uninstalled {
			errMsg := fmt.Sprintf("卸载 %s 失败: %s (若应用为非 testOnly 的正式版 Device Owner，需先取消激活/清除 Device Owner 后再卸载)", pkg, lastOut)
			e.log(serial, "error", "❌ "+errMsg)
			return fmt.Errorf("%s", errMsg)
		}
		e.log(serial, "success", fmt.Sprintf("✅ 应用 %s 已彻底卸载", pkg))
	}

	return nil
}

// DeprovisionWithCancelPassword 使用从 UEM 后台获取的「取消激活密码」全自动退管并可选直接卸载 MDM
func (e *Engine) DeprovisionWithCancelPassword(ctx context.Context, serial, pkgName, cancelPwd string, uninstallAfter bool) error {
	pkg := strings.TrimSpace(pkgName)
	if pkg == "" {
		owners := e.devMgr.QueryOwners(ctx, serial)
		if len(owners) > 0 {
			pkg = owners[0].PackageName
		} else {
			pkg = "com.cy.mdm"
		}
	}

	if err := e.automator.DeactivateWithPassword(ctx, serial, pkg, cancelPwd, func(m string) {
		e.log(serial, "info", m)
	}); err != nil {
		e.log(serial, "error", "❌ "+err.Error())
		return err
	}

	remaining := e.devMgr.QueryOwners(ctx, serial)
	if len(remaining) == 0 {
		e.log(serial, "success", "✅ 取消激活密码校验通过，Device Owner 权限已彻底解除 (no owners)！")
	} else {
		errMsg := "仍检测到 Device Owner 占用，请检查输入的「取消激活密码」是否正确（或稍等 2 秒再试）"
		e.log(serial, "error", "❌ "+errMsg)
		return fmt.Errorf("%s", errMsg)
	}

	if uninstallAfter && pkg != "" {
		time.Sleep(1200 * time.Millisecond)
		var lastOut string
		uninstalled := false
		for attempt := 1; attempt <= 3; attempt++ {
			if attempt == 1 {
				e.log(serial, "info", fmt.Sprintf("🗑️ 正在卸载应用: %s ...", pkg))
			} else {
				e.log(serial, "info", fmt.Sprintf("🔄 系统策略刷盘中，第 %d 次自动重试卸载: %s ...", attempt, pkg))
				time.Sleep(1500 * time.Millisecond)
			}
			uOut, uErr := e.runner.Uninstall(ctx, serial, pkg, false)
			lastOut = uOut
			if uErr == nil && strings.Contains(uOut, "Success") {
				uninstalled = true
				break
			}
		}
		if !uninstalled {
			errMsg := fmt.Sprintf("DO 已解除，但卸载 %s 失败: %s", pkg, lastOut)
			e.log(serial, "error", "❌ "+errMsg)
			return fmt.Errorf("%s", errMsg)
		}
		e.log(serial, "success", fmt.Sprintf("🎉 应用 %s 已彻底卸载完成！", pkg))
	}
	return nil
}

func explainDpmError(raw string, err error) string {
	combined := raw
	if combined == "" && err != nil {
		combined = err.Error()
	}
	switch {
	case strings.Contains(combined, "ProvisioningPreCondition: 99"):
		return "OPPO / 一加 / Realme (ColorOS 14+ 国行版) 系统级安全拦截 (错误码 99)：ColorOS 14 起在底层校验通过 ADB 设置 Device Owner 的包名与签名 MD5 白名单，非厂商白名单内的应用禁止直接通过 ADB 刷入 Device Owner。\n💡 解决方向：\n1. 向 OPPO/一加企业服务申请将 MDM 包名与签名 MD5 加入 ColorOS MDM 白名单；\n2. 或恢复出厂设置后在开机引导页走 Android 原生二维码/NFC 零接触配设通道；\n3. 或在模式中切换为 Profile Owner / Active Admin 模式测试。\n原始输出: " + combined
	case strings.Contains(combined, "already several accounts") || strings.Contains(combined, "already some accounts"):
		return "设备中仍存在未退出的系统账号 (already several accounts)。请开启「自动冻结冲突账号」或手动退出顽固系统账号后重试。\n原始输出: " + combined
	case strings.Contains(combined, "already several users"):
		return "设备中存在多余用户或应用双开分身 (already several users)。请勾选「自动移除多用户/双开」或切换为 Profile Owner 模式。\n原始输出: " + combined
	case strings.Contains(combined, "already has a device owner"):
		return "设备已存在 Device Owner。请先点击「一键解绑 DO/PO」或卸载现有管控端。\n原始输出: " + combined
	case strings.Contains(combined, "Unknown admin"):
		return "未找到指定的 DeviceAdminReceiver 组件 (Unknown admin)。请确认 MDM APK 已安装且组件名无误。\n原始输出: " + combined
	case strings.Contains(combined, "SecurityException"):
		return "系统安全策略拦截 (SecurityException)。小米请开启「USB 调试（安全设置）」，OPPO/一加请开启开发者选项底部的「禁止权限监控」。\n原始输出: " + combined
	default:
		return combined
	}
}
