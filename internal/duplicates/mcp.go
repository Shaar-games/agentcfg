package duplicates

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"agentcfg/internal/bootstrap"
	"agentcfg/internal/config"
	"agentcfg/internal/fsstate"
)

type mcpProvider struct {
	Kind   string
	Plugin string
	Path   string
}

func mcpSection(cfg *config.Config, native *bootstrap.Plan) string {
	found := map[string][]mcpProvider{}
	addFileProviders(cfg.Root, found)
	addWarningProviders(cfg, found)
	for _, entry := range native.Servers {
		for _, origin := range entry.Origins {
			if !origin.Inactive {
				addNative(cfg, found, entry.NativeName, origin.Harness, origin.Source)
			}
		}
	}
	for _, plugin := range bootstrap.NativePluginServers(cfg.Root) {
		addNative(cfg, found, plugin.Name, plugin.Harness+" plugin "+plugin.Plugin, plugin.Source)
	}

	names := make([]string, 0, len(found))
	for name, providers := range found {
		if len(providers) < 2 {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)

	var b strings.Builder
	b.WriteString("mcp:\n")
	if len(names) == 0 {
		b.WriteString("  no duplicates\n")
		return b.String()
	}
	for i, name := range names {
		if i > 0 {
			b.WriteByte('\n')
		}
		providers := found[name]
		sort.Slice(providers, func(i, j int) bool {
			if providers[i].Kind != providers[j].Kind {
				return providers[i].Kind < providers[j].Kind
			}
			if providers[i].Plugin != providers[j].Plugin {
				return providers[i].Plugin < providers[j].Plugin
			}
			return providers[i].Path < providers[j].Path
		})
		fmt.Fprintf(&b, "server %s\n", name)
		var plugins []string
		hasNative := false
		for _, provider := range providers {
			switch provider.Kind {
			case "canonical":
				fmt.Fprintf(&b, "  provider: canonical %s\n", provider.Path)
			case "native":
				hasNative = true
				fmt.Fprintf(&b, "  provider: native %s %s\n", provider.Plugin, provider.Path)
			default:
				label := provider.Plugin
				if label == "" {
					label = "plugin"
				}
				fmt.Fprintf(&b, "  provider: plugin %s %s\n", label, provider.Path)
				if provider.Plugin != "" {
					plugins = append(plugins, strconv.Quote(provider.Plugin))
				}
			}
		}
		if hasNative {
			fmt.Fprintf(&b, "  recommendation: choose either the native provider or AgentCFG for server %q before syncing\n", name)
		} else {
			fmt.Fprintf(&b, "  recommendation: server %q is defined by both the canonical configuration and %s\n", name, pluginPhrase(plugins))
		}
	}
	return b.String()
}

func addNative(cfg *config.Config, found map[string][]mcpProvider, name, label, path string) {
	server, ok := cfg.Servers[name]
	if !ok {
		return
	}
	source := mcpProvider{Kind: "canonical", Path: server.Source}
	if server.Plugin != "" {
		source.Kind, source.Plugin = "plugin", server.Plugin
	}
	addProvider(found, name, source)
	addProvider(found, name, mcpProvider{Kind: "native", Plugin: label, Path: path})
}

func pluginPhrase(plugins []string) string {
	switch len(plugins) {
	case 0:
		return "a plugin"
	case 1:
		return "plugin " + plugins[0]
	default:
		return "plugins " + strings.Join(plugins, ", ")
	}
}

func addFileProviders(root string, found map[string][]mcpProvider) {
	canonical := filepath.Join(root, ".agentcfg", "mcp.json")
	canonNames := mcpNames(canonical)
	if len(canonNames) == 0 {
		return
	}
	canonSet := map[string]bool{}
	for _, name := range canonNames {
		canonSet[name] = true
	}
	pluginsRoot := filepath.Join(root, ".agentcfg", "plugins")
	entries, err := os.ReadDir(pluginsRoot)
	if err != nil {
		return
	}
	for _, entry := range entries {
		dir := filepath.Join(pluginsRoot, entry.Name())
		info, statErr := os.Stat(dir)
		if statErr != nil || !info.IsDir() {
			continue
		}
		path := filepath.Join(dir, "mcp.json")
		plugin := readPluginName(dir)
		for _, name := range mcpNames(path) {
			if !canonSet[name] {
				continue
			}
			addProvider(found, name, mcpProvider{Kind: "canonical", Path: canonical})
			addProvider(found, name, mcpProvider{Kind: "plugin", Plugin: plugin, Path: path})
		}
	}
}

func addWarningProviders(cfg *config.Config, found map[string][]mcpProvider) {
	canonical := filepath.Join(cfg.Root, ".agentcfg", "mcp.json")
	for _, warning := range cfg.Warnings {
		name, rejected, kept, ok := parseCollision(warning)
		if !ok {
			continue
		}
		addProvider(found, name, classifyMCP(cfg.Root, canonical, rejected))
		addProvider(found, name, classifyMCP(cfg.Root, canonical, kept))
	}
}

func classifyMCP(root, canonical, path string) mcpProvider {
	if samePath(path, canonical) {
		return mcpProvider{Kind: "canonical", Path: path}
	}
	return mcpProvider{Kind: "plugin", Plugin: readPluginName(filepath.Dir(path)), Path: path}
}

func addProvider(found map[string][]mcpProvider, name string, provider mcpProvider) {
	if name == "" || provider.Path == "" {
		return
	}
	for _, existing := range found[name] {
		if existing.Kind == provider.Kind && existing.Plugin == provider.Plugin && samePath(existing.Path, provider.Path) {
			return
		}
	}
	found[name] = append(found[name], provider)
}

func mcpNames(path string) []string {
	data, err := fsstate.ReadFile(path, "", 1<<20)
	if err != nil {
		return nil
	}
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	var document struct {
		Servers map[string]json.RawMessage `json:"mcpServers"`
	}
	if json.Unmarshal(data, &document) != nil || len(document.Servers) == 0 {
		return nil
	}
	names := make([]string, 0, len(document.Servers))
	for name := range document.Servers {
		if strings.TrimSpace(name) != "" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func parseCollision(warning string) (name, rejected, kept string, ok bool) {
	const marker = "server "
	index := strings.Index(warning, marker)
	if index < 0 {
		return "", "", "", false
	}
	rejected = strings.TrimSuffix(warning[:index], ": ")
	rest := warning[index+len(marker):]
	quoted, rest, quotedOK := cutQuoted(rest)
	if !quotedOK {
		return "", "", "", false
	}
	var err error
	name, err = strconv.Unquote(quoted)
	if err != nil || name == "" {
		return "", "", "", false
	}
	const mid = " collides with "
	if !strings.HasPrefix(rest, mid) {
		return "", "", "", false
	}
	rest = strings.TrimPrefix(rest, mid)
	const end = "; keeping the first entry"
	stop := strings.Index(rest, end)
	if stop < 0 {
		return "", "", "", false
	}
	kept = rest[:stop]
	if rejected == "" || kept == "" {
		return "", "", "", false
	}
	return name, rejected, kept, true
}

func cutQuoted(value string) (quoted, rest string, ok bool) {
	if value == "" || value[0] != '"' {
		return "", "", false
	}
	escaped := false
	for i := 1; i < len(value); i++ {
		if escaped {
			escaped = false
			continue
		}
		switch value[i] {
		case '\\':
			escaped = true
		case '"':
			return value[:i+1], value[i+1:], true
		}
	}
	return "", "", false
}
