package rules

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"dopo/assets"
	"dopo/pkg/adb"
)

// RomProfile 针对特定手机品牌/定制系统的结构化适配规则
type RomProfile struct {
	ID                    string   `json:"id"`
	Name                  string   `json:"name"`
	MatchBrands           []string `json:"matchBrands"`
	MatchSysProps         []string `json:"matchSysProps"`
	AdbSecurityNotes      string   `json:"adbSecurityNotes"`
	DevSwitchKeywords     []string `json:"devSwitchKeywords"`
	ConfirmButtons        []string `json:"confirmButtons"`
	AccountSettingsAction string   `json:"accountSettingsAction"`
	AccountDeleteSteps    []string `json:"accountDeleteSteps"`
	VendorAccountTypes    []string `json:"vendorAccountTypes"`
	VendorAccountPackages []string `json:"vendorAccountPackages"`
}

// AccountAppRule 常见会注册系统 AccountManager 导致设 DO 冲突的应用处置字典
type AccountAppRule struct {
	AppName      string   `json:"appName"`
	PackageName  string   `json:"packageName"`
	AccountTypes []string `json:"accountTypes"`
	Category     string   `json:"category"`
	Strategy     string   `json:"strategy"` // "AUTO_DELETE_SYNC_AND_FREEZE" | "VENDOR_CLOUD_MANUAL"
	Reason       string   `json:"reason"`
}

// MdmDeprovisionRule 自研 MDM 正式包的自动化退管/长按解绑规则
type MdmDeprovisionRule struct {
	PackageName           string   `json:"packageName"`
	AppName               string   `json:"appName"`
	DefaultReceiver       string   `json:"defaultReceiver"`
	Description           string   `json:"description"`
	BroadcastActions      []string `json:"broadcastActions"`
	LogoutNavigationTexts []string `json:"logoutNavigationTexts"`
	LongPressResourceIds  []string `json:"longPressResourceIds"`
	LongPressTextKeywords []string `json:"longPressTextKeywords"`
	LongPressDurationMs   int      `json:"longPressDurationMs"`
	PostWaitMs            int      `json:"postWaitMs"`
}

// KnowledgeBase 结构化运维规则与知识库 (对应 rules.json)
type KnowledgeBase struct {
	SchemaVersion           string               `json:"schemaVersion"`
	UpdatedAt               string               `json:"updatedAt"`
	Description             string               `json:"description"`
	RiskCheckboxKeywords    []string             `json:"riskCheckboxKeywords"`
	RomProfiles             []RomProfile         `json:"romProfiles"`
	KnownAccountApps        []AccountAppRule     `json:"knownAccountApps"`
	AccountPageIgnoreTitles []string             `json:"accountPageIgnoreTitles"`
	MdmDeprovisionRules     []MdmDeprovisionRule `json:"mdmDeprovisionRules"`
}

// LearnReport 从真实连接设备上自动嗅探学习后的归纳报告
type LearnReport struct {
	Serial            string           `json:"serial"`
	Brand             string           `json:"brand"`
	Model             string           `json:"model"`
	MatchedRomProfile string           `json:"matchedRomProfile"`
	TotalAuthServices int              `json:"totalAuthServices"`
	NewlyLearnedApps  []AccountAppRule `json:"newlyLearnedApps"`
	ActiveAccounts    []string         `json:"activeAccounts"`
	RulesFilePath     string           `json:"rulesFilePath"`
}

type Registry struct {
	mu       sync.RWMutex
	filePath string
	kb       KnowledgeBase
}

var defaultRegistry *Registry
var once sync.Once

// Global 获取全局规则知识库实例
func Global() *Registry {
	once.Do(func() {
		defaultRegistry = NewRegistry()
	})
	return defaultRegistry
}

func NewRegistry() *Registry {
	reg := &Registry{}
	_ = json.Unmarshal(assets.DefaultRulesJSON, &reg.kb)

	exePath, err := os.Executable()
	var externalPath string
	if err == nil {
		externalPath = filepath.Join(filepath.Dir(exePath), "rules.json")
	} else {
		externalPath = "rules.json"
	}
	reg.filePath = externalPath

	if data, err := os.ReadFile(externalPath); err == nil && len(data) > 0 {
		var custom KnowledgeBase
		if json.Unmarshal(data, &custom) == nil && len(custom.RomProfiles) > 0 {
			reg.kb = custom
		} else {
			// 若旧版 v1 rules.json 结构升级为 v2，自动更新为最新结构化知识库
			_ = os.WriteFile(externalPath, assets.DefaultRulesJSON, 0644)
		}
	} else {
		_ = os.WriteFile(externalPath, assets.DefaultRulesJSON, 0644)
	}

	return reg
}

// Reload 从磁盘热重载 rules.json
func (r *Registry) Reload() error {
	r.mu.Lock()
	defer r.mu.Unlock()

	data, err := os.ReadFile(r.filePath)
	if err != nil {
		return err
	}
	var custom KnowledgeBase
	if err := json.Unmarshal(data, &custom); err != nil {
		return err
	}
	if len(custom.RomProfiles) > 0 {
		r.kb = custom
	}
	return nil
}

// Save 将更新后的知识库写回 rules.json
func (r *Registry) Save() error {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.kb.UpdatedAt = time.Now().Format("2006-01-02 15:04:05")
	data, err := json.MarshalIndent(r.kb, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(r.filePath, data, 0644)
}

func (r *Registry) GetKnowledgeBase() KnowledgeBase {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.kb
}

// RiskCheckboxKeywords 获取需要在点击「继续安装」前自动勾选的风险提示关键词列表
func (r *Registry) RiskCheckboxKeywords() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if len(r.kb.RiskCheckboxKeywords) > 0 {
		return r.kb.RiskCheckboxKeywords
	}
	return []string{"我已了解应用的风险检测结果", "我已了解", "已了解风险", "已充分了解", "我已知晓", "风险检测结果"}
}

func (r *Registry) FilePath() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.filePath
}

// ForBrand 根据手机品牌与 ROM 特征匹配最合适的 RomProfile，并合并 default_aosp 兜底项
func (r *Registry) ForBrand(brand, romHint string) RomProfile {
	r.mu.RLock()
	defer r.mu.RUnlock()

	combined := strings.ToLower(strings.TrimSpace(brand + " " + romHint))
	var fallback RomProfile
	for _, rp := range r.kb.RomProfiles {
		if rp.ID == "default_aosp" {
			fallback = rp
			break
		}
	}

	for _, rp := range r.kb.RomProfiles {
		if rp.ID == "default_aosp" {
			continue
		}
		for _, m := range rp.MatchBrands {
			if m != "" && m != "*" && strings.Contains(combined, strings.ToLower(m)) {
				return mergeRomProfile(rp, fallback)
			}
		}
	}
	return fallback
}

// LookupAccountApp 查询某个包名或账号类型在知识库中的已知档案
func (r *Registry) LookupAccountApp(accType, pkgName string) (AccountAppRule, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	at := strings.TrimSpace(accType)
	pk := strings.TrimSpace(pkgName)

	for _, app := range r.kb.KnownAccountApps {
		if pk != "" && strings.EqualFold(app.PackageName, pk) {
			return app, true
		}
		for _, t := range app.AccountTypes {
			if at != "" && strings.EqualFold(t, at) {
				return app, true
			}
		}
	}
	return AccountAppRule{}, false
}

// IsVendorAccount 判断某个账号是否属于必须手输云密码才能退出的手机厂商官方云账号
func (r *Registry) IsVendorAccount(accType, pkgName string) bool {
	if app, ok := r.LookupAccountApp(accType, pkgName); ok {
		if app.Strategy == "VENDOR_CLOUD_MANUAL" {
			return true
		}
	}

	r.mu.RLock()
	defer r.mu.RUnlock()

	at := strings.ToLower(strings.TrimSpace(accType))
	pk := strings.ToLower(strings.TrimSpace(pkgName))

	for _, rp := range r.kb.RomProfiles {
		for _, vt := range rp.VendorAccountTypes {
			if vt != "" && strings.EqualFold(at, vt) {
				return true
			}
		}
		for _, vp := range rp.VendorAccountPackages {
			if vp != "" && strings.EqualFold(pk, vp) {
				return true
			}
		}
	}
	return false
}

// ForMdmPackage 获取指定包名的 MDM 解绑规则
func (r *Registry) ForMdmPackage(pkgName string) (MdmDeprovisionRule, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	for _, rule := range r.kb.MdmDeprovisionRules {
		if strings.EqualFold(rule.PackageName, pkgName) {
			return rule, true
		}
	}
	if len(r.kb.MdmDeprovisionRules) > 0 {
		return r.kb.MdmDeprovisionRules[0], true
	}
	return MdmDeprovisionRule{}, false
}

// IsIgnoredAccountTitle 判断「用户与账号」页面上的标题是否为系统固定菜单项
func (r *Registry) IsIgnoredAccountTitle(title string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()

	t := strings.TrimSpace(title)
	if t == "" {
		return true
	}
	for _, ig := range r.kb.AccountPageIgnoreTitles {
		if strings.EqualFold(t, ig) {
			return true
		}
	}
	return false
}

var (
	authServiceRegex = regexp.MustCompile(`AuthenticatorDescription\s*\{type=([^,\}]+)\},\s*ComponentInfo\{([^/]+)/`)
	activeAccRegex   = regexp.MustCompile(`Account\s*\{name=([^,]+),\s*type=([^\}]+)\}`)
)

// LearnFromDevice 智能嗅探当前连接手机的机型特征与所有注册了 AccountManager 同步服务的应用，将未知冲突应用自动归纳进 rules.json
func (r *Registry) LearnFromDevice(ctx context.Context, runner *adb.Runner, serial string) (*LearnReport, error) {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	brand, _ := runner.Shell(cctx, serial, "getprop", "ro.product.brand")
	model, _ := runner.Shell(cctx, serial, "getprop", "ro.product.model")
	brand = strings.TrimSpace(brand)
	model = strings.TrimSpace(model)

	matchedRom := r.ForBrand(brand, "")
	report := &LearnReport{
		Serial:            serial,
		Brand:             brand,
		Model:             model,
		MatchedRomProfile: matchedRom.Name,
		NewlyLearnedApps:  []AccountAppRule{},
		ActiveAccounts:    []string{},
		RulesFilePath:     r.FilePath(),
	}

	accOut, err := runner.Shell(cctx, serial, "dumpsys", "account")
	if err != nil {
		return nil, fmt.Errorf("读取设备 dumpsys account 失败: %w", err)
	}

	// 获取手机上第三方包名列表，排除纯系统内置日历/联系人同步组件
	thirdParty := make(map[string]bool)
	if pmOut, err := runner.Shell(cctx, serial, "pm", "list", "packages", "-3"); err == nil {
		for _, line := range strings.Split(pmOut, "\n") {
			pkg := strings.TrimSpace(strings.TrimPrefix(line, "package:"))
			if pkg != "" {
				thirdParty[pkg] = true
			}
		}
	}

	// 解析当前已登录账号
	for _, line := range strings.Split(accOut, "\n") {
		if m := activeAccRegex.FindStringSubmatch(line); len(m) == 3 {
			report.ActiveAccounts = append(report.ActiveAccounts, fmt.Sprintf("%s (%s)", strings.TrimSpace(m[1]), strings.TrimSpace(m[2])))
		}
	}

	// 解析所有注册了 AuthenticatorService 的应用
	pkgToTypes := make(map[string][]string)
	for _, line := range strings.Split(accOut, "\n") {
		m := authServiceRegex.FindStringSubmatch(line)
		if len(m) == 3 {
			accType := strings.TrimSpace(m[1])
			pkg := strings.TrimSpace(m[2])
			report.TotalAuthServices++
			if !thirdParty[pkg] && !r.IsVendorAccount(accType, pkg) {
				continue
			}
			pkgToTypes[pkg] = uniqueStrings(append(pkgToTypes[pkg], accType))
		}
	}

	// 检查哪些是知识库尚未收录的新冲突应用，自动归纳追加
	var learned []AccountAppRule
	for pkg, types := range pkgToTypes {
		if _, exists := r.LookupAccountApp("", pkg); exists {
			continue
		}
		newRule := AccountAppRule{
			AppName:      pkg,
			PackageName:  pkg,
			AccountTypes: types,
			Category:     fmt.Sprintf("设备实测自动收录 (%s %s)", brand, model),
			Strategy:     "AUTO_DELETE_SYNC_AND_FREEZE",
			Reason:       fmt.Sprintf("于 %s 从设备 %s (%s) 自动嗅探发现该应用注册了 AccountAuthenticator (%s)，已自动纳入免退号清理规则", time.Now().Format("2006-01-02"), model, serial, strings.Join(types, ",")),
		}
		learned = append(learned, newRule)
	}

	if len(learned) > 0 {
		r.mu.Lock()
		r.kb.KnownAccountApps = append(r.kb.KnownAccountApps, learned...)
		r.mu.Unlock()
		_ = r.Save()
		report.NewlyLearnedApps = learned
	}

	return report, nil
}

// TeachUIRule 将从手机屏幕抓拍到的按钮/开关控件一键学习写入 rules.json
// ruleKind: "confirm_btn" | "account_delete_step" | "dev_switch" | "mdm_long_press"
func (r *Registry) TeachUIRule(ruleKind, brand, pkgName, textVal, resIDVal string) error {
	textVal = strings.TrimSpace(textVal)
	resIDVal = strings.TrimSpace(resIDVal)
	if textVal == "" && resIDVal == "" {
		return fmt.Errorf("控件文字与 ResourceID 不能同时为空")
	}

	r.mu.Lock()
	targetIdx := -1
	lowerBrand := strings.ToLower(strings.TrimSpace(brand))
	for i, rp := range r.kb.RomProfiles {
		for _, m := range rp.MatchBrands {
			if m != "" && m != "*" && strings.Contains(lowerBrand, strings.ToLower(m)) {
				targetIdx = i
				break
			}
		}
		if targetIdx >= 0 {
			break
		}
	}
	if targetIdx < 0 {
		for i, rp := range r.kb.RomProfiles {
			if rp.ID == "default_aosp" {
				targetIdx = i
				break
			}
		}
	}

	switch ruleKind {
	case "confirm_btn":
		if targetIdx >= 0 && textVal != "" {
			r.kb.RomProfiles[targetIdx].ConfirmButtons = uniqueStrings(append(r.kb.RomProfiles[targetIdx].ConfirmButtons, textVal))
		}
	case "account_delete_step":
		if targetIdx >= 0 && textVal != "" {
			r.kb.RomProfiles[targetIdx].AccountDeleteSteps = uniqueStrings(append(r.kb.RomProfiles[targetIdx].AccountDeleteSteps, textVal))
		}
	case "dev_switch":
		if targetIdx >= 0 && textVal != "" {
			r.kb.RomProfiles[targetIdx].DevSwitchKeywords = uniqueStrings(append(r.kb.RomProfiles[targetIdx].DevSwitchKeywords, textVal))
		}
	case "mdm_long_press":
		if pkgName == "" {
			pkgName = "com.cy.mdm"
		}
		foundMdm := false
		for i := range r.kb.MdmDeprovisionRules {
			if strings.EqualFold(r.kb.MdmDeprovisionRules[i].PackageName, pkgName) {
				if resIDVal != "" {
					r.kb.MdmDeprovisionRules[i].LongPressResourceIds = uniqueStrings(append(r.kb.MdmDeprovisionRules[i].LongPressResourceIds, resIDVal))
				}
				if textVal != "" {
					r.kb.MdmDeprovisionRules[i].LongPressTextKeywords = uniqueStrings(append(r.kb.MdmDeprovisionRules[i].LongPressTextKeywords, textVal))
				}
				foundMdm = true
				break
			}
		}
		if !foundMdm {
			newMdm := MdmDeprovisionRule{
				PackageName:          pkgName,
				AppName:              pkgName,
				Description:          "通过屏幕抓拍教学自动生成的 MDM 解绑规则",
				LongPressDurationMs:  1500,
				PostWaitMs:           6800,
			}
			if resIDVal != "" {
				newMdm.LongPressResourceIds = []string{resIDVal}
			}
			if textVal != "" {
				newMdm.LongPressTextKeywords = []string{textVal}
			}
			r.kb.MdmDeprovisionRules = append(r.kb.MdmDeprovisionRules, newMdm)
		}
	default:
		r.mu.Unlock()
		return fmt.Errorf("未知的规则类型: %s", ruleKind)
	}
	r.mu.Unlock()
	return r.Save()
}

func mergeRomProfile(primary, fallback RomProfile) RomProfile {
	out := primary
	out.ConfirmButtons = uniqueStrings(append(out.ConfirmButtons, fallback.ConfirmButtons...))
	out.AccountDeleteSteps = uniqueStrings(append(out.AccountDeleteSteps, fallback.AccountDeleteSteps...))
	if out.AccountSettingsAction == "" {
		out.AccountSettingsAction = "android.settings.SYNC_SETTINGS"
	}
	return out
}

func uniqueStrings(in []string) []string {
	seen := make(map[string]bool)
	var res []string
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			res = append(res, s)
		}
	}
	return res
}
