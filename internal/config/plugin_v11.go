package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// applyManifestDetails copies printable metadata and records components this
// client does not run. Hook commands and other executable text are never stored.
func (l *loader) applyManifestDetails(summary *PluginSummary, root, manifestPath string, fields map[string]json.RawMessage) error {
	summary.Version, _ = stringField(fields, "version", false)
	summary.License, _ = stringField(fields, "license", false)
	summary.DisplayName, _ = stringField(fields, "displayName", false)
	if summary.Schema == pluginSchemaV11 {
		for _, key := range []string{"icon", "privacyPolicyUrl", "termsOfServiceUrl"} {
			value, err := stringField(fields, key, false)
			if err != nil {
				return err
			}
			if key == "icon" {
				summary.Icon = value
			}
		}
	}
	if summary.Icon == "" {
		info, err := os.Stat(filepath.Join(root, "assets", "icon.png"))
		if err == nil && !info.IsDir() {
			summary.Icon = "assets/icon.png"
		}
	}
	l.recordHooks(summary, root, manifestPath, fields)
	l.recordUnsupported(summary, manifestPath, fields)
	return nil
}

func acceptedManifestField(schema, key string) bool {
	switch key {
	case "$schema", "name", "displayName", "version", "description", "author",
		"homepage", "repository", "license", "keywords", "extensions", "hooks":
		return true
	case "icon", "privacyPolicyUrl", "termsOfServiceUrl":
		return schema == pluginSchemaV11
	default:
		return false
	}
}

func (l *loader) recordUnsupported(summary *PluginSummary, manifestPath string, fields map[string]json.RawMessage) {
	for _, key := range sortedKeys(fields) {
		if acceptedManifestField(summary.Schema, key) {
			continue
		}
		summary.Unsupported = append(summary.Unsupported, key)
		l.warn(manifestPath, fmt.Errorf("unknown manifest field %q ignored; use extensions for client-owned data", key))
	}
}

// recordHooks keeps event names from a manifest hooks object and, on schema
// 1.1, from hooks.json or hooks/hooks.json. A 1.0 hooks entry is only a warning.
// Either form is recognized and is not executed.
func (l *loader) recordHooks(summary *PluginSummary, root, manifestPath string, fields map[string]json.RawMessage) {
	var notes []string
	var events []string
	recognized := false
	if raw, exists := fields["hooks"]; exists {
		recognized = true
		names, err := hookEventNames(raw)
		if err != nil {
			notes = append(notes, err.Error())
		} else {
			events = append(events, names...)
		}
	}
	if summary.Schema == pluginSchemaV11 {
		for _, relative := range []string{"hooks.json", "hooks/hooks.json"} {
			names, found, err := hookFileEvents(root, relative)
			if !found {
				continue
			}
			recognized = true
			if err != nil {
				notes = append(notes, relative+": "+err.Error())
				continue
			}
			events = append(events, names...)
		}
	}
	if !recognized {
		return
	}
	summary.Hooks = uniqueSorted(events)
	err := errors.New("hooks are recognized and are not executed")
	if len(notes) > 0 {
		err = fmt.Errorf("hooks are recognized and are not executed (%s)", strings.Join(notes, "; "))
	}
	l.warn(manifestPath, err)
}

func hookFileEvents(root, relative string) ([]string, bool, error) {
	location := filepath.Join(root, filepath.FromSlash(relative))
	if _, err := os.Lstat(location); err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, true, err
	}
	path, err := linkedReadPath(root, location, false)
	if err != nil {
		return nil, true, err
	}
	data, err := readBounded(path)
	if err != nil {
		return nil, true, err
	}
	fields, err := object(data)
	if err != nil {
		return nil, true, err
	}
	raw, ok := fields["hooks"]
	if !ok {
		names := make([]string, 0, len(fields))
		for _, key := range sortedKeys(fields) {
			if key == "$schema" {
				continue
			}
			names = append(names, key)
		}
		return names, true, nil
	}
	names, err := hookEventNames(raw)
	if err != nil {
		return nil, true, err
	}
	return names, true, nil
}

// hookEventNames returns object keys only. Handler command strings stay inside
// the raw JSON value and are discarded with it.
func hookEventNames(raw json.RawMessage) ([]string, error) {
	if strings.TrimSpace(string(raw)) == "" || strings.TrimSpace(string(raw)) == "null" {
		return nil, fmt.Errorf("hooks must be an object")
	}
	fields, err := object(raw)
	if err != nil {
		return nil, fmt.Errorf("hooks must be an object")
	}
	if nested, ok := fields["hooks"]; ok {
		if _, schema := fields["$schema"]; schema || len(fields) == 1 {
			return hookEventNames(nested)
		}
	}
	names := make([]string, 0, len(fields))
	for _, key := range sortedKeys(fields) {
		if key == "$schema" {
			continue
		}
		names = append(names, key)
	}
	return names, nil
}

func uniqueSorted(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	sort.Strings(out)
	if len(out) == 0 {
		return nil
	}
	return out
}
