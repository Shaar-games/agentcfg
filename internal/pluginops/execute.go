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

	"agentcfg/internal/config"
	"agentcfg/internal/pathutil"

	"github.com/gofrs/flock"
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
//	plugin migrate <name>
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
	// Serialize publishing, migration and provenance changes with sync --apply.
	switch args[1] {
	case "install", "link", "update", "uninstall", "migrate":
		dir := filepath.Join(root, ".agentcfg")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		for _, path := range []string{filepath.Join(dir, "sync.lock"), provenancePath(root)} {
			info, err := os.Lstat(path)
			if err != nil && !os.IsNotExist(err) {
				return err
			}
			if err == nil && (!info.Mode().IsRegular() || pathutil.IsRedirected(info)) {
				return fmt.Errorf("expected a regular file at %s", path)
			}
		}
		lock := flock.New(filepath.Join(dir, "sync.lock"))
		defer lock.Close()
		if ok, err := lock.TryLock(); err != nil {
			return err
		} else if !ok {
			return errors.New("another operation is modifying the configuration")
		}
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
		return updatePlugin(ctx, root, args[2], stdout)
	case "migrate":
		if len(args) != 3 {
			return errors.New("plugin migrate requires a name")
		}
		return migrateSkills(ctx, root, args[2], stdout)
	case "uninstall":
		if len(args) != 3 {
			return errors.New("plugin uninstall requires a name")
		}
		return uninstallPlugin(ctx, root, args[2], stdout)
	default:
		return fmt.Errorf("unknown plugin command %q", args[1])
	}
}

func usage() error {
	return errors.New("usage: plugin install <git-url> [--ref <branch-tag-or-commit>] | plugin link <path> | plugin list | plugin inspect <name> | plugin update <name> | plugin migrate <name> | plugin uninstall <name>")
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
	manifest, fault := config.CheckPlugin(root, dest)
	for _, field := range []struct{ title, value string }{
		{"schema", manifest.Schema}, {"version", manifest.Version}, {"display name", manifest.DisplayName},
		{"description", manifest.Description}, {"icon", manifest.Icon}, {"license", manifest.License},
		{"publisher privacy policy", manifest.PrivacyPolicyURL}, {"publisher terms of service", manifest.TermsOfServiceURL},
		{"hooks (disabled)", strings.Join(manifest.Hooks, ", ")}, {"unsupported", strings.Join(manifest.Unsupported, ", ")},
	} {
		if field.value != "" {
			if _, err := fmt.Fprintf(stdout, "%s: %s\n", field.title, field.value); err != nil {
				return err
			}
		}
	}
	if fault == nil && manifest.Name != name {
		fault = fmt.Errorf("plugin name changed to %q", manifest.Name)
	}
	if fault != nil {
		_, err = fmt.Fprintf(stdout, "fault: %s\n", fault)
	}
	return err
}

func uninstallPlugin(ctx context.Context, root, name string, stdout io.Writer) error {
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
			if err := checkLink(dest, rec.Path); err != nil {
				return err
			}
			if err := removeLink(dest); err != nil {
				return err
			}
		case kindGit:
			if err := (gitCLI{hooks: os.DevNull}).checkManaged(ctx, dest, rec); err != nil {
				return err
			}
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
	if !config.ValidPluginName(name) || !filepath.IsLocal(name) {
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
