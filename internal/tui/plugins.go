package tui

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"agentcfg/internal/config"
)

const (
	pluginSchema    = "https://agent-plugins.org/schemas/1.0.0/plugin.schema.json"
	pluginSchemaV11 = "https://agent-plugins.org/schemas/1.1.0/plugin.schema.json"
)

type pluginInfo struct {
	Name, Path, Description, Problem string
	MCP, Skills                      int
	Valid                            bool
}

// discoverPlugins only inventories portable manifests from the user's source
// root. Config.Load remains the authority for whether a component is usable.
func discoverPlugins(root string, cfg *config.Config) []pluginInfo {
	base := filepath.Join(root, ".agentcfg", "plugins")
	entries, err := os.ReadDir(base)
	if err != nil {
		return nil
	}
	plugins := make([]pluginInfo, 0, len(entries))
	for _, entry := range entries {
		path := filepath.Join(base, entry.Name())
		info, err := os.Stat(path)
		if err != nil || !info.IsDir() {
			continue
		}
		item := pluginInfo{Name: entry.Name(), Path: path}
		// A linked plugin may be supported when its contents remain inside the
		// plugin boundary. Never inspect arbitrary destinations outside it.
		resolvedBase, errBase := filepath.EvalSymlinks(base)
		resolvedPath, errPath := filepath.EvalSymlinks(path)
		if errBase != nil || errPath != nil || !isWithin(resolvedBase, resolvedPath) {
			item.Problem = "Plugin path leaves the canonical plugins directory"
			plugins = append(plugins, item)
			continue
		}
		manifestPath := filepath.Join(path, "plugin.json")
		manifestInfo, err := os.Lstat(manifestPath)
		if err != nil || !manifestInfo.Mode().IsRegular() || manifestInfo.Size() > 1<<20 {
			item.Problem = "Missing or invalid plugin.json"
			plugins = append(plugins, item)
			continue
		}
		data, err := os.ReadFile(manifestPath)
		if err != nil {
			item.Problem = "Cannot read plugin.json"
			plugins = append(plugins, item)
			continue
		}
		var document struct {
			Schema      string          `json:"$schema"`
			Name        string          `json:"name"`
			Description string          `json:"description"`
			DisplayName json.RawMessage `json:"displayName"`
			Icon        json.RawMessage `json:"icon"`
		}
		if json.Unmarshal(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf}), &document) != nil || !supportedPluginSchema(document.Schema) || document.Name == "" || !optionalJSONString(document.DisplayName) || (document.Schema == pluginSchemaV11 && !optionalJSONString(document.Icon)) {
			item.Problem = "Unsupported or invalid plugin manifest"
			plugins = append(plugins, item)
			continue
		}
		item.Name, item.Description = document.Name, document.Description
		prefix := item.Name + "."
		for name := range cfg.Servers {
			if strings.HasPrefix(name, prefix) {
				item.MCP++
			}
		}
		for _, skill := range cfg.Skills {
			if strings.HasPrefix(skill.Name, prefix) {
				item.Skills++
			}
		}
		if problem := componentProblem(path, cfg.Warnings); problem != "" {
			item.Problem = problem
		}
		item.Valid = item.Problem == ""
		plugins = append(plugins, item)
	}
	return plugins
}

func supportedPluginSchema(schema string) bool {
	return schema == pluginSchema || schema == pluginSchemaV11
}

func optionalJSONString(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return true
	}
	if bytes.Equal(trimmed, []byte("null")) {
		return false
	}
	var value string
	return json.Unmarshal(trimmed, &value) == nil
}

// componentProblem reports manifest or component failures. Recognizing hooks
// without executing them is not one of those failures.
func componentProblem(path string, warnings []string) string {
	for _, warning := range warnings {
		if strings.Contains(warning, "hooks are recognized and are not executed") {
			continue
		}
		if strings.Contains(warning, path+string(filepath.Separator)) || strings.Contains(warning, path+":") {
			return "One or more components failed validation"
		}
	}
	return ""
}

func isWithin(root, path string) bool {
	relative, err := filepath.Rel(root, path)
	return err == nil && relative != ".." && !filepath.IsAbs(relative) && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}
