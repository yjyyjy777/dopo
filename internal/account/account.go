package account

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"dopo/pkg/adb"
)

// AccountItem 表示手机上已登录的一个账号及其所属宿主包名
type AccountItem struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	PackageName string `json:"packageName"`
}

// UserItem 表示手机上的一个系统用户/分身
type UserItem struct {
	ID    int    `json:"id"`
	Name  string `json:"name"`
	Flags string `json:"flags"`
}

// RecoveryJournal 断电/拔线恢复日志，记录临时被 disable-user 的包名
type RecoveryJournal struct {
	Serial           string    `json:"serial"`
	CreatedAt        time.Time `json:"createdAt"`
	DisabledPackages []string  `json:"disabledPackages"`
}

// Guard 负责账号与多用户的扫描、安全冻结与事务恢复
type Guard struct {
	runner     *adb.Runner
	journalDir string
}

func NewGuard(runner *adb.Runner) (*Guard, error) {
	baseDir, err := os.UserCacheDir()
	if err != nil || baseDir == "" {
		baseDir = os.TempDir()
	}
	jDir := filepath.Join(baseDir, "dopo", "journals")
	if err := os.MkdirAll(jDir, 0755); err != nil {
		return nil, err
	}
	return &Guard{
		runner:     runner,
		journalDir: jDir,
	}, nil
}

var (
	// 匹配 Account {name=xxx, type=yyy}
	accountLineRegex = regexp.MustCompile(`Account\s*\{name=([^,]+),\s*type=([^\}]+)\}`)
	// 匹配 AuthenticatorDescription {type=yyy, packageName=zzz ...}
	authDescPkgRegex = regexp.MustCompile(`AuthenticatorDescription\s*\{type=([^,\}]+)(?:,\s*packageName=([^,\}\s]+))?\}`)
	// 匹配 ComponentInfo{pkg/cls}
	compInfoRegex = regexp.MustCompile(`ComponentInfo\{([^/]+)/`)
	// 匹配 UserInfo{0:机主:c13}
	userInfoRegex = regexp.MustCompile(`UserInfo\{(\d+):([^:]*):([^\}]*)\}`)
)

// ScanAccounts 扫描手机上当前活跃的所有账号并关联其宿主应用包名
func (g *Guard) ScanAccounts(ctx context.Context, serial string) ([]AccountItem, error) {
	out, err := g.runner.Shell(ctx, serial, "dumpsys account")
	if err != nil {
		return nil, err
	}

	typeToPkg := make(map[string]string)
	lines := strings.Split(out, "\n")

	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if !strings.Contains(line, "AuthenticatorDescription") {
			continue
		}
		m := authDescPkgRegex.FindStringSubmatch(line)
		if len(m) >= 2 {
			accType := strings.TrimSpace(m[1])
			pkg := ""
			if len(m) >= 3 && m[2] != "" {
				pkg = strings.TrimSpace(m[2])
			}
			if pkg == "" {
				if cm := compInfoRegex.FindStringSubmatch(line); len(cm) == 2 {
					pkg = strings.TrimSpace(cm[1])
				}
			}
			if accType != "" && pkg != "" {
				typeToPkg[accType] = pkg
			}
		}
	}

	var accounts []AccountItem
	seen := make(map[string]bool)
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		m := accountLineRegex.FindStringSubmatch(line)
		if len(m) == 3 {
			accName := strings.TrimSpace(m[1])
			accType := strings.TrimSpace(m[2])
			key := accName + "|" + accType
			if seen[key] {
				continue
			}
			seen[key] = true
			pkg := typeToPkg[accType]
			accounts = append(accounts, AccountItem{
				Name:        accName,
				Type:        accType,
				PackageName: pkg,
			})
		}
	}

	return accounts, nil
}

// ScanUsers 扫描手机上的所有用户 (User 0 及双开/工作资料等分身用户)
func (g *Guard) ScanUsers(ctx context.Context, serial string) ([]UserItem, error) {
	out, err := g.runner.Shell(ctx, serial, "pm list users")
	if err != nil {
		return nil, err
	}
	var users []UserItem
	for _, line := range strings.Split(out, "\n") {
		m := userInfoRegex.FindStringSubmatch(line)
		if len(m) == 4 {
			uid, _ := strconv.Atoi(m[1])
			users = append(users, UserItem{
				ID:    uid,
				Name:  m[2],
				Flags: m[3],
			})
		}
	}
	return users, nil
}

// RemoveExtraUsers 移除除主用户 (User 0) 以外的分身/访客/工作空间用户
func (g *Guard) RemoveExtraUsers(ctx context.Context, serial string, logFn func(string)) error {
	users, err := g.ScanUsers(ctx, serial)
	if err != nil {
		return err
	}
	for _, u := range users {
		if u.ID == 0 {
			continue
		}
		if logFn != nil {
			logFn(fmt.Sprintf("正在移除多余分身/多用户: User %d (%s)...", u.ID, u.Name))
		}
		out, err := g.runner.Shell(ctx, serial, fmt.Sprintf("pm remove-user %d", u.ID))
		if err != nil {
			return fmt.Errorf("移除 User %d 失败: %s (%w)", u.ID, out, err)
		}
	}
	return nil
}

// FreezeConflictingAccounts 冻结当前持有账号的宿主包，并将冻结记录持久化到本地防掉电日志
func (g *Guard) FreezeConflictingAccounts(ctx context.Context, serial, excludeMdmPkg string, logFn func(string)) ([]string, error) {
	accounts, err := g.ScanAccounts(ctx, serial)
	if err != nil {
		return nil, fmt.Errorf("扫描设备账号失败: %w", err)
	}
	if len(accounts) == 0 {
		return nil, nil
	}

	// 收集去重后的待冻结包名（排除核心系统组件和目标 MDM 自身）
	pkgSet := make(map[string]bool)
	var targetPkgs []string
	for _, acc := range accounts {
		pkg := strings.TrimSpace(acc.PackageName)
		if pkg == "" || isProtectedSystemPackage(pkg) || strings.EqualFold(pkg, excludeMdmPkg) {
			continue
		}
		if !pkgSet[pkg] {
			pkgSet[pkg] = true
			targetPkgs = append(targetPkgs, pkg)
		}
	}

	if len(targetPkgs) == 0 {
		return nil, nil
	}

	// 先合并已有恢复日志并落盘（确保即使中途断电/拔线也能完整恢复）
	existing := g.loadJournalPackages(serial)
	merged := mergeStringSlices(existing, targetPkgs)
	if err := g.saveJournal(serial, merged); err != nil {
		return nil, fmt.Errorf("写入安全恢复日志失败，中止冻结操作: %w", err)
	}

	var frozen []string
	for _, pkg := range targetPkgs {
		if logFn != nil {
			logFn(fmt.Sprintf("临时冻结冲突账号宿主应用: %s", pkg))
		}
		out, err := g.runner.Shell(ctx, serial, "pm", "disable-user", "--user", "0", pkg)
		if err != nil || !strings.Contains(strings.ToLower(out), "disabled") {
			// 针对部分国产 ROM 禁止 disable-user 的系统账号包，尝试 pm hide 或 cmd appops
			hideOut, hideErr := g.runner.Shell(ctx, serial, "pm", "hide", "--user", "0", pkg)
			if hideErr != nil && logFn != nil {
				logFn(fmt.Sprintf("⚠️ 软件包 %s 无法常规冻结 (%s / %s)，将继续尝试设置", pkg, out, hideOut))
			}
		}
		frozen = append(frozen, pkg)
	}

	return frozen, nil
}

// RestoreAccounts 恢复所有被临时冻结的账号宿主包，并在成功后清理本地恢复日志
func (g *Guard) RestoreAccounts(ctx context.Context, serial string, pkgs []string, logFn func(string)) error {
	journalPkgs := g.loadJournalPackages(serial)
	allPkgs := mergeStringSlices(journalPkgs, pkgs)
	if len(allPkgs) == 0 {
		g.clearJournal(serial)
		return nil
	}

	var errs []string
	for _, pkg := range allPkgs {
		if logFn != nil {
			logFn(fmt.Sprintf("恢复账号宿主应用: %s", pkg))
		}
		_, err1 := g.runner.Shell(ctx, serial, "pm", "enable", "--user", "0", pkg)
		if err1 != nil {
			_, _ = g.runner.Shell(ctx, serial, "pm", "enable", pkg)
		}
		_, _ = g.runner.Shell(ctx, serial, "pm", "unhide", "--user", "0", pkg)
	}

	g.clearJournal(serial)
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}

// HasPendingJournal 检查指定序列号设备是否有未恢复的防掉电日志
func (g *Guard) HasPendingJournal(serial string) bool {
	pkgs := g.loadJournalPackages(serial)
	return len(pkgs) > 0
}

func (g *Guard) journalPath(serial string) string {
	safeSerial := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, serial)
	return filepath.Join(g.journalDir, safeSerial+".json")
}

func (g *Guard) saveJournal(serial string, pkgs []string) error {
	j := RecoveryJournal{
		Serial:           serial,
		CreatedAt:        time.Now(),
		DisabledPackages: pkgs,
	}
	data, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(g.journalPath(serial), data, 0644)
}

func (g *Guard) loadJournalPackages(serial string) []string {
	data, err := os.ReadFile(g.journalPath(serial))
	if err != nil {
		return nil
	}
	var j RecoveryJournal
	if err := json.Unmarshal(data, &j); err != nil {
		return nil
	}
	return j.DisabledPackages
}

func (g *Guard) clearJournal(serial string) {
	_ = os.Remove(g.journalPath(serial))
}

func isProtectedSystemPackage(pkg string) bool {
	switch pkg {
	case "android", "com.android.systemui", "com.android.settings", "com.android.phone", "com.android.shell":
		return true
	}
	return false
}

func mergeStringSlices(a, b []string) []string {
	seen := make(map[string]bool)
	var res []string
	for _, s := range append(a, b...) {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			res = append(res, s)
		}
	}
	return res
}
