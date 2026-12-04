package doctor

import (
	"context"
	"fmt"
	"strings"
	"time"

	"dopo/internal/account"
	"dopo/internal/device"
	"dopo/internal/rules"
	"dopo/pkg/adb"
)

// CheckItem 单项环境预检结果
type CheckItem struct {
	Key        string `json:"key"`
	Title      string `json:"title"`
	Status     string `json:"status"` // "ok" | "warning" | "error" | "info"
	Detail     string `json:"detail"`
	Suggestion string `json:"suggestion"`
}

// Report 针对单台设备的完整环境诊断报告
type Report struct {
	Serial         string                  `json:"serial"`
	Brand          string                  `json:"brand"`
	Model          string                  `json:"model"`
	RomName        string                  `json:"romName"`
	HasCrashLog    bool                    `json:"hasCrashLog"`
	Users          []account.UserItem      `json:"users"`
	Accounts       []account.AccountItem   `json:"accounts"`
	ExistingOwners []device.OwnerInfo      `json:"existingOwners"`
	Checks         []CheckItem             `json:"checks"`
}

type Inspector struct {
	runner *adb.Runner
	devMgr *device.Manager
	guard  *account.Guard
}

func NewInspector(runner *adb.Runner, devMgr *device.Manager, guard *account.Guard) *Inspector {
	return &Inspector{
		runner: runner,
		devMgr: devMgr,
		guard:  guard,
	}
}

// Inspect 对指定序列号设备执行全量飞行前环境诊断（同时静默执行未知账号服务自学习沉淀）
func (ins *Inspector) Inspect(ctx context.Context, serial string) (*Report, error) {
	cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	// 自动静默学习该设备上尚未收录的第三方 AccountAuthenticator 应用并持久化至 rules.json
	_, _ = rules.Global().LearnFromDevice(cctx, ins.runner, serial)

	report := &Report{
		Serial:      serial,
		HasCrashLog: ins.guard.HasPendingJournal(serial),
		Users:       []account.UserItem{},
		Accounts:    []account.AccountItem{},
		Checks:      []CheckItem{},
	}

	brand, _ := ins.runner.Shell(cctx, serial, "getprop ro.product.brand")
	model, _ := ins.runner.Shell(cctx, serial, "getprop ro.product.model")
	miuiVer, _ := ins.runner.Shell(cctx, serial, "getprop ro.miui.ui.version.name")
	hyperVer, _ := ins.runner.Shell(cctx, serial, "getprop ro.mi.os.version.name")
	oppoVer, _ := ins.runner.Shell(cctx, serial, "getprop ro.build.version.opporom")
	vivoVer, _ := ins.runner.Shell(cctx, serial, "getprop ro.vivo.os.build.display.id")

	report.Brand = strings.TrimSpace(brand)
	report.Model = strings.TrimSpace(model)

	// 1. 断电恢复日志检查
	if report.HasCrashLog {
		report.Checks = append(report.Checks, CheckItem{
			Key:        "crash_journal",
			Title:      "异常中断恢复日志",
			Status:     "error",
			Detail:     "检测到上次激活中途存在未恢复的冻结账号应用",
			Suggestion: "请点击上方「恢复冻结账号」按钮一键还原系统账号应用",
		})
	}

	// 2. 当前 Device Owner / Profile Owner 占用检查
	owners := ins.devMgr.QueryOwners(cctx, serial)
	report.ExistingOwners = owners
	if len(owners) == 0 {
		report.Checks = append(report.Checks, CheckItem{
			Key:        "owner_status",
			Title:      "当前 Owner 占用状态",
			Status:     "ok",
			Detail:     "设备当前未设置任何 Device Owner / Profile Owner，处于干净可激活状态",
			Suggestion: "",
		})
	} else {
		var desc []string
		for _, o := range owners {
			desc = append(desc, fmt.Sprintf("%s (User %d): %s", o.Type, o.UserID, o.ComponentName))
		}
		report.Checks = append(report.Checks, CheckItem{
			Key:        "owner_status",
			Title:      "当前 Owner 占用状态",
			Status:     "warning",
			Detail:     "已存在激活组件: " + strings.Join(desc, "; "),
			Suggestion: "若需更换或重刷，请先点击「一键解绑 DO/PO」移除现有管理员",
		})
	}

	// 3. 多用户与双开分身检查
	users, err := ins.guard.ScanUsers(cctx, serial)
	if err == nil {
		report.Users = users
	}
	if len(users) <= 1 {
		report.Checks = append(report.Checks, CheckItem{
			Key:        "multi_user",
			Title:      "多用户与分身状态",
			Status:     "ok",
			Detail:     "仅存在主用户 (User 0)，无应用双开或访客分身阻碍",
			Suggestion: "",
		})
	} else {
		var uNames []string
		for _, u := range users {
			if u.ID != 0 {
				uNames = append(uNames, fmt.Sprintf("User %d (%s)", u.ID, u.Name))
			}
		}
		report.Checks = append(report.Checks, CheckItem{
			Key:        "multi_user",
			Title:      "多用户与分身状态",
			Status:     "warning",
			Detail:     fmt.Sprintf("检测到 %d 个附加用户/双开空间: %s", len(uNames), strings.Join(uNames, ", ")),
			Suggestion: "设置 Device Owner 要求无附加用户。建议勾选「自动移除多用户/双开」或改用 Profile Owner 模式",
		})
	}

	// 4. 账号冲突检查
	accounts, err := ins.guard.ScanAccounts(cctx, serial)
	if err == nil {
		report.Accounts = accounts
	}
	if len(accounts) == 0 {
		report.Checks = append(report.Checks, CheckItem{
			Key:        "accounts",
			Title:      "系统账号冲突检测",
			Status:     "ok",
			Detail:     "设备当前未登录任何同步账号，可直接设置 Device Owner",
			Suggestion: "",
		})
	} else {
		pkgMap := make(map[string]bool)
		var pkgs []string
		var vendorPkgs []string
		for _, a := range accounts {
			p := a.PackageName
			if p == "" {
				p = a.Type
			}
			label := p
			if appRule, found := rules.Global().LookupAccountApp(a.Type, a.PackageName); found && appRule.AppName != "" {
				label = fmt.Sprintf("%s (%s)", appRule.AppName, p)
			}
			if !pkgMap[label] {
				pkgMap[label] = true
				pkgs = append(pkgs, label)
				if rules.Global().IsVendorAccount(a.Type, a.PackageName) {
					vendorPkgs = append(vendorPkgs, label)
				}
			}
		}
		if len(vendorPkgs) > 0 {
			report.Checks = append(report.Checks, CheckItem{
				Key:        "accounts",
				Title:      "系统账号冲突检测 (含厂商云账号)",
				Status:     "warning",
				Detail:     fmt.Sprintf("检测到 %d 个账号，其中包含需密码退出的厂商云账号: %s", len(accounts), strings.Join(vendorPkgs, ", ")),
				Suggestion: "厂商官方云账号（小米/华为/vivo/欢太）退号强制要求密码验证，请点击上方「打开账号设置」在手机上手动退出厂商云账号；其余第三方伪同步号将由工具自动清理。",
			})
		} else {
			report.Checks = append(report.Checks, CheckItem{
				Key:        "accounts",
				Title:      "系统账号冲突检测 (第三方同步号)",
				Status:     "info",
				Detail:     fmt.Sprintf("检测到 %d 个第三方同步账号（涉及 %s）", len(accounts), strings.Join(pkgs, ", ")),
				Suggestion: "无需手动退号：激活时工具将按 rules.json 规则自动移除第三方伪同步项并临时冻结宿主应用防重生",
			})
		}
	}

	// 5. 国产 ROM 开发者选项安全开关检查
	lowerBrand := strings.ToLower(report.Brand)
	if miuiVer != "" || hyperVer != "" || strings.Contains(lowerBrand, "xiaomi") || strings.Contains(lowerBrand, "redmi") {
		secInput, _ := ins.runner.Shell(cctx, serial, "getprop persist.security.adbinput")
		secInstall, _ := ins.runner.Shell(cctx, serial, "getprop persist.security.adbinstall")
		if strings.TrimSpace(secInput) == "1" {
			report.Checks = append(report.Checks, CheckItem{
				Key:        "rom_security",
				Title:      "小米 MIUI / HyperOS 安全设置",
				Status:     "ok",
				Detail:     fmt.Sprintf("「USB 调试（安全设置）」已开启 (adbinput=%s, adbinstall=%s)", secInput, secInstall),
				Suggestion: "",
			})
		} else {
			report.Checks = append(report.Checks, CheckItem{
				Key:        "rom_security",
				Title:      "小米 MIUI / HyperOS 安全设置",
				Status:     "warning",
				Detail:     "未检测到「USB 调试（安全设置）」开启，可能导致 dpm set-device-owner 被系统拦截",
				Suggestion: "请前往手机「开发者选项」开启「USB 调试（安全设置）」与「USB 安装」（可点右侧快捷跳转）",
			})
		}
	} else if oppoVer != "" || strings.Contains(lowerBrand, "oppo") || strings.Contains(lowerBrand, "oneplus") || strings.Contains(lowerBrand, "realme") {
		report.Checks = append(report.Checks, CheckItem{
			Key:        "rom_security",
			Title:      "ColorOS / 一加 / Realme 权限监控",
			Status:     "info",
			Detail:     "ColorOS 系列设置 DO/PO 需开启开发者选项底部的「禁止权限监控」",
			Suggestion: "若激活报 SecurityException，请滑到手机「开发者选项」最底部开启「禁止权限监控」",
		})
	} else if vivoVer != "" || strings.Contains(lowerBrand, "vivo") || strings.Contains(lowerBrand, "iqoo") {
		report.Checks = append(report.Checks, CheckItem{
			Key:        "rom_security",
			Title:      "vivo OriginOS 安全权限检查",
			Status:     "info",
			Detail:     "vivo / iQOO 设备需确保开发者选项中已开启「USB 模拟点击 / 权限管理」",
			Suggestion: "若安装或激活被拦截，请在手机弹窗中点击继续安装或开启 USB 安全权限",
		})
	} else {
		report.Checks = append(report.Checks, CheckItem{
			Key:        "rom_security",
			Title:      "ROM 调试与安全策略",
			Status:     "ok",
			Detail:     fmt.Sprintf("当前系统 (%s %s) 无特殊厂商锁限制", report.Brand, report.Model),
			Suggestion: "",
		})
	}

	return report, nil
}

// OpenDeveloperSettings 在手机上直接唤起「开发者选项」界面
func (ins *Inspector) OpenDeveloperSettings(ctx context.Context, serial string) error {
	_, err := ins.runner.Shell(ctx, serial, "am", "start", "-a", "android.settings.APPLICATION_DEVELOPMENT_SETTINGS")
	return err
}

// OpenAccountSettings 在手机上直接唤起「账号与同步」设置界面
func (ins *Inspector) OpenAccountSettings(ctx context.Context, serial string) error {
	_, err := ins.runner.Shell(ctx, serial, "am", "start", "-a", "android.settings.SYNC_SETTINGS")
	return err
}
