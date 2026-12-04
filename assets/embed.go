package assets

import _ "embed"

// AdbBundleZip 内嵌的 platform-tools 最小运行集 (adb.exe, AdbWinApi.dll, AdbWinUsbApi.dll)
//
//go:embed platform-tools/adb_bundle.zip
var AdbBundleZip []byte

// DefaultRulesJSON 内嵌的默认多品牌/多版本规则配置
//
//go:embed default_rules.json
var DefaultRulesJSON []byte
