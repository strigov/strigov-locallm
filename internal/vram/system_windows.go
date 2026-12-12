package vram

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

var system = openers{pdh: openPDH, smi: openNvidiaSMI}

func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
}
