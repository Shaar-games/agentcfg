package pluginops

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"agentcfg/internal/config"
)

const (
	pluginSchemaURL  = "https://agent-plugins.org/schemas/1.0.0/plugin.schema.json"
	maxManifestBytes = 1 << 20
)

type manifestInfo struct {
	Name        string
	Version     string
	Description string
}

// loadProblems reports why the plugin at plugins/<name> is not loadable.
// config.Load is always consulted. A manifest parse failure and a LoadFaults
// entry for this plugin are both failures. Unknown manifest fields are not.
func loadProblems(root, name string) error {
	pluginDir := filepath.Join(root, ".agentcfg", "plugins", name)
	manifest, manifestErr := readManifest(pluginDir)
	if manifestErr == nil && manifest.Name != name {
		manifestErr = fmt.Errorf("plugin name %q does not match directory %q", manifest.Name, name)
	}
	cfg, loadErr := config.Load(root)
	var fault string
	if cfg != nil {
		fault = faultText(cfg, filepath.Join(cfg.Root, ".agentcfg", "plugins", name))
	}
	switch {
	case manifestErr != nil:
		return manifestErr
	case fault != "":
		return errors.New(fault)
	case loadErr != nil:
		return loadErr
	default:
		return nil
	}
}

func faultText(cfg *config.Config, pluginDir string) string {
	var faults []string
	for _, fault := range cfg.LoadFaults {
		if pathMentions(fault, pluginDir) {
			faults = append(faults, fault)
		}
	}
	prefix := pluginDir + ": "
	for _, warning := range cfg.Warnings {
		if !strings.HasPrefix(warning, prefix) {
			continue
		}
		rest := strings.TrimPrefix(warning, prefix)
		if strings.HasPrefix(rest, "duplicate plugin name") {
			continue
		}
		faults = append(faults, warning)
	}
	return strings.Join(faults, "; ")
}

func pathMentions(text, pluginDir string) bool {
	idx := strings.Index(text, pluginDir)
	if idx < 0 {
		return false
	}
	end := idx + len(pluginDir)
	if end == len(text) {
		return true
	}
	switch text[end] {
	case ':', '/', '\\':
		return true
	default:
		return false
	}
}

func peekPluginName(dir string) (string, error) {
	fields, err := manifestFields(dir)
	if err != nil {
		return "", err
	}
	name, err := stringField(fields, "name", true)
	if err != nil {
		return "", err
	}
	if !validPluginName(name) {
		return "", errors.New("invalid plugin name")
	}
	return name, nil
}

func readManifest(dir string) (manifestInfo, error) {
	fields, err := manifestFields(dir)
	if err != nil {
		return manifestInfo{}, err
	}
	schema, err := stringField(fields, "$schema", true)
	if err != nil {
		return manifestInfo{}, err
	}
	if schema != pluginSchemaURL {
		return manifestInfo{}, fmt.Errorf("unsupported plugin $schema %q; expected %s", schema, pluginSchemaURL)
	}
	name, err := stringField(fields, "name", true)
	if err != nil {
		return manifestInfo{}, err
	}
	if !validPluginName(name) {
		return manifestInfo{}, errors.New("plugin name must be 1-64 lowercase ASCII letters, numbers, dots or hyphens; alphanumeric ends; no -- or ..")
	}
	if err := validateManifestMetadata(fields); err != nil {
		return manifestInfo{}, err
	}
	version, _ := stringField(fields, "version", false)
	description, _ := stringField(fields, "description", false)
	return manifestInfo{Name: name, Version: version, Description: description}, nil
}

func manifestFields(dir string) (map[string]json.RawMessage, error) {
	path := filepath.Join(dir, "plugin.json")
	data, err := readManifestBytes(path)
	if err != nil {
		return nil, fmt.Errorf("plugin.json: %w", err)
	}
	fields, err := jsonObject(data)
	if err != nil {
		return nil, fmt.Errorf("plugin.json: %w", err)
	}
	return fields, nil
}

func readManifestBytes(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("expected a regular file")
	}
	if info.Size() > maxManifestBytes {
		return nil, fmt.Errorf("file exceeds %d bytes", maxManifestBytes)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxManifestBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxManifestBytes {
		return nil, fmt.Errorf("file exceeds %d bytes", maxManifestBytes)
	}
	if !utf8.Valid(data) {
		return nil, errors.New("file must be UTF-8")
	}
	return data, nil
}

func jsonObject(data []byte) (map[string]json.RawMessage, error) {
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	if token != json.Delim('{') {
		return nil, errors.New("expected a JSON object")
	}
	fields := map[string]json.RawMessage{}
	for decoder.More() {
		token, err = decoder.Token()
		if err != nil {
			return nil, err
		}
		key, ok := token.(string)
		if !ok {
			return nil, errors.New("JSON object key must be a string")
		}
		if _, exists := fields[key]; exists {
			return nil, fmt.Errorf("duplicate JSON key %q", key)
		}
		var value json.RawMessage
		if err = decoder.Decode(&value); err != nil {
			return nil, err
		}
		fields[key] = value
	}
	if _, err = decoder.Token(); err != nil {
		return nil, err
	}
	if _, err = decoder.Token(); err != io.EOF {
		if err != nil {
			return nil, err
		}
		return nil, errors.New("unexpected content after JSON document")
	}
	return fields, nil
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
	for _, key := range []string{"version", "description", "homepage", "repository", "license"} {
		if _, err := stringField(fields, key, false); err != nil {
			return err
		}
	}
	if _, err := stringList(fields["keywords"], "keywords"); err != nil {
		return err
	}
	if raw, exists := fields["author"]; exists {
		author, err := jsonObject(raw)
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

func allowFields(fields map[string]json.RawMessage, allowed ...string) error {
	known := map[string]bool{}
	for _, name := range allowed {
		known[name] = true
	}
	for _, name := range sortedKeys(fields) {
		if !known[name] {
			return fmt.Errorf("unknown field %q", name)
		}
	}
	return nil
}

func stringField(fields map[string]json.RawMessage, name string, required bool) (string, error) {
	raw, exists := fields[name]
	if !exists {
		if required {
			return "", fmt.Errorf("missing required field %q", name)
		}
		return "", nil
	}
	var value string
	if string(raw) == "null" || json.Unmarshal(raw, &value) != nil {
		return "", fmt.Errorf("%s must be a string", name)
	}
	return value, nil
}

func stringList(raw json.RawMessage, name string) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	var values []json.RawMessage
	if string(raw) == "null" || json.Unmarshal(raw, &values) != nil {
		return nil, fmt.Errorf("%s must be an array of strings", name)
	}
	result := make([]string, 0, len(values))
	for _, value := range values {
		var text string
		if string(value) == "null" || json.Unmarshal(value, &text) != nil {
			return nil, fmt.Errorf("%s must contain only strings", name)
		}
		result = append(result, text)
	}
	return result, nil
}

func sortedKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
