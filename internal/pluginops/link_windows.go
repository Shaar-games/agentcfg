//go:build windows

package pluginops

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func createDirLink(ctx context.Context, dest, target string) error {
	if unsafeLinkPath(dest) || unsafeLinkPath(target) {
		return errors.New("link path contains characters that cannot be passed to mklink")
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	if _, err := os.Lstat(dest); err == nil {
		return fmt.Errorf("destination already exists: %s", dest)
	} else if !os.IsNotExist(err) {
		return err
	}
	cmd := exec.CommandContext(ctx, "cmd.exe", "/d", "/c", "mklink", "/J", dest, target)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			return fmt.Errorf("create junction: %w", err)
		}
		return fmt.Errorf("create junction: %s: %w", msg, err)
	}
	return nil
}

func unsafeLinkPath(path string) bool {
	return hasControl(path) || strings.ContainsAny(path, "&|<>^!%\"")
}
