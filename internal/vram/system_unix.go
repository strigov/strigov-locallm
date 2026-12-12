//go:build darwin || linux

package vram

import (
	"context"
	"os/exec"
	"runtime"
)

var system = openers{
	pdh: func() (Probe, error) { return nil, ErrUnavailable },
	smi: func(ctx context.Context) (Probe, error) {
		if runtime.GOOS == "linux" {
			return openNvidiaSMI(ctx)
		}
		return nil, ErrUnavailable
	},
}

func hideWindow(*exec.Cmd) {}
