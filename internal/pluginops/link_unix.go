//go:build !windows

package pluginops

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

func createDirLink(_ context.Context, dest, target string) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	if _, err := os.Lstat(dest); err == nil {
		return fmt.Errorf("destination already exists: %s", dest)
	} else if !os.IsNotExist(err) {
		return err
	}
	return os.Symlink(target, dest)
}
