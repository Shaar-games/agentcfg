package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestPluginV11MetadataIconAndLicense(t *testing.T) {
	root := t.TempDir()
	plugin := pluginFixture(t, root, "demo", "demo", testObject{"local": testObject{"type": "stdio", "command": "node"}})
	putV11MCP(t, plugin)
	skillFixture(t, filepath.Join(plugin, "skills"), "review")
	if err := os.MkdirAll(filepath.Join(plugin, "assets"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Not a PNG. Presence is enough; image bytes are not decoded.
	putFile(t, filepath.Join(plugin, "assets", "icon.png"), "not-an-image")
	putJSON(t, filepath.Join(plugin, "plugin.json"), testObject{
		"$schema": pluginSchemaV11, "name": "demo", "version": "1.2.0",
		"displayName": "Demo Plugin", "license": "MIT",
		"privacyPolicyUrl":  "https://example.invalid/privacy",
		"termsOfServiceUrl": "https://example.invalid/terms",
		"description":       "Reads metadata only",
	})
	cfg := loadOK(t, root)
	if !reflect.DeepEqual(serverNames(cfg), []string{"demo.local"}) || !reflect.DeepEqual(skillNames(cfg), []string{"demo.review"}) {
		t.Fatal(cfg.Servers, cfg.Skills)
	}
	if len(cfg.Plugins) != 1 || len(cfg.LoadFaults) != 0 || len(cfg.Warnings) != 0 {
		t.Fatal(cfg.Plugins, cfg.LoadFaults, cfg.Warnings)
	}
	got := cfg.Plugins[0]
	if got.Name != "demo" || got.DisplayName != "Demo Plugin" || got.Version != "1.2.0" || got.License != "MIT" || got.Schema != pluginSchemaV11 {
		t.Fatalf("%+v", got)
	}
	if got.Icon != "assets/icon.png" || got.Fault != "" || got.Path == "" ||
		got.PrivacyPolicyURL != "https://example.invalid/privacy" || got.TermsOfServiceURL != "https://example.invalid/terms" {
		t.Fatalf("%+v", got)
	}
	if _, err := os.Stat(got.Path); err != nil {
		t.Fatal(err)
	}

	putJSON(t, filepath.Join(plugin, "plugin.json"), testObject{
		"$schema": pluginSchemaV11, "name": "demo", "icon": "assets/icon.svg",
	})
	got = loadOK(t, root).Plugins[0]
	if got.Icon != "assets/icon.png" || !reflect.DeepEqual(got.Unsupported, []string{"icon"}) {
		t.Fatalf("nonportable icon field bypassed asset discovery: %+v", got)
	}

	if err := os.Remove(filepath.Join(plugin, "assets", "icon.png")); err != nil {
		t.Fatal(err)
	}
	putJSON(t, filepath.Join(plugin, "plugin.json"), testObject{"$schema": pluginSchemaV11, "name": "demo"})
	cfg = loadOK(t, root)
	if cfg.Plugins[0].Icon != "" || len(cfg.LoadFaults) != 0 || len(cfg.Warnings) != 0 {
		t.Fatalf("missing icon faulted the plugin: %+v %v", cfg.Plugins[0], cfg.Warnings)
	}

	legacy := pluginFixture(t, root, "legacy", "legacy", nil)
	putFile(t, filepath.Join(legacy, "assets", "icon.png"), "still-not-decoded")
	putJSON(t, filepath.Join(legacy, "plugin.json"), testObject{
		"$schema": pluginSchema, "name": "legacy", "displayName": "Legacy", "license": "Apache-2.0",
	})
	cfg = loadOK(t, root)
	var found PluginSummary
	for _, plugin := range cfg.Plugins {
		if plugin.Name == "legacy" {
			found = plugin
		}
	}
	if found.DisplayName != "Legacy" || found.License != "Apache-2.0" || found.Icon != "assets/icon.png" || found.Schema != pluginSchema {
		t.Fatalf("%+v", found)
	}
}

func putV11MCP(t *testing.T, plugin string) {
	t.Helper()
	putJSON(t, filepath.Join(plugin, "mcp.json"), testObject{
		"$schema": mcpSchemaV11, "mcpServers": testObject{"local": testObject{"type": "stdio", "command": "node"}},
	})
}

func TestPluginV11HooksAreRecordedAndNotExecuted(t *testing.T) {
	root := t.TempDir()
	plugin := pluginFixture(t, root, "demo", "demo", testObject{"local": testObject{"type": "stdio", "command": "node"}})
	putV11MCP(t, plugin)
	skillFixture(t, filepath.Join(plugin, "skills"), "review")
	marker := filepath.Join(root, "hook-ran")
	putFile(t, filepath.Join(plugin, "hooks", "run.cmd"), "@echo off\r\necho ran>"+marker+"\r\n")
	const command = "./hooks/run.cmd"
	putJSON(t, filepath.Join(plugin, "plugin.json"), testObject{
		"$schema": pluginSchemaV11, "name": "demo",
	})
	putJSON(t, filepath.Join(plugin, "hooks", "hooks.json"), testObject{
		"$schema": "https://agent-plugins.org/schemas/1.1.0/hooks.schema.json",
		"hooks": testObject{
			"UserPromptSubmit": []any{testObject{"command": command}},
		},
	})
	putJSON(t, filepath.Join(plugin, "hooks.json"), testObject{
		"$schema": hooksSchemaV11,
		"hooks": testObject{
			"SessionStart": []any{testObject{"command": command, "args": []string{"--unused"}}},
			"Stop":         []any{testObject{"command": command}},
		},
	})
	cfg := loadOK(t, root)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("hook command was executed")
	}
	if !reflect.DeepEqual(serverNames(cfg), []string{"demo.local"}) || !reflect.DeepEqual(skillNames(cfg), []string{"demo.review"}) {
		t.Fatal(cfg.Servers, cfg.Skills)
	}
	if len(cfg.LoadFaults) != 0 || len(cfg.Warnings) != 1 || !strings.Contains(cfg.Warnings[0], "hooks are recognized and are not executed") {
		t.Fatal(cfg.Warnings, cfg.LoadFaults)
	}
	if strings.Contains(cfg.Warnings[0], command) || strings.Contains(cfg.Warnings[0], "run.cmd") {
		t.Fatal(cfg.Warnings)
	}
	got := cfg.Plugins[0]
	if !reflect.DeepEqual(got.Hooks, []string{"SessionStart", "Stop"}) || got.Fault != "" {
		t.Fatalf("%+v", got)
	}
	if joined := strings.Join(got.Hooks, " "); strings.Contains(joined, command) || strings.Contains(joined, "args") {
		t.Fatal(got.Hooks)
	}
}

func TestPluginV11ComponentFailuresAreIsolated(t *testing.T) {
	root := t.TempDir()
	plugin := pluginFixture(t, root, "demo", "demo", testObject{"local": testObject{"type": "stdio", "command": "node"}})
	putJSON(t, filepath.Join(plugin, "plugin.json"), testObject{"$schema": pluginSchemaV11, "name": "demo"})
	skill := skillFixture(t, filepath.Join(plugin, "skills"), "review")
	putJSON(t, filepath.Join(plugin, "hooks.json"), testObject{
		"$schema": hooksSchemaV11,
		"hooks": testObject{
			"SessionStart": []any{testObject{"command": "../secret"}, testObject{"command": "node"}},
			"Stop":         []any{},
			"Unsupported":  []any{testObject{"command": "hidden"}},
		},
	})
	cfg := loadOK(t, root)
	if len(cfg.Servers) != 0 || len(cfg.LoadFaults) != 1 || len(cfg.Skills) != 1 ||
		!reflect.DeepEqual(cfg.Plugins[0].Hooks, []string{"SessionStart"}) {
		t.Fatal(cfg)
	}
	expectWarnings(t, cfg, "does not match plugin.json", "invalid SessionStart", "invalid handlers", "unsupported hook")
	if strings.Contains(strings.Join(cfg.Warnings, " "), "secret") {
		t.Fatal("invalid handler leaked command")
	}
	putV11MCP(t, plugin)
	putFile(t, filepath.Join(skill, "SKILL.md"), "broken frontmatter")
	cfg = loadOK(t, root)
	if len(cfg.Servers) != 1 || len(cfg.LoadFaults) != 1 || len(cfg.Skills) != 0 {
		t.Fatal(cfg)
	}
	if _, err := CheckPlugin(root, plugin); err == nil {
		t.Fatal("broken skill passed pre-activation checks")
	}
}

func TestV11RefusesEscapingSkillLink(t *testing.T) {
	root, external := t.TempDir(), t.TempDir()
	plugin := pluginFixture(t, root, "demo", "demo", nil)
	putJSON(t, filepath.Join(plugin, "plugin.json"), testObject{"$schema": pluginSchemaV11, "name": "demo"})
	skillFixture(t, external, "review")
	directoryLink(t, external, filepath.Join(plugin, "skills"))
	if cfg := loadOK(t, root); len(cfg.LoadFaults) != 1 || len(cfg.Skills) != 0 {
		t.Fatal(cfg)
	}
}

func TestPluginV10HooksWarnWithoutRejecting(t *testing.T) {
	root := t.TempDir()
	plugin := pluginFixture(t, root, "demo", "demo", testObject{"local": testObject{"type": "stdio", "command": "node"}})
	skillFixture(t, filepath.Join(plugin, "skills"), "review")
	putJSON(t, filepath.Join(plugin, "plugin.json"), testObject{
		"$schema": pluginSchema, "name": "demo",
		"hooks": testObject{"PreToolUse": []any{testObject{"command": "do-not-execute"}}},
	})
	putJSON(t, filepath.Join(plugin, "hooks.json"), testObject{
		"hooks": testObject{"Stop": []any{testObject{"command": "do-not-execute"}}},
	})
	cfg := loadOK(t, root)
	if !reflect.DeepEqual(serverNames(cfg), []string{"demo.local"}) || len(cfg.Skills) != 1 || len(cfg.LoadFaults) != 0 {
		t.Fatal(cfg.Servers, cfg.Skills, cfg.LoadFaults)
	}
	if len(cfg.Warnings) != 1 || !strings.Contains(cfg.Warnings[0], "unknown manifest field") {
		t.Fatal(cfg.Warnings)
	}
	if len(cfg.Plugins[0].Hooks) != 0 || cfg.Plugins[0].Fault != "" {
		t.Fatalf("%+v", cfg.Plugins[0])
	}
	if !strings.Contains(strings.Join(cfg.Plugins[0].Unsupported, " "), "hooks") || strings.Contains(cfg.Warnings[0], "do-not-execute") {
		t.Fatal(cfg.Plugins[0], cfg.Warnings)
	}
}

func TestPluginUnsupportedComponentsDoNotReject(t *testing.T) {
	root := t.TempDir()
	plugin := pluginFixture(t, root, "demo", "demo", testObject{"local": testObject{"type": "stdio", "command": "node"}})
	putV11MCP(t, plugin)
	skillFixture(t, filepath.Join(plugin, "skills"), "review")
	putJSON(t, filepath.Join(plugin, "plugin.json"), testObject{
		"$schema": pluginSchemaV11, "name": "demo",
		"commands": testObject{"run": testObject{"command": "do-not-execute"}},
		"agents":   []any{testObject{"command": "do-not-execute"}},
		"lsp":      testObject{"command": "do-not-execute"},
		"rules":    "do-not-execute",
		"themes":   true,
	})
	cfg := loadOK(t, root)
	if !reflect.DeepEqual(serverNames(cfg), []string{"demo.local"}) || !reflect.DeepEqual(skillNames(cfg), []string{"demo.review"}) {
		t.Fatal(cfg.Servers, cfg.Skills)
	}
	if len(cfg.LoadFaults) != 0 {
		t.Fatal(cfg.LoadFaults)
	}
	got := cfg.Plugins[0]
	if !reflect.DeepEqual(got.Unsupported, []string{"agents", "commands", "lsp", "rules", "themes"}) || got.Fault != "" {
		t.Fatalf("%+v", got)
	}
	expectWarnings(t, cfg, "unknown manifest field")
	for _, warning := range cfg.Warnings {
		if strings.Contains(warning, "do-not-execute") {
			t.Fatal(warning)
		}
	}
}

func TestPluginManifestFaultsRecordSummary(t *testing.T) {
	root := t.TempDir()
	plugin := pluginFixture(t, root, "demo", "demo", testObject{"server": testObject{"type": "stdio", "command": "node"}})
	skillFixture(t, filepath.Join(plugin, "skills"), "review")
	putFile(t, filepath.Join(root, ".agentcfg", "plugins", "notes.txt"), "not a plugin")
	putJSON(t, filepath.Join(plugin, "plugin.json"), testObject{
		"$schema": "https://example.test/unrecognized-schema", "name": "demo",
	})
	cfg := loadOK(t, root)
	if len(cfg.Servers) != 0 || len(cfg.Skills) != 0 || len(cfg.Warnings) != 1 || len(cfg.LoadFaults) != 1 {
		t.Fatalf("%#v", cfg)
	}
	if len(cfg.Plugins) != 1 || cfg.Plugins[0].Path == "" || cfg.Plugins[0].Fault == "" || cfg.Plugins[0].Schema == "" {
		t.Fatalf("%+v", cfg.Plugins)
	}

	putJSON(t, filepath.Join(plugin, "plugin.json"), testObject{
		"$schema": pluginSchemaV11, "name": "demo", "displayName": 1,
	})
	cfg = loadOK(t, root)
	if len(cfg.Servers) != 0 || len(cfg.Skills) != 0 || len(cfg.LoadFaults) != 1 || len(cfg.Plugins) != 1 {
		t.Fatal(cfg.Servers, cfg.Skills, cfg.LoadFaults, cfg.Plugins)
	}
	if !strings.Contains(cfg.Plugins[0].Fault, "displayName") || cfg.Plugins[0].Path == "" {
		t.Fatalf("%+v", cfg.Plugins[0])
	}

	putJSON(t, filepath.Join(plugin, "plugin.json"), testObject{
		"$schema": pluginSchemaV11, "name": "demo", "privacyPolicyUrl": true,
	})
	cfg = loadOK(t, root)
	if len(cfg.Servers) != 0 || len(cfg.LoadFaults) != 1 || !strings.Contains(cfg.Plugins[0].Fault, "privacyPolicyUrl") {
		t.Fatalf("%+v %v", cfg.Plugins[0], cfg.LoadFaults)
	}

	empty := filepath.Join(root, ".agentcfg", "plugins", "broken")
	if err := os.MkdirAll(empty, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(plugin, "plugin.json")); err != nil {
		t.Fatal(err)
	}
	cfg = loadOK(t, root)
	if len(cfg.Plugins) != 2 || len(cfg.LoadFaults) != 2 {
		t.Fatalf("%+v %v", cfg.Plugins, cfg.LoadFaults)
	}
	for _, summary := range cfg.Plugins {
		if summary.Path == "" || summary.Fault == "" {
			t.Fatalf("%+v", summary)
		}
	}
}
