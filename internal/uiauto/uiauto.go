package uiauto

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"dopo/internal/rules"
	"dopo/pkg/adb"
)

// UINode 表示从 uiautomator dump XML 中解析出的一个屏幕控件节点
type UINode struct {
	Text        string `json:"text"`
	ContentDesc string `json:"contentDesc"`
	ResourceID  string `json:"resourceId"`
	ClassName   string `json:"className"`
	PackageName string `json:"packageName"`
	Checkable   bool   `json:"checkable"`
	Checked     bool   `json:"checked"`
	Clickable   bool   `json:"clickable"`
	Enabled     bool   `json:"enabled"`
	Bounds      [4]int `json:"bounds"` // [x1, y1, x2, y2]
	CenterX     int    `json:"centerX"`
	CenterY     int    `json:"centerY"`
}

// MdmBindingInfo 从手机端 MDM 客户端自动提取的 UEM 服务器地址与当前绑定账号信息
type MdmBindingInfo struct {
	Serial     string `json:"serial"`
	Package    string `json:"package"`
	UserName   string `json:"userName"`
	ServerURL  string `json:"serverUrl"`
	AppVersion string `json:"appVersion"`
	PageState  string `json:"pageState"` // "workbench" | "login" | "activation" | "unknown"
}

// Automator 负责通过 ADB 自动固化开发者选项、唤醒常亮屏幕及通过 UIAutomator 自动代点开关与弹窗
type Automator struct {
	runner *adb.Runner
}

func NewAutomator(runner *adb.Runner) *Automator {
	return &Automator{runner: runner}
}

var wmSizeRegex = regexp.MustCompile(`(\d+)x(\d+)`)

// getScreenSize 动态获取手机真实分辨率 (W, H)，避免写死像素坐标在不同机型上滑偏
func (a *Automator) getScreenSize(ctx context.Context, serial string) (int, int) {
	out, err := a.runner.Shell(ctx, serial, "wm", "size")
	if err == nil {
		matches := wmSizeRegex.FindAllStringSubmatch(out, -1)
		if len(matches) > 0 {
			last := matches[len(matches)-1]
			w, _ := strconv.Atoi(last[1])
			h, _ := strconv.Atoi(last[2])
			if w > 200 && h > 200 {
				return w, h
			}
		}
	}
	return 1080, 2400
}

// disableAnimationsTemporarily 临时关闭系统三大过渡动画，解决 uiautomator dump 等待动画静止超时报错问题
func (a *Automator) disableAnimationsTemporarily(ctx context.Context, serial string) func() {
	_, _ = a.runner.Shell(ctx, serial, "settings put global window_animation_scale 0; settings put global transition_animation_scale 0; settings put global animator_duration_scale 0")
	return func() {
		rCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		_, _ = a.runner.Shell(rCtx, serial, "settings put global window_animation_scale 1; settings put global transition_animation_scale 1; settings put global animator_duration_scale 1")
	}
}

// SolidifyDevSettings 自动唤醒屏幕、设置插电常亮、固化开发者选项与基础 ADB 开关、关闭安装包验证拦截
func (a *Automator) SolidifyDevSettings(ctx context.Context, serial string, logFn func(string)) error {
	cctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()

	if logFn != nil {
		logFn("⚡ 正在唤醒屏幕并固化开发者选项、USB 调试与防锁屏常亮设置...")
	}

	w, h := a.getScreenSize(cctx, serial)
	// 自底向上滑动解锁手势 (按真实分辨率百分比计算: 50% W, 80% H -> 25% H)
	swipeUnlockCmd := fmt.Sprintf("input keyevent 224 && wm dismiss-keyguard && input swipe %d %d %d %d 200",
		w/2, h*80/100, w/2, h*25/100)
	_, _ = a.runner.Shell(cctx, serial, swipeUnlockCmd)

	cmds := [][]string{
		{"svc", "power", "stayon", "true"},
		{"settings", "put", "global", "stay_on_while_plugged_in", "7"},
		{"settings", "put", "system", "screen_off_timeout", "600000"},
		{"settings", "put", "global", "development_settings_enabled", "1"},
		{"settings", "put", "global", "adb_enabled", "1"},
		{"settings", "put", "global", "verifier_verify_adb_installs", "0"},
		{"settings", "put", "global", "package_verifier_enable", "0"},
		{"settings", "put", "secure", "adb_secure", "0"},
		{"settings", "put", "global", "adb_install_need_confirm", "0"},
	}

	for _, args := range cmds {
		_, _ = a.runner.Shell(cctx, serial, args...)
	}

	if logFn != nil {
		logFn(fmt.Sprintf("✅ 已完成开发者模式固化 (分辨率 %dx%d, development_settings_enabled=1, stay_on=true)", w, h))
	}
	return nil
}

// AutoEnableRomSecuritySwitches 自动跳转到开发者选项并通过外置规则库 + UIAutomator 寻路代点国产 ROM 二级安全开关与倒计时弹窗
func (a *Automator) AutoEnableRomSecuritySwitches(ctx context.Context, serial string, logFn func(string)) error {
	_ = rules.Global().Reload()
	_ = a.SolidifyDevSettings(ctx, serial, logFn)

	restoreAnim := a.disableAnimationsTemporarily(ctx, serial)
	defer restoreAnim()

	brandOut, _ := a.runner.Shell(ctx, serial, "getprop", "ro.product.brand")
	miuiVer, _ := a.runner.Shell(ctx, serial, "getprop", "ro.miui.ui.version.name")
	hyperVer, _ := a.runner.Shell(ctx, serial, "getprop", "ro.mi.os.version.name")
	oppoVer, _ := a.runner.Shell(ctx, serial, "getprop", "ro.build.version.opporom")
	vivoVer, _ := a.runner.Shell(ctx, serial, "getprop", "ro.vivo.os.build.display.id")
	emuiVer, _ := a.runner.Shell(ctx, serial, "getprop", "ro.build.version.emui")

	romHint := strings.Join([]string{miuiVer, hyperVer, oppoVer, vivoVer, emuiVer}, " ")
	brandRule := rules.Global().ForBrand(brandOut, romHint)
	lowerBrand := strings.ToLower(strings.TrimSpace(brandOut))

	// 小米安全设置若已开启则直接跳过
	if miuiVer != "" || hyperVer != "" || strings.Contains(lowerBrand, "xiaomi") || strings.Contains(lowerBrand, "redmi") {
		secInput, _ := a.runner.Shell(ctx, serial, "getprop", "persist.security.adbinput")
		secInstall, _ := a.runner.Shell(ctx, serial, "getprop", "persist.security.adbinstall")
		if strings.TrimSpace(secInput) == "1" && strings.TrimSpace(secInstall) == "1" {
			if logFn != nil {
				logFn("✅ 检测到小米「USB 调试（安全设置）」与「USB 安装」均已开启")
			}
			return nil
		}
	}

	targetKeywords := brandRule.DevSwitchKeywords
	if len(targetKeywords) == 0 {
		if logFn != nil {
			logFn(fmt.Sprintf("✅ [%s] 无需额外开启开发者二级安全开关，直接进入下一步", strings.TrimSpace(brandOut)))
		}
		return nil
	}

	if logFn != nil {
		logFn("📱 正在手机屏幕上自动打开「开发者选项」界面...")
	}
	_, err := a.runner.Shell(ctx, serial, "am", "start", "--activity-clear-task", "-a", "android.settings.APPLICATION_DEVELOPMENT_SETTINGS")
	if err != nil {
		return fmt.Errorf("打开开发者选项失败: %w", err)
	}
	time.Sleep(900 * time.Millisecond)

	if logFn != nil {
		logFn(fmt.Sprintf("🔍 已加载 [%s] 品牌规则，正在扫描开关: %s ...", strings.TrimSpace(brandOut), strings.Join(targetKeywords, " / ")))
	}

	w, h := a.getScreenSize(ctx, serial)
	foundAndClicked := false
	injectionBlocked := false

	for scrollStep := 0; scrollStep < 6; scrollStep++ {
		nodes, dumpErr := a.dumpScreenNodes(ctx, serial)
		if dumpErr == nil && len(nodes) > 0 {
			if clickedDialog := a.tryClickConfirmDialog(ctx, serial, nodes, brandRule.ConfirmButtons, logFn); clickedDialog {
				time.Sleep(800 * time.Millisecond)
				nodes, _ = a.dumpScreenNodes(ctx, serial)
			}

			for _, kw := range targetKeywords {
				if node, ok := findNodeByKeyword(nodes, kw); ok {
					if isSwitchRowAlreadyChecked(nodes, node) {
						if logFn != nil {
							logFn(fmt.Sprintf("✅ 开关「%s」已处于开启状态", kw))
						}
						continue
					}
					if logFn != nil {
						logFn(fmt.Sprintf("🎯 定位到开关「%s」坐标 (%d, %d)，正在执行自动点击...", kw, node.CenterX, node.CenterY))
					}
					tapOut, tapErr := a.tap(ctx, serial, node.CenterX, node.CenterY)
					if tapErr != nil || strings.Contains(tapOut, "INJECT_EVENTS") || strings.Contains(tapOut, "SecurityException") {
						injectionBlocked = true
						if logFn != nil {
							logFn(fmt.Sprintf("⚠️ 系统在开启「%s」前限制了 ADB 模拟点击，已自动停留在「开发者选项」界面，请在手机上手动点开「%s」开关！", kw, kw))
						}
						break
					}
					foundAndClicked = true
					time.Sleep(700 * time.Millisecond)
					a.handleCountdownDialogs(ctx, serial, brandRule.ConfirmButtons, logFn)
				}
			}
		}

		if foundAndClicked || injectionBlocked {
			break
		}

		// 按真实分辨率百分比向下滚动一屏 (50% W, 75% H -> 28% H)
		swipeOut, swipeErr := a.runner.Shell(ctx, serial, "input", "swipe",
			strconv.Itoa(w/2), strconv.Itoa(h*75/100), strconv.Itoa(w/2), strconv.Itoa(h*28/100), "280")
		if swipeErr != nil || strings.Contains(swipeOut, "INJECT_EVENTS") || strings.Contains(swipeOut, "SecurityException") {
			if logFn != nil {
				logFn("ℹ️ 系统限制了未授权前的 ADB 滑动注入，已停留在「开发者选项」界面，请手动下滑开启安全开关。")
			}
			break
		}
		time.Sleep(550 * time.Millisecond)
	}

	return nil
}

// WatchAndClickInstallDialogs 在安装 APK 期间后台循环监测手机屏幕上的「继续安装 / 允许 / 安装」拦截弹窗并自动点击
func (a *Automator) WatchAndClickInstallDialogs(ctx context.Context, serial string, logFn func(string)) {
	brandOut, _ := a.runner.Shell(ctx, serial, "getprop", "ro.product.brand")
	brandRule := rules.Global().ForBrand(brandOut, "")

	ticker := time.NewTicker(1500 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			nodes, err := a.dumpScreenNodes(ctx, serial)
			if err != nil || len(nodes) == 0 {
				continue
			}
			_ = a.tryClickConfirmDialog(ctx, serial, nodes, brandRule.ConfirmButtons, logFn)
		}
	}
}

func (a *Automator) handleCountdownDialogs(ctx context.Context, serial string, confirmButtons []string, logFn func(string)) {
	deadline := time.Now().Add(22 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return
		default:
		}

		nodes, err := a.dumpScreenNodes(ctx, serial)
		if err != nil || len(nodes) == 0 {
			time.Sleep(800 * time.Millisecond)
			continue
		}

		waitingCountdown := false
		for _, n := range nodes {
			if !n.Enabled && isConfirmButtonText(n.Text, confirmButtons) {
				waitingCountdown = true
				if logFn != nil {
					logFn(fmt.Sprintf("⏳ 检测到安全确认倒计时按钮「%s」，等待倒计时结束自动点击...", n.Text))
				}
				break
			}
		}

		if a.tryClickConfirmDialog(ctx, serial, nodes, confirmButtons, logFn) {
			time.Sleep(900 * time.Millisecond)
			continue
		}

		if !waitingCountdown {
			return
		}
		time.Sleep(950 * time.Millisecond)
	}
}

func (a *Automator) tryClickConfirmDialog(ctx context.Context, serial string, nodes []UINode, confirmKeywords []string, logFn func(string)) bool {
	if len(confirmKeywords) == 0 {
		confirmKeywords = rules.Global().ForBrand("", "").ConfirmButtons
	}

	// 1. 先检查并勾选风险提示复选框（如 vivo「我已了解应用的风险检测结果」、华为「已了解此应用存在风险」等）
	if riskNode, found := findUncheckedRiskCheckbox(nodes, rules.Global().RiskCheckboxKeywords()); found {
		label := strings.TrimSpace(riskNode.Text)
		if label == "" {
			label = strings.TrimSpace(riskNode.ContentDesc)
		}
		if label == "" {
			label = "风险确认勾选框"
		}
		if logFn != nil {
			logFn(fmt.Sprintf("☑️ 自动勾选风险确认项:「%s」(%d, %d)", label, riskNode.CenterX, riskNode.CenterY))
		}
		_, _ = a.tap(ctx, serial, riskNode.CenterX, riskNode.CenterY)
		time.Sleep(350 * time.Millisecond)
		// 勾选后顺带尝试点击下方确认按钮（如「继续安装」）
	}

	for _, kw := range confirmKeywords {
		for _, n := range nodes {
			if !n.Enabled || !isDialogActionButton(n) {
				continue
			}
			// 绝不点击系统状态栏/控制中心 (防止误触下拉快捷开关如 Wi-Fi、飞行模式、蓝牙)
			if n.PackageName == "com.android.systemui" {
				continue
			}
			if n.PackageName == "com.android.settings" && kw != "确定" && kw != "下一步" && kw != "接受" && kw != "仍然开启" && kw != "删除" && kw != "移除" {
				continue
			}
			txt := strings.TrimSpace(n.Text)
			desc := strings.TrimSpace(n.ContentDesc)
			if matchConfirmLabel(txt, kw) || matchConfirmLabel(desc, kw) {
				label := txt
				if label == "" {
					label = desc
				}
				if logFn != nil {
					logFn(fmt.Sprintf("🤖 自动点击弹窗确认按钮:「%s」(%d, %d)", label, n.CenterX, n.CenterY))
				}
				_, _ = a.tap(ctx, serial, n.CenterX, n.CenterY)
				return true
			}
		}
	}
	return false
}

func isDialogActionButton(n UINode) bool {
	cls := strings.ToLower(n.ClassName)
	rid := strings.ToLower(n.ResourceID)
	if strings.Contains(cls, "button") {
		return true
	}
	if strings.Contains(rid, "button") || strings.Contains(rid, "btn") ||
		strings.Contains(rid, "confirm") || strings.Contains(rid, "positive") ||
		strings.Contains(rid, "allow") || strings.Contains(rid, "vbutton_title") {
		return true
	}
	return false
}

// findUncheckedRiskCheckbox 查找当前屏幕上未勾选的风险确认复选框（如 vivo「我已了解应用的风险检测结果」）
func findUncheckedRiskCheckbox(nodes []UINode, riskKeywords []string) (UINode, bool) {
	for _, n := range nodes {
		if !n.Enabled {
			continue
		}
		txt := strings.TrimSpace(n.Text)
		desc := strings.TrimSpace(n.ContentDesc)
		matched := false
		for _, kw := range riskKeywords {
			if kw != "" && (strings.Contains(txt, kw) || strings.Contains(desc, kw)) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}

		// 情况 1：文字节点本身就是 CheckBox / checkable
		if n.Checkable || strings.Contains(strings.ToLower(n.ClassName), "checkbox") {
			if n.Checked {
				return UINode{}, false
			}
			return n, true
		}

		// 情况 2：文字节点同一水平行存在独立的 CheckBox / Checkable 控件
		yMin := n.Bounds[1] - 45
		yMax := n.Bounds[3] + 45
		foundRowCheckable := false
		for _, sib := range nodes {
			if (sib.Checkable || strings.Contains(strings.ToLower(sib.ClassName), "checkbox")) &&
				sib.CenterY >= yMin && sib.CenterY <= yMax {
				foundRowCheckable = true
				if sib.Checked {
					return UINode{}, false
				}
				return sib, true
			}
		}

		// 情况 3：自定义样式勾选行（无标准 checkable 属性，直接点击文字行自身）
		if !foundRowCheckable && n.CenterX > 0 && n.CenterY > 0 {
			return n, true
		}
	}
	return UINode{}, false
}

func isConfirmButtonText(txt string, confirmKeywords []string) bool {
	txt = strings.TrimSpace(txt)
	if txt == "" {
		return false
	}
	for _, p := range confirmKeywords {
		if strings.HasPrefix(txt, p) {
			return true
		}
	}
	return false
}

func matchConfirmLabel(actual, keyword string) bool {
	if actual == "" || keyword == "" {
		return false
	}
	if actual == keyword {
		return true
	}
	if len(actual) <= len(keyword)+8 && strings.HasPrefix(actual, keyword) {
		return true
	}
	return false
}

func (a *Automator) tap(ctx context.Context, serial string, x, y int) (string, error) {
	return a.runner.Shell(ctx, serial, "input", "tap", strconv.Itoa(x), strconv.Itoa(y))
}

func (a *Automator) dumpScreenNodes(ctx context.Context, serial string) ([]UINode, error) {
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	out, err := a.runner.Shell(cctx, serial, "uiautomator dump /sdcard/dopo_ui.xml && cat /sdcard/dopo_ui.xml")
	if err != nil || !strings.Contains(out, "<hierarchy") {
		return nil, fmt.Errorf("uiautomator dump 失败: %w", err)
	}
	return parseUINodes(out), nil
}

var (
	nodeTagRegex = regexp.MustCompile(`<node\s+([^>]+)>`)
	attrKVRegex  = regexp.MustCompile(`([a-zA-Z0-9_-]+)="([^"]*)"`)
	boundsRegex  = regexp.MustCompile(`\[(\d+),(\d+)\]\[(\d+),(\d+)\]`)
)

func parseUINodes(xmlStr string) []UINode {
	matches := nodeTagRegex.FindAllStringSubmatch(xmlStr, -1)
	nodes := make([]UINode, 0, len(matches))

	for _, m := range matches {
		attrPart := m[1]
		kvMatches := attrKVRegex.FindAllStringSubmatch(attrPart, -1)
		var n UINode
		n.Enabled = true
		for _, kv := range kvMatches {
			k := kv[1]
			v := kv[2]
			switch k {
			case "text":
				n.Text = v
			case "content-desc":
				n.ContentDesc = v
			case "resource-id":
				n.ResourceID = v
			case "class":
				n.ClassName = v
			case "package":
				n.PackageName = v
			case "checkable":
				n.Checkable = v == "true"
			case "checked":
				n.Checked = v == "true"
			case "clickable":
				n.Clickable = v == "true"
			case "enabled":
				n.Enabled = v == "true"
			case "bounds":
				bm := boundsRegex.FindStringSubmatch(v)
				if len(bm) == 5 {
					x1, _ := strconv.Atoi(bm[1])
					y1, _ := strconv.Atoi(bm[2])
					x2, _ := strconv.Atoi(bm[3])
					y2, _ := strconv.Atoi(bm[4])
					n.Bounds = [4]int{x1, y1, x2, y2}
					n.CenterX = (x1 + x2) / 2
					n.CenterY = (y1 + y2) / 2
				}
			}
		}
		if n.CenterX > 0 && n.CenterY > 0 {
			nodes = append(nodes, n)
		}
	}
	return nodes
}

func findNodeByKeyword(nodes []UINode, keyword string) (UINode, bool) {
	kwLower := strings.ToLower(keyword)
	for _, n := range nodes {
		if strings.Contains(strings.ToLower(n.Text), kwLower) ||
			strings.Contains(strings.ToLower(n.ContentDesc), kwLower) {
			return n, true
		}
	}
	return UINode{}, false
}

// AutoRemoveSyncAccountsUI 打开系统「用户与账号」设置页并通过外置多品牌规则库 + UIAutomator 自动移除阻碍 DO 激活的第三方同步账号
func (a *Automator) AutoRemoveSyncAccountsUI(ctx context.Context, serial string, logFn func(string)) error {
	_ = rules.Global().Reload()
	restoreAnim := a.disableAnimationsTemporarily(ctx, serial)
	defer restoreAnim()

	brandOut, _ := a.runner.Shell(ctx, serial, "getprop", "ro.product.brand")
	brandRule := rules.Global().ForBrand(brandOut, "")

	if logFn != nil {
		logFn("🤖 检测到第三方同步账号残留，正在打开「用户与账号」并按品牌规则自动清理...")
	}

	_, _ = a.runner.Shell(ctx, serial, "input", "keyevent", "224")
	_, _ = a.runner.Shell(ctx, serial, "wm", "dismiss-keyguard")

	for round := 0; round < 5; round++ {
		_, _ = a.runner.Shell(ctx, serial, "am", "start", "-a", "android.settings.SYNC_SETTINGS")
		time.Sleep(900 * time.Millisecond)

		nodes, err := a.dumpScreenNodes(ctx, serial)
		if err != nil || len(nodes) == 0 {
			return err
		}

		if a.executeAccountDeleteSteps(ctx, serial, nodes, brandRule.AccountDeleteSteps, logFn) {
			time.Sleep(700 * time.Millisecond)
			continue
		}

		accNode, found := findThirdPartyAccountRow(nodes)
		if !found {
			break
		}

		if logFn != nil {
			logFn(fmt.Sprintf("🎯 定位到冲突同步账号项「%s」(%d, %d)，正在自动点击进入并移除...", accNode.Text, accNode.CenterX, accNode.CenterY))
		}
		_, _ = a.tap(ctx, serial, accNode.CenterX, accNode.CenterY)
		time.Sleep(800 * time.Millisecond)

		detailNodes, err := a.dumpScreenNodes(ctx, serial)
		if err == nil && len(detailNodes) > 0 {
			a.executeAccountDeleteSteps(ctx, serial, detailNodes, brandRule.AccountDeleteSteps, logFn)
		}
	}

	return nil
}

// executeAccountDeleteSteps 兼容小米「更多 -> 删除账号 -> 确定」、华为「删除帐户 -> 删除」、vivo「删除账号 -> 确定」、三星「移除账户」
func (a *Automator) executeAccountDeleteSteps(ctx context.Context, serial string, nodes []UINode, deleteSteps []string, logFn func(string)) bool {
	if len(deleteSteps) == 0 {
		deleteSteps = []string{"更多", "删除账号", "删除帐户", "移除账户", "移除账号", "删除", "移除", "确定"}
	}

	clickedAny := false
	// 最多连续匹配 3 步 (如: 更多 -> 删除账号 -> 确定)
	curNodes := nodes
	for step := 0; step < 3; step++ {
		matchedInStep := false
		// 优先匹配明确的「删除账号/删除帐户/移除账户」，若无则匹配「更多」
		for _, kw := range deleteSteps {
			if kw == "确定" && step == 0 {
				continue
			}
			for _, n := range curNodes {
				txt := strings.TrimSpace(n.Text)
				desc := strings.TrimSpace(n.ContentDesc)
				if txt == kw || desc == kw {
					if logFn != nil {
						logFn(fmt.Sprintf("🗑️ 自动点击账号操作按钮「%s」(%d, %d)...", kw, n.CenterX, n.CenterY))
					}
					_, _ = a.tap(ctx, serial, n.CenterX, n.CenterY)
					clickedAny = true
					matchedInStep = true
					time.Sleep(700 * time.Millisecond)
					if nextNodes, err := a.dumpScreenNodes(ctx, serial); err == nil && len(nextNodes) > 0 {
						curNodes = nextNodes
					}
					break
				}
			}
			if matchedInStep {
				break
			}
		}
		if !matchedInStep {
			break
		}
	}
	return clickedAny
}

func findThirdPartyAccountRow(nodes []UINode) (UINode, bool) {
	reg := rules.Global()
	for _, n := range nodes {
		txt := strings.TrimSpace(n.Text)
		if reg.IsIgnoredAccountTitle(txt) {
			continue
		}
		if n.ResourceID == "android:id/title" || strings.HasSuffix(n.ResourceID, ":id/title") {
			return n, true
		}
	}
	return UINode{}, false
}

// AutoDeprovisionMdmApp 根据 rules.json 中的 mdmDeprovisionRules 自动触发非 testOnly 正式版 MDM 的内置解绑流程
func (a *Automator) AutoDeprovisionMdmApp(ctx context.Context, serial, pkgName string, logFn func(string)) error {
	_ = rules.Global().Reload()
	rule, ok := rules.Global().ForMdmPackage(pkgName)
	if !ok {
		return fmt.Errorf("rules.json 中未配置包名 %s 的自动化解绑规则", pkgName)
	}

	restoreAnim := a.disableAnimationsTemporarily(ctx, serial)
	defer restoreAnim()

	if logFn != nil {
		logFn(fmt.Sprintf("🤖 已匹配解绑规则 [%s]，正在启动 UIAutomator 自动触发内置解绑...", rule.Description))
	}

	// 1. 先尝试规则中配置的广播解绑
	for _, action := range rule.BroadcastActions {
		if action != "" {
			_, _ = a.runner.Shell(ctx, serial, "am", "broadcast", "-a", action, "-p", pkgName)
		}
	}

	// 2. 唤醒屏幕并拉起 MDM 主界面
	_, _ = a.runner.Shell(ctx, serial, "input", "keyevent", "224")
	_, _ = a.runner.Shell(ctx, serial, "wm", "dismiss-keyguard")
	_, _ = a.runner.Shell(ctx, serial, "monkey", "-p", pkgName, "-c", "android.intent.category.LAUNCHER", "1")
	time.Sleep(1500 * time.Millisecond)

	nodes, err := a.dumpScreenNodes(ctx, serial)
	if err != nil {
		return err
	}
	nodes = a.clearPermissionPopups(ctx, serial, nodes, logFn)

	// 3. 严格校验当前是否为「未激活」的激活页面 (DeviceActivationActivity / 包含「激活」按钮)
	// 若不是激活页面（如已登录在「工作台」或处于「登录」页），绝不执行无效的退出登录，直接提示操作者改用「已激活：密码退管/卸载」
	focusOut, _ := a.runner.Shell(ctx, serial, "dumpsys window | grep -E 'mCurrentFocus|mFocusedApp'")
	isActivationPage := strings.Contains(focusOut, "DeviceActivationActivity")
	if !isActivationPage {
		if _, hasActBtn := findExactTextNode(nodes, "激活"); hasActBtn {
			isActivationPage = true
		}
	}
	if !isActivationPage {
		return fmt.Errorf("检测到客户端当前不在「激活」页面（说明设备已在 UEM 激活绑定），已中止操作且未退出登录。请点击「🔑 已激活：密码退管/卸载」按钮进行退管！")
	}

	// 4. 在未激活的激活页定位长按解绑触发点 (按 rules.json 中的 resource-id 或文字关键字匹配)
	var targetNode *UINode
	for i := range nodes {
		n := nodes[i]
		for _, rid := range rule.LongPressResourceIds {
			if rid != "" && (n.ResourceID == rid || strings.HasSuffix(n.ResourceID, rid)) {
				targetNode = &n
				break
			}
		}
		if targetNode != nil {
			break
		}
		for _, kw := range rule.LongPressTextKeywords {
			if kw != "" && strings.Contains(n.Text, kw) {
				targetNode = &n
				break
			}
		}
		if targetNode != nil {
			break
		}
	}

	if targetNode == nil {
		return fmt.Errorf("未在当前界面找到 rules.json 配置的长按解绑节点")
	}

	durMs := rule.LongPressDurationMs
	if durMs <= 0 {
		durMs = 1500
	}
	waitMs := rule.PostWaitMs
	if waitMs <= 0 {
		waitMs = 6800
	}

	if logFn != nil {
		logFn(fmt.Sprintf("🎯 已定位到内置解绑入口「%s」(%d, %d)，正在执行 %dms 长按并等待 %dms 内部清理完成...",
			targetNode.Text, targetNode.CenterX, targetNode.CenterY, durMs, waitMs))
	}
	cx := strconv.Itoa(targetNode.CenterX)
	cy := strconv.Itoa(targetNode.CenterY)
	_, _ = a.runner.Shell(ctx, serial, "input", "swipe", cx, cy, cx, cy, strconv.Itoa(durMs))

	time.Sleep(time.Duration(waitMs) * time.Millisecond)
	return nil
}

func findExactTextNode(nodes []UINode, txt string) (UINode, bool) {
	for _, n := range nodes {
		if strings.TrimSpace(n.Text) == txt {
			return n, true
		}
	}
	return UINode{}, false
}

var serverAddrRegex = regexp.MustCompile(`(?i)(https?://[^\s\x00-\x1f]+|\b\d{1,3}(?:\.\d{1,3}){3}(?::\d+)?\b|[a-z0-9][-a-z0-9.]*\.(?:com|cn|net|org|io|top|gov|edu)(?::\d+)?)`)

// InspectMdmBindingInfo 自动打开手机端 MDM 的「设置」和「关于我们」，提取当前绑定的账号名 (如 test) 和 UEM 服务器地址
func (a *Automator) InspectMdmBindingInfo(ctx context.Context, serial, pkgName string, logFn func(string)) (*MdmBindingInfo, error) {
	if strings.TrimSpace(pkgName) == "" {
		pkgName = "com.cy.mdm"
	}
	restoreAnim := a.disableAnimationsTemporarily(ctx, serial)
	defer restoreAnim()

	info := &MdmBindingInfo{
		Serial:    serial,
		Package:   pkgName,
		PageState: "unknown",
	}

	if logFn != nil {
		logFn(fmt.Sprintf("📱 正在拉起 %s 自动读取绑定账号与 UEM 服务器地址...", pkgName))
	}

	_, _ = a.runner.Shell(ctx, serial, "input", "keyevent", "224")
	_, _ = a.runner.Shell(ctx, serial, "wm", "dismiss-keyguard")
	_, _ = a.runner.Shell(ctx, serial, "monkey", "-p", pkgName, "-c", "android.intent.category.LAUNCHER", "1")
	time.Sleep(1500 * time.Millisecond)

	nodes, err := a.dumpScreenNodes(ctx, serial)
	if err != nil {
		return info, err
	}
	nodes = a.clearPermissionPopups(ctx, serial, nodes, logFn)

	// 判断当前所处页面
	if _, ok := findExactTextNode(nodes, "激活"); ok {
		info.PageState = "activation"
	} else if _, ok := findExactTextNode(nodes, "登录"); ok {
		info.PageState = "login"
		for _, n := range nodes {
			if strings.HasSuffix(n.ResourceID, ":id/user_name") && strings.TrimSpace(n.Text) != "" && n.Text != "账号" {
				info.UserName = strings.TrimSpace(n.Text)
			}
			if strings.HasSuffix(n.ResourceID, ":id/client_version") {
				info.AppVersion = strings.TrimSpace(n.Text)
			}
		}
		return info, nil
	} else {
		info.PageState = "workbench"
	}

	// 若在工作台首页，点击「设置」
	if setNode, ok := findExactTextNode(nodes, "设置"); ok {
		if logFn != nil {
			logFn("📱 进入「设置」页面读取绑定账号...")
		}
		_, _ = a.tap(ctx, serial, setNode.CenterX, setNode.CenterY)
		time.Sleep(1000 * time.Millisecond)
		nodes, _ = a.dumpScreenNodes(ctx, serial)
	}

	// 从设置页顶部提取当前绑定账号 (com.cy.mdm:id/tv_user_name)
	for _, n := range nodes {
		if strings.HasSuffix(n.ResourceID, ":id/tv_user_name") && strings.TrimSpace(n.Text) != "" {
			info.UserName = strings.TrimSpace(n.Text)
			break
		}
	}

	// 点击「关于我们」提取 UEM 服务器地址
	if aboutNode, ok := findExactTextNode(nodes, "关于我们"); ok {
		if logFn != nil {
			logFn("📱 进入「关于我们」提取 UEM 服务器地址...")
		}
		_, _ = a.tap(ctx, serial, aboutNode.CenterX, aboutNode.CenterY)
		time.Sleep(1000 * time.Millisecond)
		aboutNodes, err := a.dumpScreenNodes(ctx, serial)
		if err == nil {
			for _, n := range aboutNodes {
				txt := strings.TrimSpace(n.Text)
				if txt == "" {
					continue
				}
				if info.ServerURL == "" {
					if m := serverAddrRegex.FindString(txt); m != "" {
						if !strings.HasPrefix(strings.ToLower(m), "http") {
							m = "https://" + m
						}
						info.ServerURL = m
					}
				}
				if info.AppVersion == "" && (strings.Contains(txt, "版本") || strings.Contains(txt, "6.2.")) {
					info.AppVersion = txt
				}
			}
		}
		// 返回到「设置」主界面，方便紧接着执行取消激活
		_, _ = a.runner.Shell(ctx, serial, "input", "keyevent", "4")
		time.Sleep(500 * time.Millisecond)
	}

	if logFn != nil {
		logFn(fmt.Sprintf("✅ 读取完成 -> 绑定账号: [%s], UEM 服务器: [%s]", info.UserName, info.ServerURL))
	}
	return info, nil
}

// DeactivateWithPassword 自动导航至「设置 -> 账号与安全 -> 取消激活」，填入 UEM 后台获取的取消激活密码并点击确认清除 DO
func (a *Automator) DeactivateWithPassword(ctx context.Context, serial, pkgName, cancelPwd string, logFn func(string)) error {
	cancelPwd = strings.TrimSpace(cancelPwd)
	if cancelPwd == "" {
		return fmt.Errorf("取消激活密码不能为空")
	}
	if strings.TrimSpace(pkgName) == "" {
		pkgName = "com.cy.mdm"
	}

	restoreAnim := a.disableAnimationsTemporarily(ctx, serial)
	defer restoreAnim()

	if logFn != nil {
		logFn("🔑 正在启动「取消激活密码」全自动退管流程...")
	}

	_, _ = a.runner.Shell(ctx, serial, "input", "keyevent", "224")
	_, _ = a.runner.Shell(ctx, serial, "wm", "dismiss-keyguard")
	_, _ = a.runner.Shell(ctx, serial, "monkey", "-p", pkgName, "-c", "android.intent.category.LAUNCHER", "1")
	time.Sleep(1200 * time.Millisecond)

	// 最多 6 步状态机导航直到出现「请输入取消激活密码」输入框
	var pwdEditNode *UINode
	var confirmNode *UINode

	for step := 0; step < 6; step++ {
		nodes, err := a.dumpScreenNodes(ctx, serial)
		if err != nil {
			return fmt.Errorf("读取屏幕控件失败: %w", err)
		}
		nodes = a.clearPermissionPopups(ctx, serial, nodes, logFn)

		// 检查是否停留在未登录的 LoginActivity
		if _, hasLogin := findExactTextNode(nodes, "登录"); hasLogin {
			if _, hasAct := findExactTextNode(nodes, "激活"); !hasAct {
				return fmt.Errorf("当前手机停留在未登录的 LoginActivity，请先在手机上登录账号进入「工作台」后再执行密码取消激活")
			}
		}

		// 检查是否已经弹出「请输入取消激活密码」对话框
		for i := range nodes {
			n := nodes[i]
			if strings.HasSuffix(n.ResourceID, ":id/cancel_activate_dialog_pwd_et") ||
				(strings.Contains(strings.ToLower(n.ClassName), "edittext") && hasAnyText(nodes, "取消激活密码")) {
				pwdEditNode = &n
			}
			if strings.HasSuffix(n.ResourceID, ":id/cancel_activate_confirm_txt") ||
				(strings.TrimSpace(n.Text) == "确认" && hasAnyText(nodes, "取消激活密码")) {
				confirmNode = &n
			}
		}
		if pwdEditNode != nil {
			break
		}

		// 按层级依次导航：取消激活 -> 账号与安全 -> 设置
		if n, ok := findExactTextNode(nodes, "取消激活"); ok {
			if logFn != nil {
				logFn(fmt.Sprintf("📱 自动点击「取消激活」(%d, %d)...", n.CenterX, n.CenterY))
			}
			_, _ = a.tap(ctx, serial, n.CenterX, n.CenterY)
			time.Sleep(900 * time.Millisecond)
			continue
		}
		if n, ok := findExactTextNode(nodes, "账号与安全"); ok {
			if logFn != nil {
				logFn(fmt.Sprintf("📱 自动点击「账号与安全」(%d, %d)...", n.CenterX, n.CenterY))
			}
			_, _ = a.tap(ctx, serial, n.CenterX, n.CenterY)
			time.Sleep(900 * time.Millisecond)
			continue
		}
		if n, ok := findExactTextNode(nodes, "设置"); ok {
			if logFn != nil {
				logFn(fmt.Sprintf("📱 自动点击「设置」(%d, %d)...", n.CenterX, n.CenterY))
			}
			_, _ = a.tap(ctx, serial, n.CenterX, n.CenterY)
			time.Sleep(900 * time.Millisecond)
			continue
		}

		// 若停留在子页面（如「关于我们」），按一次返回键回到「设置」
		_, _ = a.runner.Shell(ctx, serial, "input", "keyevent", "4")
		time.Sleep(700 * time.Millisecond)
	}

	if pwdEditNode == nil {
		return fmt.Errorf("未能自动导航至「请输入取消激活密码」弹窗，请确保手机已登录进入 MDM 工作台或设置页面")
	}

	if logFn != nil {
		logFn(fmt.Sprintf("⌨️ 定位到密码输入框 (%d, %d)，正在自动输入取消激活密码...", pwdEditNode.CenterX, pwdEditNode.CenterY))
	}
	_, _ = a.tap(ctx, serial, pwdEditNode.CenterX, pwdEditNode.CenterY)
	time.Sleep(400 * time.Millisecond)

	// 输入取消激活密码
	escapedPwd := escapeAdbInputText(cancelPwd)
	_, _ = a.runner.Shell(ctx, serial, "input", "text", escapedPwd)
	time.Sleep(450 * time.Millisecond)

	// 重新定位确认按钮（防止输入法弹起导致对话框坐标上移！）
	if afterNodes, err := a.dumpScreenNodes(ctx, serial); err == nil {
		for i := range afterNodes {
			n := afterNodes[i]
			if strings.HasSuffix(n.ResourceID, ":id/cancel_activate_confirm_txt") || strings.TrimSpace(n.Text) == "确认" {
				confirmNode = &n
				break
			}
		}
	}

	if confirmNode == nil {
		return fmt.Errorf("已输入密码但未找到弹窗「确认」按钮")
	}

	if logFn != nil {
		logFn(fmt.Sprintf("✅ 自动点击弹窗「确认」(%d, %d)，等待 6.8 秒清除 Device Owner 状态...", confirmNode.CenterX, confirmNode.CenterY))
	}
	_, _ = a.tap(ctx, serial, confirmNode.CenterX, confirmNode.CenterY)
	// com.cy.mdm 内部调用 removeDeviceOwnerAndAdminActive 有 6000ms postDelayed
	time.Sleep(6800 * time.Millisecond)
	return nil
}

// AutoAllowPermissionPopups 主动抓拍当前屏幕并连续点「允许/同意」清理所有连环弹出的权限/通知弹窗
func (a *Automator) AutoAllowPermissionPopups(ctx context.Context, serial string, maxRounds int, logFn func(string)) {
	if maxRounds <= 0 {
		maxRounds = 10
	}
	nodes, err := a.dumpScreenNodes(ctx, serial)
	if err != nil || len(nodes) == 0 {
		return
	}
	_ = a.clearPermissionPopupsWithLimit(ctx, serial, nodes, maxRounds, logFn)
}

// clearPermissionPopups 检测并自动点「允许/同意」清理打开 MDM 时弹出的系统运行时权限或隐私弹窗
func (a *Automator) clearPermissionPopups(ctx context.Context, serial string, nodes []UINode, logFn func(string)) []UINode {
	return a.clearPermissionPopupsWithLimit(ctx, serial, nodes, 10, logFn)
}

func (a *Automator) clearPermissionPopupsWithLimit(ctx context.Context, serial string, nodes []UINode, maxRounds int, logFn func(string)) []UINode {
	allowKeywords := []string{
		"始终允许", "仅在使用中允许", "使用应用时允许", "本次使用允许", "允许", "同意并继续", "同意",
	}

	cur := nodes
	for round := 0; round < maxRounds; round++ {
		clicked := false
		for _, kw := range allowKeywords {
			for _, n := range cur {
				if !n.Enabled || !isPermissionDialogNode(n) {
					continue
				}
				txt := strings.TrimSpace(n.Text)
				desc := strings.TrimSpace(n.ContentDesc)
				if txt == kw || desc == kw {
					if logFn != nil {
						logFn(fmt.Sprintf("🛡️ 检测到权限/通知弹窗 (%d/%d)，自动点击「%s」(%d, %d)...", round+1, maxRounds, kw, n.CenterX, n.CenterY))
					}
					_, _ = a.tap(ctx, serial, n.CenterX, n.CenterY)
					clicked = true
					time.Sleep(650 * time.Millisecond)
					if next, err := a.dumpScreenNodes(ctx, serial); err == nil && len(next) > 0 {
						cur = next
					}
					break
				}
			}
			if clicked {
				break
			}
		}
		if !clicked {
			break
		}
	}
	return cur
}

func isPermissionDialogNode(n UINode) bool {
	pkg := strings.ToLower(n.PackageName)
	isPermPkg := strings.Contains(pkg, "permission") ||
		strings.Contains(pkg, "security") ||
		strings.Contains(pkg, "secure") ||
		strings.Contains(pkg, "safecenter") ||
		pkg == "android"
	if isPermPkg && isDialogActionButton(n) {
		return true
	}
	// 部分弹窗（如应用内隐私协议弹窗）使用标准 permission_allow_button 或 button1
	rid := strings.ToLower(n.ResourceID)
	if strings.Contains(rid, "permission_allow") || rid == "android:id/button1" {
		return true
	}
	return false
}

func hasAnyText(nodes []UINode, substr string) bool {
	for _, n := range nodes {
		if strings.Contains(n.Text, substr) {
			return true
		}
	}
	return false
}

func escapeAdbInputText(s string) string {
	// 对 shell 特殊字符做转义，避免密码中的 @ # & $ ( ) 空格被 sh 解析
	replacer := strings.NewReplacer(
		`\`, `\\`,
		` `, `%s`,
		`"`, `\"`,
		`'`, `\'`,
		`&`, `\&`,
		`|`, `\|`,
		`;`, `\;`,
		`<`, `\<`,
		`>`, `\>`,
		`(`, `\(`,
		`)`, `\)`,
		`$`, `\$`,
		"`", "\\`",
	)
	return replacer.Replace(s)
}

// CaptureInteractiveNodes 抓拍当前手机屏幕上所有带文字或 ResourceID 的交互控件，供可视化教学收录进 rules.json
func (a *Automator) CaptureInteractiveNodes(ctx context.Context, serial string) ([]UINode, error) {
	restoreAnim := a.disableAnimationsTemporarily(ctx, serial)
	defer restoreAnim()

	nodes, err := a.dumpScreenNodes(ctx, serial)
	if err != nil {
		return nil, err
	}

	var result []UINode
	seen := make(map[string]bool)
	for _, n := range nodes {
		txt := strings.TrimSpace(n.Text)
		desc := strings.TrimSpace(n.ContentDesc)
		rid := strings.TrimSpace(n.ResourceID)
		if txt == "" && desc == "" && rid == "" {
			continue
		}
		key := fmt.Sprintf("%s|%s|%s|%d,%d", txt, desc, rid, n.CenterX, n.CenterY)
		if seen[key] {
			continue
		}
		seen[key] = true
		result = append(result, n)
	}
	return result, nil
}

// isSwitchRowAlreadyChecked 判断同一水平行高度范围内是否存在已经 checked="true" 的开关组件
func isSwitchRowAlreadyChecked(nodes []UINode, labelNode UINode) bool {
	yMin := labelNode.Bounds[1] - 40
	yMax := labelNode.Bounds[3] + 40
	for _, n := range nodes {
		if (n.Checkable || strings.Contains(strings.ToLower(n.ClassName), "switch") || strings.Contains(strings.ToLower(n.ClassName), "checkbox")) &&
			n.CenterY >= yMin && n.CenterY <= yMax {
			if n.Checked {
				return true
			}
		}
	}
	return false
}
