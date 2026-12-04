package main

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"dopo/internal/account"
	"dopo/internal/config"
	"dopo/internal/device"
	"dopo/internal/doctor"
	"dopo/internal/provision"
	"dopo/internal/rules"
	"dopo/internal/uemclient"
	"dopo/internal/uiauto"
	"dopo/pkg/adb"
	"dopo/pkg/apkparser"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// AppStatus 返回给前端的初始化状态
type AppStatus struct {
	AdbPath    string           `json:"adbPath"`
	AdbVersion string           `json:"adbVersion"`
	Config     config.AppConfig `json:"config"`
}

// App Wails 后端主结构
type App struct {
	ctx       context.Context
	cfgMgr    *config.Manager
	runner    *adb.Runner
	devMgr    *device.Manager
	guard     *account.Guard
	inspector *doctor.Inspector
	automator *uiauto.Automator
	engine    *provision.Engine
}

func NewApp() *App {
	return &App{}
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx

	cfgMgr, _ := config.NewManager()
	a.cfgMgr = cfgMgr

	runner, err := adb.NewRunner("")
	if err != nil {
		// 即使初始化异常也保持结构可用
		runner = &adb.Runner{}
	}
	a.runner = runner

	guard, _ := account.NewGuard(runner)
	a.guard = guard

	a.devMgr = device.NewManager(runner, func(serial string) bool {
		if a.guard == nil {
			return false
		}
		return a.guard.HasPendingJournal(serial)
	})
	a.inspector = doctor.NewInspector(runner, a.devMgr, guard)
	a.automator = uiauto.NewAutomator(runner)
	a.engine = provision.NewEngine(runner, a.devMgr, guard, func(ev provision.LogEvent) {
		if a.ctx != nil {
			runtime.EventsEmit(a.ctx, "provision:log", ev)
		}
	})

	// 初始化并确保程序同级目录存在外置 rules.json 供运维人员随时编辑
	_ = rules.Global()

	// 监听原生窗口文件拖拽，拖入 .apk 自动解析并通知前端
	runtime.OnFileDrop(ctx, func(x, y int, paths []string) {
		for _, p := range paths {
			if strings.HasSuffix(strings.ToLower(p), ".apk") {
				meta, err := a.ParseApkByPath(p)
				if err != nil {
					a.emitLog("SYSTEM", "error", "解析拖入的 APK 失败: "+err.Error())
					return
				}
				runtime.EventsEmit(a.ctx, "apk:parsed", meta)
				return
			}
		}
	})
}

func (a *App) emitLog(serial, level, msg string) {
	if a.ctx != nil {
		runtime.EventsEmit(a.ctx, "provision:log", provision.LogEvent{
			Time:    time.Now().Format("15:04:05"),
			Serial:  serial,
			Level:   level,
			Message: msg,
		})
	}
}

// GetStatus 获取当前内置 ADB 状态与持久化配置
func (a *App) GetStatus() (*AppStatus, error) {
	verCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	ver, _ := a.runner.Version(verCtx)
	lines := strings.Split(ver, "\n")
	shortVer := ver
	if len(lines) > 0 {
		shortVer = lines[0]
	}

	return &AppStatus{
		AdbPath:    a.runner.Path(),
		AdbVersion: shortVer,
		Config:     a.cfgMgr.Get(),
	}, nil
}

// ListDevices 扫描所有连接的 Android 设备及其实时 Owner / 账号 / 多用户状态
func (a *App) ListDevices() ([]device.DeviceInfo, error) {
	return a.devMgr.ListDevices(context.Background())
}

// SelectAndParseApk 弹出 Windows 文件选择框选择 MDM APK 并自动解析
func (a *App) SelectAndParseApk() (*apkparser.ApkMetadata, error) {
	selected, err := runtime.OpenFileDialog(a.ctx, runtime.OpenDialogOptions{
		Title: "选择自研 MDM 客户端安装包 (.apk)",
		Filters: []runtime.FileFilter{
			{
				DisplayName: "Android Package (*.apk)",
				Pattern:     "*.apk",
			},
		},
	})
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(selected) == "" {
		return nil, nil
	}
	return a.ParseApkByPath(selected)
}

// ParseApkByPath 根据指定路径解析 APK 的包名、版本与 DeviceAdminReceiver
func (a *App) ParseApkByPath(apkPath string) (*apkparser.ApkMetadata, error) {
	meta, err := apkparser.ParseAPK(strings.TrimSpace(apkPath))
	if err != nil {
		return nil, err
	}

	// 自动更新当前配置缓存
	cfg := a.cfgMgr.Get()
	cfg.CurrentApkPath = meta.FilePath
	cfg.CurrentPackage = meta.PackageName
	if len(meta.AdminReceivers) > 0 {
		cfg.CurrentReceiver = meta.AdminReceivers[0]
	}
	_ = a.cfgMgr.Save(cfg)

	a.emitLog("SYSTEM", "success", fmt.Sprintf("成功解析 APK: %s (包名: %s, 版本: %s, 识别到 %d 个 AdminReceiver)",
		meta.FileName, meta.PackageName, meta.VersionName, len(meta.AdminReceivers)))
	return meta, nil
}

// ScanDeviceAdminReceivers 直接从指定手机内扫描所有已安装的 DeviceAdminReceiver 组件
func (a *App) ScanDeviceAdminReceivers(serial string) ([]string, error) {
	a.emitLog(serial, "info", "正在扫描设备内已安装的 DeviceAdminReceiver 组件...")
	list, err := a.devMgr.ScanInstalledAdminReceivers(context.Background(), serial)
	if err != nil {
		a.emitLog(serial, "error", "扫描设备组件失败: "+err.Error())
		return nil, err
	}
	a.emitLog(serial, "success", fmt.Sprintf("扫描完成，共发现 %d 个可激活的 AdminReceiver 组件", len(list)))
	return list, nil
}

// InspectDevice 对单台设备执行完整的环境预检 (ROM 限制、多用户、冲突账号、已有 Owner)
func (a *App) InspectDevice(serial string) (*doctor.Report, error) {
	return a.inspector.Inspect(context.Background(), serial)
}

// RunBatchProvision 在勾选的多台设备上并发执行 MDM 安装与 DO/PO 激活流水线
func (a *App) RunBatchProvision(req provision.BatchRequest) ([]provision.DeviceResult, error) {
	if len(req.Serials) == 0 {
		return nil, fmt.Errorf("请至少勾选一台目标设备")
	}
	if strings.TrimSpace(req.ComponentName) == "" {
		return nil, fmt.Errorf("未指定目标 DeviceAdminReceiver 组件名（请先选择 MDM APK 或扫描手机内应用）")
	}

	// 保存最新选项到配置
	cfg := a.cfgMgr.Get()
	cfg.CurrentApkPath = req.ApkPath
	cfg.CurrentPackage = req.PackageName
	cfg.CurrentReceiver = req.ComponentName
	cfg.Options = req.Options
	if req.Concurrency > 0 {
		cfg.Concurrency = req.Concurrency
	}
	_ = a.cfgMgr.Save(cfg)

	results := a.engine.RunBatch(context.Background(), req)
	return results, nil
}

// DeprovisionDevices 批量解除勾选设备的 DO/PO 状态，可选同时卸载 MDM
func (a *App) DeprovisionDevices(serials []string, componentName string, uninstallAfter bool) ([]provision.DeviceResult, error) {
	if len(serials) == 0 {
		return nil, fmt.Errorf("请至少勾选一台设备")
	}
	var results []provision.DeviceResult
	for _, s := range serials {
		start := time.Now()
		err := a.engine.Deprovision(context.Background(), s, componentName, uninstallAfter)
		res := provision.DeviceResult{
			Serial:    s,
			Success:   err == nil,
			ElapsedMs: time.Since(start).Milliseconds(),
			Owners:    a.devMgr.QueryOwners(context.Background(), s),
		}
		if err != nil {
			res.Message = err.Error()
		} else {
			res.Message = "已解除管理员权限"
			if uninstallAfter {
				res.Message = "已解除权限并卸载应用"
			}
		}
		results = append(results, res)
	}
	return results, nil
}

// FetchMdmBindingInfo 自动从手机端 MDM 的「设置」与「关于我们」提取当前绑定账号与 UEM 服务器地址
func (a *App) FetchMdmBindingInfo(serial, pkgName string) (*uiauto.MdmBindingInfo, error) {
	if strings.TrimSpace(serial) == "" {
		return nil, fmt.Errorf("请先选择一台在线设备")
	}
	return a.automator.InspectMdmBindingInfo(context.Background(), serial, pkgName, func(m string) {
		a.emitLog(serial, "info", m)
	})
}

// OpenBrowserURL 使用系统默认浏览器打开 UEM 管理后台 URL
func (a *App) OpenBrowserURL(urlStr string) error {
	u := strings.TrimSpace(urlStr)
	if u == "" {
		return fmt.Errorf("服务器地址为空")
	}
	if !strings.HasPrefix(strings.ToLower(u), "http://") && !strings.HasPrefix(strings.ToLower(u), "https://") {
		u = "https://" + u
	}
	a.emitLog("SYSTEM", "info", "🌐 正在浏览器中打开 UEM 管理后台: "+u)
	runtime.BrowserOpenURL(a.ctx, u)
	return nil
}

// TryAutoFetchUemCancelPassword 尝试自动登录 UEM 管理后台并获取取消激活密码（备注：尝试自动步骤）
func (a *App) TryAutoFetchUemCancelPassword(req uemclient.FetchRequest) (*uemclient.FetchResult, error) {
	return uemclient.TryAutoFetchCancelPassword(context.Background(), req, func(m string) {
		a.emitLog("UEM", "info", m)
	})
}

// DeprovisionWithPassword 使用从 UEM 后台获取的「取消激活密码」全自动取消激活并卸载 MDM
func (a *App) DeprovisionWithPassword(serials []string, pkgName, cancelPwd string, uninstallAfter bool) ([]provision.DeviceResult, error) {
	if len(serials) == 0 {
		return nil, fmt.Errorf("请至少勾选一台设备")
	}
	var results []provision.DeviceResult
	for _, s := range serials {
		start := time.Now()
		err := a.engine.DeprovisionWithCancelPassword(context.Background(), s, pkgName, cancelPwd, uninstallAfter)
		res := provision.DeviceResult{
			Serial:    s,
			Success:   err == nil,
			ElapsedMs: time.Since(start).Milliseconds(),
			Owners:    a.devMgr.QueryOwners(context.Background(), s),
		}
		if err != nil {
			res.Message = err.Error()
		} else {
			res.Message = "取消激活成功"
			if uninstallAfter {
				res.Message = "已取消激活并卸载 MDM"
			}
		}
		results = append(results, res)
	}
	return results, nil
}

// RecoverFrozenAccounts 一键恢复指定设备上被临时冻结的所有系统账号应用
func (a *App) RecoverFrozenAccounts(serial string) error {
	a.emitLog(serial, "info", "正在执行账号宿主应用应急恢复...")
	err := a.guard.RestoreAccounts(context.Background(), serial, nil, func(m string) {
		a.emitLog(serial, "info", m)
	})
	if err != nil {
		a.emitLog(serial, "error", "恢复账号失败: "+err.Error())
		return err
	}
	a.emitLog(serial, "success", "已完成账号宿主应用恢复并清理恢复日志")
	return nil
}

// RemoveExtraUsers 一键清理指定设备上的多余分身/访客用户
func (a *App) RemoveExtraUsers(serial string) error {
	err := a.guard.RemoveExtraUsers(context.Background(), serial, func(m string) {
		a.emitLog(serial, "info", m)
	})
	if err != nil {
		a.emitLog(serial, "error", "移除分身用户失败: "+err.Error())
		return err
	}
	a.emitLog(serial, "success", "多余分身/多用户已清理完毕")
	return nil
}

// OpenDeveloperSettings 在指定手机上直接打开开发者选项界面
func (a *App) OpenDeveloperSettings(serial string) error {
	a.emitLog(serial, "info", "正在手机端唤起「开发者选项」页面...")
	return a.inspector.OpenDeveloperSettings(context.Background(), serial)
}

// AutoEnableRomSecurity 自动固化开发者模式、唤醒常亮屏幕并通过 UIAutomator 自动寻找/代点国产 ROM 安全开关与倒计时弹窗
func (a *App) AutoEnableRomSecurity(serial string) error {
	if a.automator == nil {
		return fmt.Errorf("automator 未初始化")
	}
	return a.automator.AutoEnableRomSecuritySwitches(context.Background(), serial, func(m string) {
		a.emitLog(serial, "info", m)
	})
}

// ResetDevEnvironment 重置开发者选项开关以供重新测试自动化流程 (默认保留 adb_enabled=1 避免 USB 断联)
func (a *App) ResetDevEnvironment(serial string, disableAdbToo bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	a.emitLog(serial, "info", "🧪 正在将「开发者选项」状态重置为关闭 (development_settings_enabled=0)...")
	_, _ = a.runner.Shell(ctx, serial, "settings", "put", "global", "development_settings_enabled", "0")
	_, _ = a.runner.Shell(ctx, serial, "settings", "put", "global", "stay_on_while_plugged_in", "0")
	_, _ = a.runner.Shell(ctx, serial, "svc", "power", "stayon", "false")

	if disableAdbToo {
		a.emitLog(serial, "warn", "⚠️ 正在关闭 USB 调试 (adb_enabled=0)，连接将立即断开，需在手机上手动重新开启 USB 调试！")
		_, _ = a.runner.Shell(ctx, serial, "settings", "put", "global", "adb_enabled", "0")
	} else {
		a.emitLog(serial, "success", "✅ 已关闭开发者选项菜单并保持基础 ADB 通道存活，可直接点击一键部署测试重新打开！")
	}
	return nil
}

// OpenAccountSettings 在指定手机上直接打开账号与同步设置界面
func (a *App) OpenAccountSettings(serial string) error {
	a.emitLog(serial, "info", "正在手机端唤起「账号与同步」设置页面...")
	return a.inspector.OpenAccountSettings(context.Background(), serial)
}

// RestartAdbServer 重启内置 ADB 服务进程
func (a *App) RestartAdbServer() (string, error) {
	a.emitLog("SYSTEM", "info", "正在重启 ADB Server...")
	out, err := a.runner.RestartServer(context.Background())
	if err != nil {
		a.emitLog("SYSTEM", "error", "重启 ADB Server 失败: "+err.Error())
		return out, err
	}
	a.emitLog("SYSTEM", "success", "ADB Server 已重启就绪")
	return out, nil
}

// ConnectWirelessDevice 通过无线调试连接设备 (IP:Port)
func (a *App) ConnectWirelessDevice(addr string) (string, error) {
	a.emitLog("SYSTEM", "info", "正在连接无线调试设备: "+addr)
	out, err := a.runner.ConnectWireless(context.Background(), addr)
	if err != nil {
		a.emitLog("SYSTEM", "error", "无线连接失败: "+out)
		return out, err
	}
	a.emitLog("SYSTEM", "success", "无线连接返回: "+out)
	return out, nil
}

// OpenRulesFile 用系统记事本直接打开外置多品牌规则库 rules.json，修改保存后立即自动热生效
func (a *App) OpenRulesFile() error {
	fp := rules.Global().FilePath()
	a.emitLog("SYSTEM", "info", "正在打开外置多品牌规则配置文件: "+fp+" (保存后下次执行自动热生效)")
	cmd := exec.Command("notepad.exe", fp)
	return cmd.Start()
}

// SetWindowTheme 动态同步原生 Windows 窗口标题栏主题 ("auto" | "light" | "dark")
func (a *App) SetWindowTheme(mode string) {
	if a.ctx == nil {
		return
	}
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "light":
		runtime.WindowSetLightTheme(a.ctx)
	case "dark":
		runtime.WindowSetDarkTheme(a.ctx)
	default:
		runtime.WindowSetSystemDefaultTheme(a.ctx)
	}
}

// GetKnowledgeBase 获取当前结构化的多品牌 ROM 规则与冲突账号应用知识库
func (a *App) GetKnowledgeBase() rules.KnowledgeBase {
	_ = rules.Global().Reload()
	return rules.Global().GetKnowledgeBase()
}

// LearnRulesFromDevice 智能嗅探指定手机的机型特征与所有注册了 AccountManager 的应用，自动归纳进 rules.json
func (a *App) LearnRulesFromDevice(serial string) (*rules.LearnReport, error) {
	if strings.TrimSpace(serial) == "" {
		return nil, fmt.Errorf("请先选择一台在线设备")
	}
	a.emitLog(serial, "info", "🧠 正在嗅探设备系统特征与 AccountAuthenticator 注册表并自动归纳规则...")
	rep, err := rules.Global().LearnFromDevice(context.Background(), a.runner, serial)
	if err != nil {
		a.emitLog(serial, "error", "嗅探学习失败: "+err.Error())
		return nil, err
	}
	if len(rep.NewlyLearnedApps) > 0 {
		a.emitLog(serial, "success", fmt.Sprintf("🎉 自动学习并写入 %d 条新应用账号规则到 rules.json！", len(rep.NewlyLearnedApps)))
	} else {
		a.emitLog(serial, "success", fmt.Sprintf("✅ 设备共扫描到 %d 个同步服务，当前所有冲突应用均已在 rules.json 知识库覆盖范围内", rep.TotalAuthServices))
	}
	return rep, nil
}

// CaptureScreenControls 抓拍指定手机当前屏幕上的所有交互控件节点，用于可视化点选教学
func (a *App) CaptureScreenControls(serial string) ([]uiauto.UINode, error) {
	if strings.TrimSpace(serial) == "" {
		return nil, fmt.Errorf("请先选择一台在线设备")
	}
	a.emitLog(serial, "info", "📸 正在抓拍当前手机屏幕 UI 控件树...")
	nodes, err := a.automator.CaptureInteractiveNodes(context.Background(), serial)
	if err != nil {
		a.emitLog(serial, "error", "抓拍屏幕控件失败: "+err.Error())
		return nil, err
	}
	a.emitLog(serial, "success", fmt.Sprintf("📸 抓拍成功，共提取 %d 个屏幕控件节点", len(nodes)))
	return nodes, nil
}

// TeachScreenRule 将抓拍到的控件一键学习写入 rules.json
func (a *App) TeachScreenRule(serial, ruleKind, textVal, resIDVal string) error {
	brand, _ := a.runner.Shell(context.Background(), serial, "getprop", "ro.product.brand")
	cfg := a.cfgMgr.Get()
	err := rules.Global().TeachUIRule(ruleKind, brand, cfg.CurrentPackage, textVal, resIDVal)
	if err != nil {
		a.emitLog(serial, "error", "写入学习规则失败: "+err.Error())
		return err
	}
	a.emitLog(serial, "success", fmt.Sprintf("🧠 已将控件 [文字=%s, ID=%s] 学习写入 rules.json (%s)！", textVal, resIDVal, ruleKind))
	return nil
}

// SaveProfile 保存常用 MDM 配置模板 (如生产环境包、测试环境包)
func (a *App) SaveProfile(p config.MdmProfile) ([]config.MdmProfile, error) {
	cfg := a.cfgMgr.Get()
	if strings.TrimSpace(p.ID) == "" {
		p.ID = fmt.Sprintf("tpl_%d", time.Now().UnixMilli())
	}
	updated := false
	for i := range cfg.Profiles {
		if cfg.Profiles[i].ID == p.ID {
			cfg.Profiles[i] = p
			updated = true
			break
		}
	}
	if !updated {
		cfg.Profiles = append(cfg.Profiles, p)
	}
	cfg.ActiveProfileID = p.ID
	_ = a.cfgMgr.Save(cfg)
	return cfg.Profiles, nil
}

// DeleteProfile 删除指定的 MDM 配置模板
func (a *App) DeleteProfile(id string) ([]config.MdmProfile, error) {
	cfg := a.cfgMgr.Get()
	var next []config.MdmProfile
	for _, item := range cfg.Profiles {
		if item.ID != id {
			next = append(next, item)
		}
	}
	cfg.Profiles = next
	_ = a.cfgMgr.Save(cfg)
	return cfg.Profiles, nil
}
