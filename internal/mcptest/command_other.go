//go:build !windows

package mcptest

import "os/exec"

func configureProcess(cmd *exec.Cmd) {}
