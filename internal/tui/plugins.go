package tui

import (
	"path/filepath"

	"agentcfg/internal/config"
)

type pluginInfo struct {
	config.PluginSummary
	MCP, Skills int
	Valid       bool
}

func discoverPlugins(cfg *config.Config) []pluginInfo {
	plugins := make([]pluginInfo, 0, len(cfg.Plugins))
	for _, summary := range cfg.Plugins {
		item := pluginInfo{PluginSummary: summary, Valid: summary.Fault == ""}
		if item.Name == "" {
			item.Name = filepath.Base(item.Path)
		}
		for _, server := range cfg.Servers {
			if server.Plugin == item.Name {
				item.MCP++
			}
		}
		for _, skill := range cfg.Skills {
			if skill.Name == item.Name+"."+filepath.Base(skill.Path) {
				item.Skills++
			}
		}
		plugins = append(plugins, item)
	}
	return plugins
}
