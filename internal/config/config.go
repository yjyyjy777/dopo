package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// MdmProfile 保存一个常用的自研 MDM 软件包与组件配置模板
type MdmProfile struct {
	ID            string `json:"id"`
	Name          string `json:"name"`          // 模板名称，如 "自研 MDM (生产包)"、"自研 MDM (调试包)"
	ApkPath       string `json:"apkPath"`       // 本地 APK 路径 (可选)
	PackageName   string `json:"packageName"`   // 包名，如 com.company.mdm
	ComponentName string `json:"componentName"` // 完整组件名，如 com.company.mdm/.receiver.DeviceAdminReceiver
	TestOnly      bool   `json:"testOnly"`      // 是否为 testOnly 包
}

// ProvisionOptions 部署流水线选项
type ProvisionOptions struct {
	Mode                 string `json:"mode"`                 // "device-owner" | "profile-owner" | "active-admin"
	UserID               int    `json:"userId"`               // 默认 0
	AutoSolidifyDev      bool   `json:"autoSolidifyDev"`      // 自动固化开发者选项、保持屏幕常亮并自动代点安装确认框
	InstallApk           bool   `json:"installApk"`           // 激活前自动安装/覆盖升级 APK (-r -t -d)
	AutoFreezeAccounts   bool   `json:"autoFreezeAccounts"`   // 自动冻结冲突账号并在激活后恢复
	AutoRemoveCloneUsers bool   `json:"autoRemoveCloneUsers"` // 自动移除多用户/应用双开 (如小米 999)
	GrantKeepAlive       bool   `json:"grantKeepAlive"`       // 自动加入电池优化白名单与后台运行权限
	GrantSecureSettings  bool   `json:"grantSecureSettings"`  // 自动授予 WRITE_SECURE_SETTINGS / DUMP / PACKAGE_USAGE_STATS
}

// AppConfig 持久化的全局配置
type AppConfig struct {
	ActiveProfileID string           `json:"activeProfileId"`
	CurrentApkPath  string           `json:"currentApkPath"`
	CurrentPackage  string           `json:"currentPackage"`
	CurrentReceiver string           `json:"currentReceiver"`
	Profiles        []MdmProfile     `json:"profiles"`
	Options         ProvisionOptions `json:"options"`
	Concurrency     int              `json:"concurrency"` // 多设备并发数，默认 4
}

type Manager struct {
	mu       sync.RWMutex
	filePath string
	cfg      AppConfig
}

func DefaultConfig() AppConfig {
	return AppConfig{
		Profiles: []MdmProfile{},
		Options: ProvisionOptions{
			Mode:                 "device-owner",
			UserID:               0,
			AutoSolidifyDev:      true,
			InstallApk:           true,
			AutoFreezeAccounts:   true,
			AutoRemoveCloneUsers: false,
			GrantKeepAlive:       true,
			GrantSecureSettings:  true,
		},
		Concurrency: 4,
	}
}

func NewManager() (*Manager, error) {
	baseDir, err := os.UserConfigDir()
	if err != nil || baseDir == "" {
		baseDir = os.TempDir()
	}
	cfgDir := filepath.Join(baseDir, "dopo")
	if err := os.MkdirAll(cfgDir, 0755); err != nil {
		return nil, err
	}
	fp := filepath.Join(cfgDir, "config.json")
	m := &Manager{
		filePath: fp,
		cfg:      DefaultConfig(),
	}
	_ = m.Load()
	return m, nil
}

func (m *Manager) Load() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	data, err := os.ReadFile(m.filePath)
	if err != nil {
		return err
	}
	var loaded AppConfig
	if err := json.Unmarshal(data, &loaded); err != nil {
		return err
	}
	if loaded.Concurrency <= 0 {
		loaded.Concurrency = 4
	}
	if loaded.Options.Mode == "" {
		loaded.Options.Mode = "device-owner"
	}
	m.cfg = loaded
	return nil
}

func (m *Manager) Save(cfg AppConfig) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if cfg.Concurrency <= 0 {
		cfg.Concurrency = 4
	}
	m.cfg = cfg
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(m.filePath, data, 0644)
}

func (m *Manager) Get() AppConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg
}
