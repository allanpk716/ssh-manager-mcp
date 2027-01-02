//go:build !windows

package autoupdate

import "os/exec"

func applyHiddenWindow(*exec.Cmd) {}
