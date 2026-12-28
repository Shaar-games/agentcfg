package bootstrap

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"agentcfg/internal/fsstate"
	"github.com/pelletier/go-toml/v2"
)

// PluginServer identifies a native provider without retaining its configuration.
type PluginServer struct {
	Harness, Plugin, Name, Source string
}

// NativePluginServers only follows explicit user settings. A cache entry by
// itself is insufficient evidence that a plugin is enabled.
func NativePluginServers(home string) []PluginServer {
	if !filepath.IsAbs(home) {
		return nil
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return nil
	}
	defer root.Close()
	budget := newScanBudget()
	read := func(path string) []byte {
		if budget.servers <= 0 || budget.bytes <= 0 {
			return nil
		}
		data, err := fsstate.ReadFile(filepath.Join(home, path), home, budget.limit(maxConfigBytes))
		if err != nil {
			return nil
		}
		budget.charge(len(data))
		return bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	}
	type policy struct {
		Enabled *bool `toml:"enabled"`
	}
	var codex struct {
		Plugins map[string]struct {
			Enabled bool              `toml:"enabled"`
			Servers map[string]policy `toml:"mcp_servers"`
		} `toml:"plugins"`
	}
	var found []PluginServer
	add := func(harness, id, path string) {
		var doc struct {
			Servers map[string]json.RawMessage `json:"mcpServers"`
		}
		if json.Unmarshal(read(path), &doc) != nil {
			return
		}
		plugin, _, _ := strings.Cut(id, "@")
		for _, name := range keys(doc.Servers) {
			if budget.servers <= 0 {
				return
			}
			budget.servers--
			if !validName(name) {
				continue
			}
			if harness == "codex" {
				enabled := codex.Plugins[id].Servers[name].Enabled
				if enabled == nil {
					enabled = codex.Plugins[plugin].Servers[name].Enabled
				}
				if enabled != nil && !*enabled {
					continue
				}
			}
			found = append(found, PluginServer{Harness: harness, Plugin: id, Name: name, Source: filepath.Join(home, path)})
		}
	}
	if toml.Unmarshal(read(".codex/config.toml"), &codex) == nil && len(codex.Plugins) <= 128 {
		for _, id := range keys(codex.Plugins) {
			if !codex.Plugins[id].Enabled {
				continue
			}
			plugin, market, ok := strings.Cut(id, "@")
			if !ok || !validPluginPart(plugin) || !validPluginPart(market) {
				continue
			}
			dir := filepath.Join(".codex", "plugins", "cache", market, plugin)
			if info, err := root.Stat(dir); err != nil || !info.IsDir() {
				continue
			}
			cache, err := root.Open(dir)
			if err != nil {
				continue
			}
			versions, err := cache.ReadDir(2)
			cache.Close()
			// Multiple cached revisions do not establish which one is active.
			if err != nil || len(versions) != 1 || !versions[0].IsDir() {
				continue
			}
			for _, file := range []string{"mcp.json", ".mcp.json"} {
				add("codex", id, filepath.Join(dir, versions[0].Name(), file))
			}
		}
	}
	var settings struct{ EnabledPlugins map[string]json.RawMessage }
	var installed struct {
		Plugins map[string][]struct{ Scope, InstallPath string }
	}
	if json.Unmarshal(read(".claude/settings.json"), &settings) == nil && len(settings.EnabledPlugins) <= 128 &&
		json.Unmarshal(read(".claude/plugins/installed_plugins.json"), &installed) == nil {
		for _, id := range keys(settings.EnabledPlugins) {
			plugin, market, ok := strings.Cut(id, "@")
			if !ok || !validPluginPart(plugin) || !validPluginPart(market) || string(settings.EnabledPlugins[id]) != "true" {
				continue
			}
			dir := filepath.Join(".claude", "plugins", "cache", market, plugin)
			entries := installed.Plugins[id]
			if len(entries) > 128 {
				continue
			}
			for _, entry := range entries {
				version, err := filepath.Rel(filepath.Join(home, dir), entry.InstallPath)
				if entry.Scope == "user" && err == nil && validPluginPart(version) {
					add("claude-code", id, filepath.Join(dir, version, ".mcp.json"))
				}
			}
		}
	}
	return found
}

func validPluginPart(name string) bool {
	return name != "." && filepath.IsLocal(name) && !strings.ContainsAny(name, "/\\:@") && validName(name)
}
