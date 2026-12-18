// Package explain reports where a skill or MCP server comes from and which
// enabled harnesses receive it. It only reads configuration.
package explain

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"agentcfg/internal/config"
)

// Execute prints the provenance of one skill or MCP server.
//
//	explain skill <name> [--harness <harness>]
//	explain mcp <name> [--harness <harness>]
//
// args may omit the leading "explain". The report goes to stdout. The command
// does not write files, start processes, or contact the network. Secrets in
// environment values, headers, URL userinfo, and OAuth settings are omitted.
func Execute(ctx context.Context, root string, args []string, stdout, stderr io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	kind, name, harness, err := parseArgs(args, stderr)
	if err != nil {
		return err
	}
	cfg, err := config.Load(root)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	switch kind {
	case "skill":
		return explainSkill(cfg, name, harness, stdout)
	case "mcp":
		return explainMCP(cfg, name, harness, stdout)
	default:
		return errUsage
	}
}

var errUsage = errors.New("usage: explain skill <name> [--harness <harness>] | explain mcp <name> [--harness <harness>]")

func parseArgs(args []string, stderr io.Writer) (kind, name, harness string, err error) {
	if len(args) > 0 && args[0] == "explain" {
		args = args[1:]
	}
	if len(args) == 0 {
		return "", "", "", errUsage
	}
	kind = args[0]
	if kind != "skill" && kind != "mcp" {
		return "", "", "", errUsage
	}
	// The name is positional and may appear before --harness. The standard
	// flag parser stops at the first non-flag, so split them first.
	positionals, flagArgs := splitExplainArgs(args[1:])
	flags := flag.NewFlagSet("explain "+kind, flag.ContinueOnError)
	flags.SetOutput(stderr)
	requested := flags.String("harness", "", "harness to mark in the destination list")
	if err = flags.Parse(flagArgs); err != nil {
		return "", "", "", err
	}
	if len(positionals) != 1 || strings.TrimSpace(positionals[0]) == "" {
		return "", "", "", errUsage
	}
	return kind, positionals[0], *requested, nil
}

func splitExplainArgs(args []string) (positionals, flagArgs []string) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positionals = append(positionals, args[i+1:]...)
			return positionals, flagArgs
		}
		if arg == "--harness" || arg == "-harness" {
			if i+1 >= len(args) || isFlagToken(args[i+1]) {
				flagArgs = append(flagArgs, arg)
				continue
			}
			flagArgs = append(flagArgs, arg, args[i+1])
			i++
			continue
		}
		if strings.HasPrefix(arg, "--harness=") || strings.HasPrefix(arg, "-harness=") || isFlagToken(arg) {
			flagArgs = append(flagArgs, arg)
			continue
		}
		positionals = append(positionals, arg)
	}
	return positionals, flagArgs
}

func isFlagToken(arg string) bool {
	return len(arg) > 1 && arg[0] == '-'
}

func explainSkill(cfg *config.Config, name, requested string, stdout io.Writer) error {
	skill, ok := findSkill(cfg, name)
	if !ok {
		return fmt.Errorf("unknown skill %q", name)
	}
	plugin := matchPlugin(cfg.Plugins, skill.Path)
	source := "canonical"
	if plugin != nil {
		source = "plugin"
	}
	var report strings.Builder
	fmt.Fprintf(&report, "Skill: %s\n", skill.Name)
	fmt.Fprintf(&report, "Source: %s\n", source)
	writePlugin(&report, plugin)
	fmt.Fprintf(&report, "Installation: %s\n", installationOf(plugin, skill.Path))
	fmt.Fprintf(&report, "Source path: %s\n", skill.Path)
	writeDestinations(&report, cfg.Settings.Harnesses, skill.Harnesses, requested)
	_, err := io.WriteString(stdout, report.String())
	return err
}

func explainMCP(cfg *config.Config, name, requested string, stdout io.Writer) error {
	server, ok := cfg.Servers[name]
	if !ok {
		return fmt.Errorf("unknown MCP server %q", name)
	}
	plugin := matchPlugin(cfg.Plugins, server.Source)
	source := "canonical"
	if plugin != nil {
		source = "plugin"
	}
	var report strings.Builder
	fmt.Fprintf(&report, "MCP: %s\n", server.Name)
	fmt.Fprintf(&report, "Source: %s\n", source)
	fmt.Fprintf(&report, "Type: %s\n", server.Type)
	fmt.Fprintf(&report, "Sharing: %s\n", server.Sharing)
	writePlugin(&report, plugin)
	fmt.Fprintf(&report, "Installation: %s\n", installationOf(plugin, server.Source))
	fmt.Fprintf(&report, "Source path: %s\n", server.Source)
	if host := endpointHost(server.URL); host != "" {
		fmt.Fprintf(&report, "Host: %s\n", host)
	}
	writeDestinations(&report, cfg.Settings.Harnesses, server.Harnesses, requested)
	if requested != "" && !config.Allows(server.Harnesses, requested) {
		fmt.Fprintf(&report, "Absent from %s: harness filter\n", requested)
	}
	_, err := io.WriteString(stdout, report.String())
	return err
}

func findSkill(cfg *config.Config, name string) (config.Skill, bool) {
	for _, skill := range cfg.Skills {
		if skill.Name == name {
			return skill, true
		}
	}
	return config.Skill{}, false
}

// matchPlugin returns the plugin whose path contains path. The longest lexical
// prefix wins. A resolved plugin root still matches a skill reached through a
// symlink or junction when the directory identity is the same.
func matchPlugin(plugins []config.PluginSummary, path string) *config.PluginSummary {
	var match *config.PluginSummary
	best := -1
	for i := range plugins {
		root := filepath.Clean(plugins[i].Path)
		if root == "" || root == "." {
			continue
		}
		if !underPath(root, path) {
			continue
		}
		if len(root) > best {
			best = len(root)
			match = &plugins[i]
		}
	}
	if match != nil {
		return match
	}
	return matchPluginIdentity(plugins, path)
}

func matchPluginIdentity(plugins []config.PluginSummary, path string) *config.PluginSummary {
	current := filepath.Clean(path)
	for {
		info, err := os.Stat(current)
		if err == nil {
			for i := range plugins {
				pluginInfo, statErr := os.Stat(plugins[i].Path)
				if statErr == nil && os.SameFile(info, pluginInfo) {
					return &plugins[i]
				}
			}
		}
		parent := filepath.Dir(current)
		if parent == current {
			return nil
		}
		current = parent
	}
}

func underPath(root, path string) bool {
	relative, err := filepath.Rel(filepath.Clean(root), filepath.Clean(path))
	if err != nil {
		return false
	}
	if relative == "." {
		return true
	}
	return relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative)
}

func writePlugin(report *strings.Builder, plugin *config.PluginSummary) {
	if plugin == nil {
		return
	}
	fmt.Fprintf(report, "Plugin: %s\n", plugin.Name)
	fmt.Fprintf(report, "Display name: %s\n", plugin.DisplayName)
	fmt.Fprintf(report, "Version: %s\n", plugin.Version)
}

func writeDestinations(report *strings.Builder, enabled, filter []string, requested string) {
	fmt.Fprintf(report, "Destinations:\n")
	marked := false
	for _, harness := range enabled {
		state := "Not selected"
		if config.Allows(filter, harness) {
			state = "Installed"
		}
		if requested != "" && harness == requested {
			state += " [requested]"
			marked = true
		}
		fmt.Fprintf(report, "  %s: %s\n", harness, state)
	}
	if requested != "" && !marked {
		fmt.Fprintf(report, "Requested harness: %s (not enabled)\n", requested)
	}
}

// endpointHost returns the URL host without userinfo, path, query, or fragment.
func endpointHost(raw string) string {
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return parsed.Host
}

// installationOf reports how the plugin is installed. The stored plugin path
// may already be resolved, so a symlink or junction on the way to the item is
// reported from os.Lstat of that entry.
func installationOf(plugin *config.PluginSummary, itemPath string) string {
	if plugin == nil || plugin.Path == "" {
		return installKind(itemPath)
	}
	switch kind := installKind(plugin.Path); kind {
	case "symlink", "junction":
		return kind
	}
	if kind := installLinkAbove(plugin.Path, itemPath); kind != "" {
		return kind
	}
	return installKind(plugin.Path)
}

func installLinkAbove(pluginPath, itemPath string) string {
	pluginInfo, err := os.Stat(pluginPath)
	if err != nil {
		return ""
	}
	current := filepath.Clean(itemPath)
	for {
		info, err := os.Lstat(current)
		if err == nil && (info.Mode()&os.ModeSymlink != 0 || reparseNotSymlink(info)) {
			followed, statErr := os.Stat(current)
			if statErr == nil && os.SameFile(pluginInfo, followed) {
				if info.Mode()&os.ModeSymlink != 0 {
					return "symlink"
				}
				return "junction"
			}
		}
		parent := filepath.Dir(current)
		if parent == current {
			return ""
		}
		current = parent
	}
}

// installKind classifies path with os.Lstat. Symlinks stay symlinks.
// On Windows, any other reparse point is a junction. Ordinary files and
// directories are reported as directory.
func installKind(path string) string {
	info, err := os.Lstat(path)
	if err != nil {
		return "unavailable"
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "symlink"
	}
	if reparseNotSymlink(info) {
		return "junction"
	}
	return "directory"
}
