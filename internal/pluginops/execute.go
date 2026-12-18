// Package pluginops installs and removes Agent Plugins without executing
// plugin hooks, skills, or MCP commands.
package pluginops

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"agentcfg/internal/pathutil"
)

const (
	kindGit  = "git"
	kindLink = "link"
)

// Execute runs one plugin subcommand.
//
//	plugin install <git-url> [--ref <branch-tag-or-commit>]
//	plugin link <path>
//	plugin list
//	plugin inspect <name>
//	plugin update <name>
//	plugin uninstall <name>
//
// root is the canonical source root. Provenance is stored only in
// <root>/.agentcfg/plugin-sources.json.
func Execute(ctx context.Context, root string, args []string, stdout, stderr io.Writer) error {
	if ctx == nil {
		return errors.New("nil context")
	}
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	root, err := normalizeRoot(root)
	if err != nil {
		return err
	}
	if len(args) < 2 || args[0] != "plugin" {
		return usage()
	}
	switch args[1] {
	case "install":
		return installGit(ctx, root, args[2:], stdout)
	case "link":
		return linkPlugin(ctx, root, args[2:], stdout)
	case "list":
		if len(args) != 2 {
			return errors.New("plugin list takes no arguments")
		}
		return listPlugins(root, stdout)
	case "inspect":
		if len(args) != 3 {
			return errors.New("plugin inspect requires a name")
		}
		return inspectPlugin(root, args[2], stdout)
	case "update":
		if len(args) != 3 {
			return errors.New("plugin update requires a name")
		}
		return updatePlugin(ctx, root, args[2], stdout, stderr)
	case "uninstall":
		if len(args) != 3 {
			return errors.New("plugin uninstall requires a name")
		}
		return uninstallPlugin(root, args[2], stdout)
	default:
		return fmt.Errorf("unknown plugin command %q", args[1])
	}
}

func usage() error {
	return errors.New("usage: plugin install <git-url> [--ref <branch-tag-or-commit>] | plugin link <path> | plugin list | plugin inspect <name> | plugin update <name> | plugin uninstall <name>")
}

func normalizeRoot(root string) (string, error) {
	if strings.TrimSpace(root) == "" {
		return "", errors.New("root is empty")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	resolved, err := pathutil.Resolve(abs)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("root is not a directory: %s", resolved)
	}
	return resolved, nil
}

func listPlugins(root string, stdout io.Writer) error {
	doc, err := loadProvenance(root)
	if err != nil {
		return err
	}
	for _, rec := range doc.Plugins {
		source := rec.URL
		if rec.Kind == kindLink {
			source = rec.Path
		}
		ref := rec.Ref
		if ref == "" {
			ref = "-"
		}
		commit := rec.Commit
		if commit == "" {
			commit = "-"
		}
		if _, err := fmt.Fprintf(stdout, "%s\t%s\t%s\t%s\t%s\t%s\n", rec.Name, rec.Kind, source, ref, commit, rec.Installed); err != nil {
			return err
		}
	}
	return nil
}

func inspectPlugin(root, name string, stdout io.Writer) error {
	doc, err := loadProvenance(root)
	if err != nil {
		return err
	}
	rec, ok := doc.find(name)
	if !ok {
		return fmt.Errorf("plugin %q is not installed", name)
	}
	dest, err := pluginDest(root, name)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(stdout, "name: %s\nkind: %s\n", rec.Name, rec.Kind); err != nil {
		return err
	}
	switch rec.Kind {
	case kindGit:
		if _, err := fmt.Fprintf(stdout, "url: %s\n", rec.URL); err != nil {
			return err
		}
		if rec.Ref != "" {
			if _, err := fmt.Fprintf(stdout, "ref: %s\n", rec.Ref); err != nil {
				return err
			}
		}
		if rec.Commit != "" {
			if _, err := fmt.Fprintf(stdout, "commit: %s\n", rec.Commit); err != nil {
				return err
			}
		}
	case kindLink:
		if _, err := fmt.Fprintf(stdout, "path: %s\n", rec.Path); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(stdout, "installed: %s\ndestination: %s\n", rec.Installed, dest); err != nil {
		return err
	}
	if manifest, err := readManifest(dest); err == nil {
		if manifest.Version != "" {
			if _, err := fmt.Fprintf(stdout, "version: %s\n", manifest.Version); err != nil {
				return err
			}
		}
		if manifest.Description != "" {
			if _, err := fmt.Fprintf(stdout, "description: %s\n", manifest.Description); err != nil {
				return err
			}
		}
	}
	if err := loadProblems(root, name); err != nil {
		if _, err := fmt.Fprintf(stdout, "fault: %s\n", err.Error()); err != nil {
			return err
		}
	}
	return nil
}

func uninstallPlugin(root, name string, stdout io.Writer) error {
	doc, err := loadProvenance(root)
	if err != nil {
		return err
	}
	rec, ok := doc.find(name)
	if !ok {
		return fmt.Errorf("plugin %q is not installed", name)
	}
	dest, err := pluginDest(root, rec.Name)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(dest); err != nil {
		if !os.IsNotExist(err) {
			return err
		}
	} else {
		switch rec.Kind {
		case kindLink:
			if err := removeLink(dest); err != nil {
				return err
			}
		case kindGit:
			if err := removeClone(dest); err != nil {
				return err
			}
		default:
			return fmt.Errorf("plugin %q has unknown kind %q", rec.Name, rec.Kind)
		}
	}
	if err := deleteProvenance(root, rec.Name); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "uninstalled %s\nThe user can run agentcfg sync --apply afterwards.\n", rec.Name)
	return err
}

func pluginDest(root, name string) (string, error) {
	if !validPluginName(name) {
		return "", fmt.Errorf("invalid plugin name %q", name)
	}
	plugins := filepath.Join(root, ".agentcfg", "plugins")
	dest := filepath.Join(plugins, name)
	rel, err := filepath.Rel(plugins, dest)
	if err != nil || rel != name || filepath.Base(dest) != name {
		return "", fmt.Errorf("invalid plugin name %q", name)
	}
	return dest, nil
}

func ensureNew(root, name string) error {
	doc, err := loadProvenance(root)
	if err != nil {
		return err
	}
	if _, ok := doc.find(name); ok {
		return fmt.Errorf("plugin %q is already installed", name)
	}
	dest, err := pluginDest(root, name)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(dest); err == nil {
		return fmt.Errorf("destination already exists: %s", dest)
	} else if !os.IsNotExist(err) {
		return err
	}
	return nil
}
