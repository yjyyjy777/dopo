//go:build windows

package adb

import (
	"os/exec"
	"syscall"
)

const createNoWindow = 0x08000000

func configureCmdWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindow,
	}
}
