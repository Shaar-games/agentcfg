package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// pluginSchema (load.go) is the Agent Plugins 1.0.0 manifest URL.
// pluginSchemaV11 is accepted beside it. Schemas are never fetched.
const pluginSchemaV11 = "https://agent-plugins.org/schemas/1.1.0/plugin.schema.json"

func acceptedPluginSchema(schema string) bool {
	return schema == pluginSchema || schema == pluginSchemaV11
}

func (l *loader) loadPlugins() {
	path := filepath.Join(l.agents, "plugins")
	entries, err := os.ReadDir(path)
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		l.warn(path, err)
		return
	}
	names := map[string]string{}
	for _, entry := range entries {
		candidate := filepath.Join(path, entry.Name())
		root, err := resolveExisting(candidate)
		if err != nil {
			l.warn(candidate, err)
			if entry.IsDir() {
				l.config.Plugins = append(l.config.Plugins, PluginSummary{Path: candidate, Fault: err.Error()})
			}
			continue
		}
		info, err := os.Stat(root)
		if err != nil {
			l.warn(candidate, err)
			if entry.IsDir() {
				l.config.Plugins = append(l.config.Plugins, PluginSummary{Path: root, Fault: err.Error()})
			}
			continue
		}
		if !info.IsDir() {
			continue
		}
		summary, err := l.loadManifest(root)
		if err != nil {
			summary.Path = root
			summary.Fault = err.Error()
			l.config.Plugins = append(l.config.Plugins, summary)
			l.fault(candidate, err)
			continue
		}
		if previous, exists := names[summary.Name]; exists {
			err = fmt.Errorf("duplicate plugin name %q; keeping %s (directory order)", summary.Name, previous)
			summary.Fault = err.Error()
			l.config.Plugins = append(l.config.Plugins, summary)
			l.warn(candidate, err)
			continue
		}
		names[summary.Name] = candidate
		l.config.Plugins = append(l.config.Plugins, summary)
		l.pluginRoots = append(l.pluginRoots, root)
		l.loadPluginServers(root, summary.Name)
		l.loadSkills(filepath.Join(candidate, "skills"), summary.Name, candidate, false)
	}
}

func (l *loader) loadManifest(root string) (PluginSummary, error) {
	summary := PluginSummary{Path: root}
	path, err := linkedReadPath(root, filepath.Join(root, "plugin.json"), false)
	if err != nil {
		return summary, fmt.Errorf("plugin.json: %w", err)
	}
	data, err := readBounded(path)
	if err != nil {
		return summary, fmt.Errorf("plugin.json: %w", err)
	}
	fields, err := object(data)
	if err != nil {
		return summary, fmt.Errorf("plugin.json: %w", err)
	}
	schema, err := stringField(fields, "$schema", true)
	if err != nil {
		return summary, err
	}
	summary.Schema = schema
	if !acceptedPluginSchema(schema) {
		return summary, fmt.Errorf("unsupported plugin $schema %q; expected %s or %s", schema, pluginSchema, pluginSchemaV11)
	}
	name, err := stringField(fields, "name", true)
	if err != nil {
		return summary, err
	}
	summary.Name = name
	if !validPluginName(name) {
		return summary, fmt.Errorf("plugin name must be 1-64 lowercase ASCII letters, numbers, dots or hyphens; alphanumeric ends; no -- or ..")
	}
	if err = validateManifestMetadata(fields); err != nil {
		return summary, err
	}
	if err = l.applyManifestDetails(&summary, root, path, fields); err != nil {
		return summary, err
	}
	if raw, exists := fields["extensions"]; exists {
		var extensions map[string]json.RawMessage
		if json.Unmarshal(raw, &extensions) != nil || extensions == nil {
			l.warn(path, fmt.Errorf("non-object extensions ignored"))
		}
		// No extension namespace is implemented. Its values are deliberately
		// not validated and cannot replace portable component locations.
	}
	return summary, nil
}

func validPluginName(name string) bool {
	if len(name) < 1 || len(name) > 64 || strings.Contains(name, "--") || strings.Contains(name, "..") {
		return false
	}
	alnum := func(char byte) bool { return char >= 'a' && char <= 'z' || char >= '0' && char <= '9' }
	if !alnum(name[0]) || !alnum(name[len(name)-1]) {
		return false
	}
	for i := range len(name) {
		if !alnum(name[i]) && name[i] != '-' && name[i] != '.' {
			return false
		}
	}
	return true
}

func validateManifestMetadata(fields map[string]json.RawMessage) error {
	for _, key := range []string{"version", "displayName", "description", "homepage", "repository", "license"} {
		if _, err := stringField(fields, key, false); err != nil {
			return err
		}
	}
	if _, err := stringList(fields["keywords"], "keywords"); err != nil {
		return err
	}
	if raw, exists := fields["author"]; exists {
		author, err := object(raw)
		if err != nil {
			return fmt.Errorf("author: %w", err)
		}
		if err = allowFields(author, "name", "email", "url"); err != nil {
			return fmt.Errorf("author: %w", err)
		}
		for _, key := range sortedKeys(author) {
			if _, err = stringField(author, key, true); err != nil {
				return fmt.Errorf("author: %w", err)
			}
		}
	}
	return nil
}

func (l *loader) loadPluginServers(root, name string) {
	location := filepath.Join(root, "mcp.json")
	if _, err := os.Lstat(location); os.IsNotExist(err) {
		return
	}
	path, err := linkedReadPath(root, location, false)
	if err != nil {
		l.warn(location, err)
		return
	}
	data, err := readBounded(path)
	if err != nil {
		l.warn(location, err)
		return
	}
	entries, err := serverDocument(data, true)
	if err != nil {
		l.warn(location, err)
		return
	}
	l.loadServerEntries(entries, location, root, name)
}
