package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

const hooksSchemaV11 = "https://agent-plugins.org/schemas/1.1.0/hooks.schema.json"

func (l *loader) applyManifestDetails(summary *PluginSummary, root, manifestPath string, fields map[string]json.RawMessage) {
	summary.Version, _ = stringField(fields, "version", false)
	summary.License, _ = stringField(fields, "license", false)
	summary.DisplayName, _ = stringField(fields, "displayName", false)
	summary.Description, _ = stringField(fields, "description", false)
	summary.PrivacyPolicyURL, _ = stringField(fields, "privacyPolicyUrl", false)
	summary.TermsOfServiceURL, _ = stringField(fields, "termsOfServiceUrl", false)
	if icon, err := containedPath(root, filepath.Join(root, "assets", "icon.png"), false); err == nil {
		if info, err := os.Stat(icon); err == nil && info.Mode().IsRegular() {
			summary.Icon = "assets/icon.png"
		}
	}
	for _, key := range sortedKeys(fields) {
		switch key {
		case "$schema", "name", "displayName", "version", "description", "author",
			"homepage", "repository", "license", "keywords", "extensions":
			continue
		case "privacyPolicyUrl", "termsOfServiceUrl":
			if summary.Schema == pluginSchemaV11 {
				continue
			}
		}
		summary.Unsupported = append(summary.Unsupported, key)
		l.warn(manifestPath, fmt.Errorf("unknown manifest field %q ignored; use extensions for client-owned data", key))
	}
	if summary.Schema == pluginSchemaV11 {
		l.recordHooks(summary)
	}
}

// Only event names are retained. The CLI never invokes plugin handlers.
func (l *loader) recordHooks(summary *PluginSummary) {
	location := filepath.Join(summary.Path, "hooks.json")
	if _, err := os.Lstat(location); os.IsNotExist(err) {
		return
	}
	path, err := containedPath(summary.Path, location, false)
	if err != nil {
		l.warn(location, err)
		return
	}
	data, err := readBounded(path)
	if err != nil {
		l.warn(location, err)
		return
	}
	fields, err := object(data)
	schema, _ := stringField(fields, "$schema", true)
	events, hookErr := object(fields["hooks"])
	if err != nil || len(fields) != 2 || schema != hooksSchemaV11 || hookErr != nil {
		l.warn(location, fmt.Errorf("invalid or unsupported hooks configuration; expected %s", hooksSchemaV11))
		return
	}
	for _, event := range sortedKeys(events) {
		switch event {
		case "SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "Stop":
		default:
			l.warn(location, fmt.Errorf("unsupported hook event %q ignored", event))
			continue
		}
		var handlers []json.RawMessage
		if json.Unmarshal(events[event], &handlers) != nil || len(handlers) == 0 {
			l.warn(location, fmt.Errorf("invalid handlers for %s", event))
			continue
		}
		found := false
		for i, raw := range handlers {
			if validHook(summary.Path, raw) {
				found = true
			} else {
				l.warn(location, fmt.Errorf("invalid %s handler %d ignored", event, i+1))
			}
		}
		if found {
			summary.Hooks = append(summary.Hooks, event)
		}
	}
	if len(summary.Hooks) > 0 {
		l.warn(location, fmt.Errorf("hooks are recognized and are not executed"))
	}
}

func validHook(root string, raw json.RawMessage) bool {
	fields, err := object(raw)
	if err != nil || allowFields(fields, "command", "args", "extensions") != nil {
		return false
	}
	command, err := stringField(fields, "command", true)
	if err != nil || command == "" {
		return false
	}
	if _, err := stringList(fields["args"], "args"); err != nil {
		return false
	}
	resolved, err := resolvePluginCommand(command, root)
	return err == nil && (bareCommand(resolved) || within(root, resolved))
}
