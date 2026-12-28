package pluginops

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"agentcfg/internal/config"
	"agentcfg/internal/fsstate"
	"agentcfg/internal/pathutil"
)

func suggestMigration(root, name string, out io.Writer) error {
	entries, _ := os.ReadDir(filepath.Join(root, ".agentcfg", "plugins", name, "skills"))
	for _, entry := range entries {
		if _, err := os.Stat(filepath.Join(root, ".agentcfg", "skills", entry.Name(), "SKILL.md")); err == nil {
			_, err = fmt.Fprintf(out, "Check duplicates with agentcfg duplicates --skills. Back up identical copies with agentcfg plugin migrate %s.\n", name)
			return err
		}
	}
	return nil
}

func migrateSkills(ctx context.Context, root, name string, out io.Writer) error {
	dest, err := pluginDest(root, name)
	if err != nil {
		return err
	}
	if err := checkUpdate(root, dest, name); err != nil {
		return err
	}
	cfg, err := config.Load(root)
	if err != nil {
		return err
	}
	if len(cfg.LoadFaults) != 0 {
		return errors.New("fix configuration load failures before migrating skills")
	}
	base := filepath.Join(root, ".agentcfg")
	localRoot := filepath.Join(base, "skills")
	backupRoot := filepath.Join(base, "plugin-backups")
	for _, path := range []string{localRoot, backupRoot} {
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() || pathutil.IsRedirected(info) {
			return fmt.Errorf("expected a physical directory at %s", path)
		}
	}
	var backup string
	for _, skill := range cfg.Skills {
		if filepath.Dir(skill.Path) != filepath.Join(dest, "skills") {
			continue
		}
		leaf := filepath.Base(skill.Path)
		local := filepath.Join(localRoot, leaf)
		info, err := os.Lstat(local)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() || pathutil.IsRedirected(info) {
			continue
		}
		source, err := os.Stat(skill.Path)
		if err != nil {
			return err
		}
		if os.SameFile(info, source) {
			continue
		}
		original, err := fsstate.Capture(local, fsstate.Options{Context: ctx, Boundary: local})
		if err != nil {
			return err
		}
		replacement, err := fsstate.Capture(skill.Path, fsstate.Options{Context: ctx, Boundary: dest})
		if err != nil {
			return err
		}
		if original.Content != replacement.Content {
			if _, err := fmt.Fprintf(out, "skipped %s (different content)\n", leaf); err != nil {
				return err
			}
			continue
		}
		if backup == "" {
			if err := os.MkdirAll(backupRoot, 0o700); err != nil {
				return err
			}
			backup, err = os.MkdirTemp(backupRoot, name+"-")
			if err != nil {
				return err
			}
		}
		target := filepath.Join(backup, leaf)
		if err := moveDir(local, target); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(out, "migrated %s (backup %s)\n", leaf, target); err != nil {
			return err
		}
	}
	if backup == "" {
		_, err = fmt.Fprintln(out, "No identical standalone skills to migrate.")
	}
	return err
}
