# dopo 一键编译打包脚本 (Windows GUI 单文件版 + 嵌入高清图标与多品牌规则库)
$ErrorActionPreference = "Stop"

Write-Host "==> 0. 生成 Windows 应用程序高清图标与 PE 资源 (rsrc_windows_amd64.syso)..." -ForegroundColor Cyan
go run ./cmd/genicon

Write-Host "==> 1. 同步默认多品牌规则库 (rules.json)..." -ForegroundColor Cyan
Copy-Item "$PSScriptRoot\assets\default_rules.json" "$PSScriptRoot\rules.json" -Force

Write-Host "==> 2. 运行单元测试..." -ForegroundColor Cyan
go test ./...

Write-Host "==> 3. 编译 dopo.exe (内置 ADB + 桌面 GUI + 图标资源)..." -ForegroundColor Cyan
Get-Process -Name "dopo" -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue
New-Item -ItemType Directory -Force -Path "$PSScriptRoot\build\bin" | Out-Null
go build -tags "desktop,production" -ldflags "-w -s -H windowsgui" -o "$PSScriptRoot\dopo.exe" .
Copy-Item "$PSScriptRoot\dopo.exe" "$PSScriptRoot\build\bin\dopo.exe" -Force
Copy-Item "$PSScriptRoot\rules.json" "$PSScriptRoot\build\bin\rules.json" -Force

$item = Get-Item "$PSScriptRoot\dopo.exe"
$sizeMB = [math]::Round($item.Length / 1MB, 2)

# 通知 Windows Shell 立即刷新可执行文件图标缓存
try {
  ie4uinit.exe -ClearIconCache 2>$null
  ie4uinit.exe -show 2>$null
  $cs = 'using System; using System.Runtime.InteropServices; public class ShellIconRefresh { [DllImport("shell32.dll", CharSet = CharSet.Unicode)] public static extern void SHChangeNotify(int wEventId, uint uFlags, string dwItem1, IntPtr dwItem2); [DllImport("shell32.dll")] public static extern void SHChangeNotify(int wEventId, uint uFlags, IntPtr dwItem1, IntPtr dwItem2); }'
  Add-Type -TypeDefinition $cs -ErrorAction SilentlyContinue
  [ShellIconRefresh]::SHChangeNotify(0x00002000, 0x0005, "$PSScriptRoot\dopo.exe", [IntPtr]::Zero)
  [ShellIconRefresh]::SHChangeNotify(0x00002000, 0x0005, "$PSScriptRoot\build\bin\dopo.exe", [IntPtr]::Zero)
  [ShellIconRefresh]::SHChangeNotify(0x08000000, 0x1000, [IntPtr]::Zero, [IntPtr]::Zero)
} catch {}

Write-Host "==> 编译完成: $($item.FullName) ($sizeMB MB)" -ForegroundColor Green
