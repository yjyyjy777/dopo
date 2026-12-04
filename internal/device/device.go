package device

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"dopo/pkg/adb"
)

// OwnerInfo 当前设备已激活的 DO / PO 信息
type OwnerInfo struct {
	Type          string `json:"type"`          // "DeviceOwner" | "ProfileOwner"
	UserID        int    `json:"userId"`        // 用户 ID
	PackageName   string `json:"packageName"`   // 包名
	ComponentName string `json:"componentName"` // 完整组件名 pkg/cls
}

// DeviceInfo 表示一台连接的 Android 设备及其详细状态
type DeviceInfo struct {
	Serial         string      `json:"serial"`
	State          string      `json:"state"`          // "device" | "unauthorized" | "offline"
	Brand          string      `json:"brand"`          // 品牌，如 Xiaomi, OPPO, vivo, HUAWEI, Samsung
	Model          string      `json:"model"`          // 型号
	AndroidVersion string      `json:"androidVersion"` // 如 "14"
	SDKVersion     int         `json:"sdkVersion"`     // 如 34
	RomName        string      `json:"romName"`        // 识别出的定制系统，如 "HyperOS / MIUI", "ColorOS", "OriginOS", "HarmonyOS/MagicOS", "Android"
	Owners         []OwnerInfo `json:"owners"`         // 当前已激活的 DO / PO 列表
	UserCount      int         `json:"userCount"`      // 手机内存在的用户总数
	AccountCount   int         `json:"accountCount"`   // 手机内已登录的账号总数
	HasCrashLog    bool        `json:"hasCrashLog"`    // 是否存在未恢复的冻结账号日志
}

// Manager 负责设备列表扫描与属性解析
type Manager struct {
	runner       *adb.Runner
	hasJournalFn func(serial string) bool
}

func NewManager(runner *adb.Runner, hasJournalFn func(serial string) bool) *Manager {
	return &Manager{
		runner:       runner,
		hasJournalFn: hasJournalFn,
	}
}

// ListDevices 获取当前连接的所有设备详情（并发采集多台设备属性）
func (m *Manager) ListDevices(ctx context.Context) ([]DeviceInfo, error) {
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	out, err := m.runner.Exec(cctx, "devices", "-l")
	if err != nil {
		return nil, err
	}

	lines := strings.Split(out, "\n")
	var baseList []DeviceInfo
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "List of devices") || strings.HasPrefix(line, "* daemon") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		serial := fields[0]
		state := fields[1]
		info := DeviceInfo{
			Serial: serial,
			State:  state,
			Owners: []OwnerInfo{},
		}
		for _, f := range fields[2:] {
			if strings.HasPrefix(f, "model:") {
				info.Model = strings.TrimPrefix(f, "model:")
			}
		}
		if m.hasJournalFn != nil {
			info.HasCrashLog = m.hasJournalFn(serial)
		}
		baseList = append(baseList, info)
	}

	// 并发拉取在线设备的详细属性
	var wg sync.WaitGroup
	for i := range baseList {
		if baseList[i].State != "device" {
			continue
		}
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			m.enrichDeviceInfo(ctx, &baseList[idx])
		}(i)
	}
	wg.Wait()

	return baseList, nil
}

func (m *Manager) enrichDeviceInfo(ctx context.Context, dev *DeviceInfo) {
	cctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()

	// 一次性读取所有系统属性，减少 adb shell 往返次数
	propOut, err := m.runner.Shell(cctx, dev.Serial, "getprop")
	if err == nil {
		props := parseGetProp(propOut)
		if b := props["ro.product.brand"]; b != "" {
			dev.Brand = b
		} else if b := props["ro.product.manufacturer"]; b != "" {
			dev.Brand = b
		}
		if mod := props["ro.product.marketname"]; mod != "" {
			dev.Model = mod
		} else if mod := props["ro.product.model"]; mod != "" {
			dev.Model = mod
		}
		dev.AndroidVersion = props["ro.build.version.release"]
		if sdk, err := strconv.Atoi(props["ro.build.version.sdk"]); err == nil {
			dev.SDKVersion = sdk
		}
		dev.RomName = detectRomName(props)
	}

	// 查询当前 Device Owner / Profile Owner
	dev.Owners = m.QueryOwners(cctx, dev.Serial)

	// 查询多用户数量
	if userOut, err := m.runner.Shell(cctx, dev.Serial, "pm list users"); err == nil {
		count := 0
		for _, l := range strings.Split(userOut, "\n") {
			if strings.Contains(l, "UserInfo{") {
				count++
			}
		}
		dev.UserCount = count
	}

	// 查询账号数量
	if accOut, err := m.runner.Shell(cctx, dev.Serial, "dumpsys account"); err == nil {
		count := 0
		for _, l := range strings.Split(accOut, "\n") {
			l = strings.TrimSpace(l)
			if strings.HasPrefix(l, "Account {name=") {
				count++
			}
		}
		dev.AccountCount = count
	}
}

var propRegex = regexp.MustCompile(`^\[([^\]]+)\]:\s*\[([^\]]*)\]$`)

func parseGetProp(out string) map[string]string {
	res := make(map[string]string)
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		m := propRegex.FindStringSubmatch(line)
		if len(m) == 3 {
			res[m[1]] = m[2]
		}
	}
	return res
}

func detectRomName(props map[string]string) string {
	if v := props["ro.mi.os.version.name"]; v != "" {
		return "Xiaomi HyperOS (" + v + ")"
	}
	if v := props["ro.miui.ui.version.name"]; v != "" {
		return "MIUI (" + v + ")"
	}
	if v := props["ro.build.version.opporom"]; v != "" {
		return "ColorOS (" + v + ")"
	}
	if v := props["ro.vivo.os.build.display.id"]; v != "" {
		return "OriginOS / Funtouch (" + v + ")"
	}
	if v := props["ro.build.version.emui"]; v != "" {
		if h := props["hw_sc.build.platform.version"]; h != "" {
			return "HarmonyOS (" + h + ")"
		}
		return "EMUI / MagicOS (" + v + ")"
	}
	if v := props["ro.build.version.oneui"]; v != "" {
		return "Samsung OneUI (" + v + ")"
	}
	return "Android AOSP"
}

var (
	// 匹配 dpm list-owners 输出，例如:
	// User 0: admin=com.company.mdm/.AdminReceiver,DeviceOwner,isAffiliated
	dpmListRegex = regexp.MustCompile(`User\s+(\d+):\s*admin=([^\s,]+),([^,\s]+)`)
)

// QueryOwners 查询指定设备上已激活的 Device Owner / Profile Owner
func (m *Manager) QueryOwners(ctx context.Context, serial string) []OwnerInfo {
	var owners []OwnerInfo
	out, err := m.runner.Shell(ctx, serial, "dpm list-owners")
	if err == nil && !strings.Contains(out, "Unknown command") {
		for _, line := range strings.Split(out, "\n") {
			line = strings.TrimSpace(line)
			matches := dpmListRegex.FindStringSubmatch(line)
			if len(matches) == 4 {
				uid, _ := strconv.Atoi(matches[1])
				comp := matches[2]
				oType := matches[3]
				pkg := comp
				if idx := strings.Index(comp, "/"); idx > 0 {
					pkg = comp[:idx]
				}
				owners = append(owners, OwnerInfo{
					Type:          oType,
					UserID:        uid,
					PackageName:   pkg,
					ComponentName: comp,
				})
			}
		}
		if len(owners) > 0 {
			return owners
		}
	}

	// 兼容旧版或不支持 list-owners 的系统：解析 dumpsys device_policy
	dpOut, err := m.runner.Shell(ctx, serial, "dumpsys device_policy")
	if err != nil {
		return owners
	}
	lines := strings.Split(dpOut, "\n")
	mode := ""
	currentUser := 0
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if strings.HasPrefix(line, "Device Owner:") {
			mode = "DeviceOwner"
			currentUser = 0
			continue
		}
		if strings.HasPrefix(line, "Profile Owner (User ") {
			mode = "ProfileOwner"
			uStr := strings.TrimPrefix(line, "Profile Owner (User ")
			if idx := strings.Index(uStr, ")"); idx > 0 {
				currentUser, _ = strconv.Atoi(uStr[:idx])
			}
			continue
		}
		if mode != "" && strings.HasPrefix(line, "admin=") {
			// 例如: admin=ComponentInfo{com.company.mdm/com.company.mdm.AdminReceiver}
			comp := strings.TrimPrefix(line, "admin=")
			comp = strings.TrimPrefix(comp, "ComponentInfo{")
			comp = strings.TrimSuffix(comp, "}")
			pkg := comp
			if idx := strings.Index(comp, "/"); idx > 0 {
				pkg = comp[:idx]
			}
			owners = append(owners, OwnerInfo{
				Type:          mode,
				UserID:        currentUser,
				PackageName:   pkg,
				ComponentName: comp,
			})
			mode = ""
		}
	}
	return owners
}

// ScanInstalledAdminReceivers 扫描手机内所有已安装且声明了 DEVICE_ADMIN_ENABLED 的第三方应用组件
func (m *Manager) ScanInstalledAdminReceivers(ctx context.Context, serial string) ([]string, error) {
	cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	var components []string
	seen := make(map[string]bool)

	// 先获取第三方包名集合，优先把非系统自带的 MDM 应用排在最前面
	thirdPartyPkgs := make(map[string]bool)
	if pmOut, err := m.runner.Shell(cctx, serial, "pm list packages -3"); err == nil {
		for _, l := range strings.Split(pmOut, "\n") {
			l = strings.TrimSpace(strings.TrimPrefix(l, "package:"))
			if l != "" {
				thirdPartyPkgs[l] = true
			}
		}
	}

	out, err := m.runner.Shell(cctx, serial, "cmd package query-receivers --brief -a android.app.action.DEVICE_ADMIN_ENABLED")
	if err == nil {
		var sysComponents []string
		for _, line := range strings.Split(out, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "priority=") || !strings.Contains(line, "/") {
				continue
			}
			// 可能是 "com.company.mdm/.AdminReceiver"
			fields := strings.Fields(line)
			comp := fields[0]
			if !strings.Contains(comp, "/") {
				continue
			}
			pkg := strings.SplitN(comp, "/", 2)[0]
			if seen[comp] {
				continue
			}
			seen[comp] = true
			if thirdPartyPkgs[pkg] {
				components = append(components, comp)
			} else {
				sysComponents = append(sysComponents, comp)
			}
		}
		components = append(components, sysComponents...)
	}

	return components, nil
}
