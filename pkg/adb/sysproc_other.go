//go:build !windows

package adb

import "os/exec"

func configureCmdWindow(cmd *exec.Cmd) {}
