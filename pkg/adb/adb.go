package adb

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"dopo/assets"
)

// Runner 封装 ADB 二进制释放与无黑框命令调用
type Runner struct {
	mu      sync.RWMutex
	adbPath string
}

// NewRunner 初始化 ADB 执行器，若未指定路径则自动释放内置的 platform-tools
func NewRunner(customPath string) (*Runner, error) {
	r := &Runner{}
	if strings.TrimSpace(customPath) != "" {
		if _, err := os.Stat(customPath); err == nil {
			r.adbPath = customPath
			return r, nil
		}
	}
	extractedPath, err := ensureEmbeddedADB()
	if err != nil {
		// 退化尝试系统 PATH 中的 adb
		if sysPath, lookErr := exec.LookPath("adb"); lookErr == nil {
			r.adbPath = sysPath
			return r, nil
		}
		return nil, fmt.Errorf("释放内置 ADB 失败且系统 PATH 无可用 adb: %w", err)
	}
	r.adbPath = extractedPath
	return r, nil
}

// ensureEmbeddedADB 将内置的 adb_bundle.zip 解压到 %LOCALAPPDATA%\dopo\bin
func ensureEmbeddedADB() (string, error) {
	baseDir, err := os.UserCacheDir()
	if err != nil || baseDir == "" {
		baseDir = os.TempDir()
	}
	binDir := filepath.Join(baseDir, "dopo", "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		return "", err
	}

	adbExe := filepath.Join(binDir, "adb.exe")
	dll1 := filepath.Join(binDir, "AdbWinApi.dll")
	dll2 := filepath.Join(binDir, "AdbWinUsbApi.dll")

	if fileExistsNonEmpty(adbExe) && fileExistsNonEmpty(dll1) && fileExistsNonEmpty(dll2) {
		return adbExe, nil
	}

	zr, err := zip.NewReader(bytes.NewReader(assets.AdbBundleZip), int64(len(assets.AdbBundleZip)))
	if err != nil {
		return "", fmt.Errorf("读取内置 ADB 压缩包失败: %w", err)
	}

	for _, f := range zr.File {
		targetPath := filepath.Join(binDir, filepath.Base(f.Name))
		if fileExistsNonEmpty(targetPath) {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return "", err
		}
		outFile, err := os.OpenFile(targetPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
		if err != nil {
			rc.Close()
			// 如果 adb.exe 正在后台运行导致无法覆盖，只要文件已存在即可继续使用
			if fileExistsNonEmpty(targetPath) {
				continue
			}
			return "", err
		}
		_, copyErr := io.Copy(outFile, rc)
		outFile.Close()
		rc.Close()
		if copyErr != nil {
			return "", copyErr
		}
	}

	return adbExe, nil
}

func fileExistsNonEmpty(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir() && info.Size() > 0
}

// Path 返回当前使用的 adb.exe 绝对路径
func (r *Runner) Path() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.adbPath
}

// SetPath 切换 ADB 路径
func (r *Runner) SetPath(p string) error {
	if _, err := os.Stat(p); err != nil {
		return fmt.Errorf("指定的 adb 路径不存在: %w", err)
	}
	r.mu.Lock()
	r.adbPath = p
	r.mu.Unlock()
	return nil
}

// Exec 执行通用 adb 命令并返回合并的清洗后输出
func (r *Runner) Exec(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, r.Path(), args...)
	configureCmdWindow(cmd)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	outStr := strings.TrimSpace(replaceCRLF(stdout.String()))
	errStr := strings.TrimSpace(replaceCRLF(stderr.String()))

	combined := outStr
	if errStr != "" {
		if combined != "" {
			combined += "\n" + errStr
		} else {
			combined = errStr
		}
	}

	if err != nil {
		if combined != "" {
			return combined, fmt.Errorf("%s (%w)", combined, err)
		}
		return "", err
	}
	return combined, nil
}

// Shell 在指定序列号设备上执行 adb -s <serial> shell <cmd>
func (r *Runner) Shell(ctx context.Context, serial string, shellArgs ...string) (string, error) {
	args := []string{"-s", serial, "shell"}
	args = append(args, shellArgs...)
	return r.Exec(ctx, args...)
}

// Install 安装或覆盖升级 APK，默认附带 -r -t -d 以适配自研 MDM 调试与测试包
func (r *Runner) Install(ctx context.Context, serial, apkPath string, allowTestOnly, allowDowngrade bool) (string, error) {
	args := []string{"-s", serial, "install", "-r"}
	if allowTestOnly {
		args = append(args, "-t")
	}
	if allowDowngrade {
		args = append(args, "-d")
	}
	args = append(args, apkPath)
	return r.Exec(ctx, args...)
}

// Uninstall 卸载指定包名应用
func (r *Runner) Uninstall(ctx context.Context, serial, pkgName string, keepData bool) (string, error) {
	args := []string{"-s", serial, "uninstall"}
	if keepData {
		args = append(args, "-k")
	}
	args = append(args, pkgName)
	return r.Exec(ctx, args...)
}

// RestartServer 重启 ADB 服务
func (r *Runner) RestartServer(ctx context.Context) (string, error) {
	_, _ = r.Exec(ctx, "kill-server")
	time.Sleep(300 * time.Millisecond)
	return r.Exec(ctx, "start-server")
}

// ConnectWireless 无线连接设备 (IP:Port)
func (r *Runner) ConnectWireless(ctx context.Context, addr string) (string, error) {
	return r.Exec(ctx, "connect", strings.TrimSpace(addr))
}

// PairWireless Android 11+ 无线配对
func (r *Runner) PairWireless(ctx context.Context, addr, code string) (string, error) {
	return r.Exec(ctx, "pair", strings.TrimSpace(addr), strings.TrimSpace(code))
}

// Version 获取 ADB 版本信息
func (r *Runner) Version(ctx context.Context) (string, error) {
	return r.Exec(ctx, "version")
}

func replaceCRLF(s string) string {
	return strings.ReplaceAll(s, "\r\n", "\n")
}
