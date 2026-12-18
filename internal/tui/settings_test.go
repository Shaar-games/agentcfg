package tui

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"agentcfg/internal/config"
)

func settingsFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, ".agentcfg")
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "mcp.json"), []byte(`{"mcpServers":{"alpha":{"command":"node","sharing":"shared"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

func putSettings(t *testing.T, root string, data string) {
	t.Helper()
	if err := os.WriteFile(settingsFile(root), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestServerHarnessBulkChoicePreservesOtherOverrides(t *testing.T) {
	root := settingsFixture(t)
	putSettings(t, root, "{\"harnesses\":[\"codex\",\"cursor\"],\"serverOverrides\":{\"alpha\":{\"sharing\":\"isolated\"}}}")
	cfg, err := config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := cfg.Servers["alpha"]
	if err := setServerHarnessSelection(root, snapshot, []string{"codex"}, cfg.Settings.Harnesses); err != nil {
		t.Fatal(err)
	}
	updated, err := config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	got := updated.Servers["alpha"]
	if got.Sharing != "isolated" || !config.Allows(got.Harnesses, "codex") || config.Allows(got.Harnesses, "cursor") {
		t.Fatalf("MCP selection or sharing lost: %+v", got)
	}
	if err := setServerHarnessSelection(root, snapshot, []string{"cursor"}, cfg.Settings.Harnesses); err == nil {
		t.Fatal("stale server availability selection was accepted")
	}
	if err := setServerHarnessSelection(root, got, []string{"codex"}, updated.Settings.Harnesses); !errors.Is(err, errNoChange) {
		t.Fatalf("unchanged selection should not rewrite canonical files: %v", err)
	}
}

func TestServerHarnessNoneAndMissingConfiguredHarnessRejected(t *testing.T) {
	root := settingsFixture(t)
	putSettings(t, root, "{\"harnesses\":[\"codex\",\"cursor\"],\"serverOverrides\":{\"alpha\":{\"harnesses\":[\"codex\",\"cursor\"],\"sharing\":\"isolated\"}}}")
	cfg, err := config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(settingsFile(root))
	if err != nil {
		t.Fatal(err)
	}
	if err := setServerHarnessSelection(root, cfg.Servers["alpha"], nil, cfg.Settings.Harnesses); err != nil {
		t.Fatal(err)
	}
	reloaded, err := config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(reloaded.Servers["alpha"].Harnesses, []string{"none"}) {
		t.Fatalf("empty selection did not disable MCP explicitly: %+v", reloaded.Servers["alpha"].Harnesses)
	}
	if err := setServerHarnessSelection(root, reloaded.Servers["alpha"], []string{"antigravity"}, reloaded.Settings.Harnesses); err == nil {
		t.Fatal("unconfigured harness permitted")
	}
	if bytes.Equal(before, []byte{}) {
		t.Fatal("invalid fixture")
	}
}

func TestHarnessSettingsAtomicBackupAndPreservation(t *testing.T) {
	root := settingsFixture(t)
	original := `{"harnesses":["codex","antigravity"],"runtime":{"idleTimeout":"7m"},"serverOverrides":{"alpha":{"harnesses":["codex"]}}}`
	putSettings(t, root, original)
	if err := setHarnessEnabled(root, "cursor", true, false); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if !enabledForHarness(cfg.Settings.Harnesses, "cursor") || cfg.Settings.Runtime.IdleTimeout != "7m" || len(cfg.Settings.ServerOverrides["alpha"].Harnesses) != 1 {
		t.Fatalf("settings lost other fields: %+v", cfg.Settings)
	}
	backups, err := filepath.Glob(settingsFile(root) + ".bak-*")
	if err != nil || len(backups) != 1 {
		t.Fatalf("expected one backup, got %v %v", backups, err)
	}
	data, err := os.ReadFile(backups[0])
	if err != nil || !bytes.Equal(data, []byte(original)) {
		t.Fatalf("backup not byte-identical to original: %s %v", data, err)
	}
	current, err := os.ReadFile(settingsFile(root))
	if err != nil {
		t.Fatal(err)
	}
	if err := setHarnessEnabled(root, "cursor", false, false); err == nil || !strings.Contains(err.Error(), "modified elsewhere") {
		t.Fatalf("stale toggle should fail: %v", err)
	}
	after, err := os.ReadFile(settingsFile(root))
	if err != nil || !bytes.Equal(current, after) {
		t.Fatal("stale write modified settings")
	}
	if err := setHarnessEnabled(root, "vscode", true, false); err == nil {
		t.Fatal("unsupported user-scope VS Code was enabled")
	}
}

func TestMultiSelectHarnessesSavedTogetherAndStaleSnapshotRejected(t *testing.T) {
	root := settingsFixture(t)
	original := `{"harnesses":["codex","cursor"],"runtime":{"idleTimeout":"8m"},"serverOverrides":{"alpha":{"sharing":"isolated"}}}`
	putSettings(t, root, original)
	if err := setHarnessSelection(root, []string{"antigravity", "codex", "gemini"}, []string{"codex", "cursor"}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cfg.Settings.Harnesses, []string{"codex", "antigravity", "gemini"}) ||
		cfg.Settings.Runtime.IdleTimeout != "8m" ||
		cfg.Settings.ServerOverrides["alpha"].Sharing != "isolated" {
		t.Fatalf("bulk harness selection lost settings: %+v", cfg.Settings)
	}
	backups, err := filepath.Glob(settingsFile(root) + ".bak-*")
	if err != nil || len(backups) != 1 {
		t.Fatalf("expected one atomic backup, found %v (%v)", backups, err)
	}
	if got, err := os.ReadFile(backups[0]); err != nil || string(got) != original {
		t.Fatalf("backup changed: %q (%v)", got, err)
	}
	if err := setHarnessSelection(root, []string{"cursor"}, []string{"codex", "cursor"}); err == nil || !strings.Contains(err.Error(), "changed elsewhere") {
		t.Fatalf("stale multi-select accepted: %v", err)
	}
	if err := setHarnessSelection(root, []string{"codex", "antigravity", "gemini"}, cfg.Settings.Harnesses); !errors.Is(err, errNoChange) {
		t.Fatalf("unchanged multi-select unexpectedly modified settings: %v", err)
	}
	if err := setHarnessSelection(root, []string{"vscode"}, cfg.Settings.Harnesses); err == nil {
		t.Fatal("unsupported harness selected")
	}
}

func TestMultiSelectHarnessesAllowsEmpty(t *testing.T) {
	root := settingsFixture(t)
	putSettings(t, root, `{"harnesses":["codex"]}`)
	if err := setHarnessSelection(root, []string{}, []string{"codex"}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(root)
	if err != nil || len(cfg.Settings.Harnesses) != 0 {
		t.Fatalf("empty multi-select did not disable all harnesses: %+v (%v)", cfg, err)
	}
}

func TestPowerShellUTF8BOMSettingsEditAndPluginInventory(t *testing.T) {
	root := settingsFixture(t)
	original := append([]byte{0xef, 0xbb, 0xbf}, []byte(`{"harnesses":["codex"],"serverOverrides":{},"runtime":{"idleTimeout":"7m"}}`)...)
	if err := os.WriteFile(settingsFile(root), original, 0600); err != nil {
		t.Fatal(err)
	}
	if err := setHarnessEnabled(root, "cursor", true, false); err != nil {
		t.Fatal(err)
	}
	updated, err := os.ReadFile(settingsFile(root))
	if err != nil || !bytes.HasPrefix(updated, []byte{0xef, 0xbb, 0xbf}) {
		t.Fatalf("BOM lost: %v (%q)", err, updated)
	}
	cfg, err := config.Load(root)
	if err != nil || !enabledForHarness(cfg.Settings.Harnesses, "cursor") || cfg.Settings.Runtime.IdleTimeout != "7m" {
		t.Fatalf("PowerShell settings corrupted: %+v (%v)", cfg, err)
	}
	backups, _ := filepath.Glob(settingsFile(root) + ".bak-*")
	if len(backups) != 1 {
		t.Fatalf("original backup missing: %v", backups)
	}
	backedUp, err := os.ReadFile(backups[0])
	if err != nil || !bytes.Equal(backedUp, original) {
		t.Fatal("BOM backup not byte-for-byte")
	}
	plugin := filepath.Join(root, ".agentcfg", "plugins", "demo")
	if err := os.MkdirAll(plugin, 0700); err != nil {
		t.Fatal(err)
	}
	raw := append([]byte{0xef, 0xbb, 0xbf}, []byte(`{"$schema":"https://agent-plugins.org/schemas/1.0.0/plugin.schema.json","name":"demo"}`)...)
	if err := os.WriteFile(filepath.Join(plugin, "plugin.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err = config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	plugins := discoverPlugins(root, cfg)
	if len(plugins) != 1 || !plugins[0].Valid || plugins[0].Name != "demo" {
		t.Fatalf("BOM plugin incorrectly reported invalid: %+v", plugins)
	}
}

func TestServerSharingOverrideKeepsExistingFilters(t *testing.T) {
	root := settingsFixture(t)
	putSettings(t, root, `{"serverOverrides":{"alpha":{"harnesses":["codex"]}},"harnesses":["codex"]}`)
	if err := setServerSharing(root, "alpha", "isolated", "shared"); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Servers["alpha"].Sharing != "isolated" || !config.Allows(cfg.Servers["alpha"].Harnesses, "codex") || config.Allows(cfg.Servers["alpha"].Harnesses, "cursor") {
		t.Fatalf("server override changed filters: %+v", cfg.Servers["alpha"])
	}
	var fields map[string]json.RawMessage
	updated, err := os.ReadFile(settingsFile(root))
	if err != nil || json.Unmarshal(updated, &fields) != nil {
		t.Fatal("settings JSON invalid")
	}
	if err := setServerSharing(root, "alpha", "shared", "shared"); err == nil {
		t.Fatal("stale sharing mode accepted")
	}
	if err := setServerSharing(root, "alpha", "private", "isolated"); err == nil {
		t.Fatal("invalid sharing mode accepted")
	}
}

func TestMissingSettingsCreatedAndInvalidSettingsPreserved(t *testing.T) {
	root := settingsFixture(t)
	if err := setHarnessEnabled(root, "codex", false, true); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(root)
	if err != nil || enabledForHarness(cfg.Settings.Harnesses, "codex") {
		t.Fatalf("defaults were not used for missing settings: %v %+v", err, cfg)
	}
	bad := `{"harnesses":["unknown"]}`
	putSettings(t, root, bad)
	if err := setHarnessEnabled(root, "cursor", true, false); err == nil {
		t.Fatal("invalid settings file was overwritten")
	}
	content, err := os.ReadFile(settingsFile(root))
	if err != nil || string(content) != bad {
		t.Fatal("invalid original config was not preserved")
	}
}

func TestPluginDiscoveryIncludesEmptyPluginAndInvalidManifest(t *testing.T) {
	root := settingsFixture(t)
	base := filepath.Join(root, ".agentcfg", "plugins")
	good := filepath.Join(base, "demo")
	bad := filepath.Join(base, "broken")
	for _, dir := range []string{good, bad} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	data := `{"$schema":"https://agent-plugins.org/schemas/1.0.0/plugin.schema.json","name":"demo","description":"Demo plugin"}`
	if err := os.WriteFile(filepath.Join(good, "plugin.json"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	plugins := discoverPlugins(root, cfg)
	if len(plugins) != 2 {
		t.Fatalf("unexpected plugins: %+v", plugins)
	}
	for _, plugin := range plugins {
		if plugin.Name == "demo" && !plugin.Valid || plugin.Name == "broken" && plugin.Valid {
			t.Fatalf("invalid plugin availability: %+v", plugin)
		}
	}
}

func TestPluginDiscoveryAcceptsV11Manifest(t *testing.T) {
	root := settingsFixture(t)
	plugin := filepath.Join(root, ".agentcfg", "plugins", "demo")
	if err := os.MkdirAll(filepath.Join(plugin, "assets"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plugin, "assets", "icon.png"), []byte("not-decoded"), 0o600); err != nil {
		t.Fatal(err)
	}
	data := `{
		"$schema":"https://agent-plugins.org/schemas/1.1.0/plugin.schema.json",
		"name":"demo",
		"displayName":"Demo",
		"description":"Demo plugin",
		"license":"MIT",
		"hooks":{"SessionStart":[{"command":"do-not-run"}]}
	}`
	if err := os.WriteFile(filepath.Join(plugin, "plugin.json"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	plugins := discoverPlugins(root, cfg)
	if len(plugins) != 1 || !plugins[0].Valid || plugins[0].Name != "demo" || plugins[0].Description != "Demo plugin" {
		t.Fatalf("v1.1 plugin incorrectly reported: %+v", plugins)
	}
	if len(cfg.Plugins) != 1 || cfg.Plugins[0].DisplayName != "Demo" || cfg.Plugins[0].Icon != "assets/icon.png" || cfg.Plugins[0].License != "MIT" {
		t.Fatalf("loaded summary: %+v", cfg.Plugins)
	}

	bad := `{"$schema":"https://agent-plugins.org/schemas/1.1.0/plugin.schema.json","name":"demo","displayName":1}`
	if err := os.WriteFile(filepath.Join(plugin, "plugin.json"), []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	plugins = discoverPlugins(root, cfg)
	if len(plugins) != 1 || plugins[0].Valid {
		t.Fatalf("non-string displayName accepted: %+v", plugins)
	}
}

func TestSettingsNoOpDoesNotCreateFiles(t *testing.T) {
	t.Run("pristine home", func(t *testing.T) {
		root := t.TempDir()
		cfg, err := config.Load(root)
		if err != nil {
			t.Fatal(err)
		}
		if err := setHarnessSelection(root, cfg.Settings.Harnesses, cfg.Settings.Harnesses); !errors.Is(err, errNoChange) {
			t.Fatalf("unchanged defaults: %v", err)
		}
		entries, err := os.ReadDir(root)
		if err != nil || len(entries) != 0 {
			t.Fatalf("no-op created files in an empty home: %v (%v)", entries, err)
		}
	})
	for _, operation := range []string{"harness", "selection", "sharing", "server availability"} {
		t.Run(operation, func(t *testing.T) {
			root := settingsFixture(t)
			original := `{"harnesses":["codex","cursor"]}`
			putSettings(t, root, original)
			cfg, err := config.Load(root)
			if err != nil {
				t.Fatal(err)
			}
			switch operation {
			case "harness":
				err = setHarnessEnabled(root, "codex", true, true)
			case "selection":
				err = setHarnessSelection(root, cfg.Settings.Harnesses, cfg.Settings.Harnesses)
			case "sharing":
				err = setServerSharing(root, "alpha", "shared", "shared")
			case "server availability":
				err = setServerHarnessSelection(root, cfg.Servers["alpha"], cfg.Settings.Harnesses, cfg.Settings.Harnesses)
			}
			if !errors.Is(err, errNoChange) {
				t.Fatalf("unchanged selection: %v", err)
			}
			entries, err := os.ReadDir(filepath.Join(root, ".agentcfg"))
			if err != nil || len(entries) != 2 {
				t.Fatalf("no-op created a lock, backup or temporary file: %v (%v)", entries, err)
			}
			if got, err := os.ReadFile(settingsFile(root)); err != nil || string(got) != original {
				t.Fatalf("no-op changed settings: %q (%v)", got, err)
			}
		})
	}
}

func TestServerAvailabilityRejectsChangedDefinition(t *testing.T) {
	for _, tt := range []struct{ name, before, after string }{
		{"command", `{"command":"node"}`, `{"command":"changed-program"}`},
		{"arguments", `{"command":"node","args":["first"]}`, `{"command":"node","args":["second"]}`},
		{"environment", `{"command":"node","env":{"MODE":"first"}}`, `{"command":"node","env":{"MODE":"second"}}`},
		{"url", `{"url":"https://example.invalid/first"}`, `{"url":"https://example.invalid/second"}`},
		{"headers", `{"url":"https://example.invalid/mcp","headers":{"X-Fixture":"first"}}`, `{"url":"https://example.invalid/mcp","headers":{"X-Fixture":"second"}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := settingsFixture(t)
			original := `{"harnesses":["codex","cursor"]}`
			putSettings(t, root, original)
			path := filepath.Join(root, ".agentcfg", "mcp.json")
			writeSource := func(definition string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(`{"mcpServers":{"alpha":`+definition+`}}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			writeSource(tt.before)
			cfg, err := config.Load(root)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := cfg.Servers["alpha"]; !ok {
				t.Fatalf("invalid fixture: %v", cfg.Warnings)
			}
			writeSource(tt.after)
			if err := setServerHarnessSelection(root, cfg.Servers["alpha"], []string{"codex"}, cfg.Settings.Harnesses); err == nil || !strings.Contains(err.Error(), "changed") {
				t.Fatalf("stale checklist changed availability for another server definition: %v", err)
			}
			if got, err := os.ReadFile(settingsFile(root)); err != nil || string(got) != original {
				t.Fatalf("rejected checklist changed settings: %q (%v)", got, err)
			}
			if entries, err := os.ReadDir(filepath.Join(root, ".agentcfg")); err != nil || len(entries) != 2 {
				t.Fatalf("rejected checklist created files: %v (%v)", entries, err)
			}
		})
	}
}

func TestServerAvailabilityPreservesConcurrentSharingEdit(t *testing.T) {
	root := settingsFixture(t)
	putSettings(t, root, `{"harnesses":["codex","cursor"]}`)
	cfg, err := config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := setServerSharing(root, "alpha", "isolated", "shared"); err != nil {
		t.Fatal(err)
	}
	if err := setServerHarnessSelection(root, cfg.Servers["alpha"], []string{"codex"}, cfg.Settings.Harnesses); err != nil {
		t.Fatal(err)
	}
	current, err := config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if server := current.Servers["alpha"]; server.Sharing != "isolated" || !config.Allows(server.Harnesses, "codex") || config.Allows(server.Harnesses, "cursor") {
		t.Fatalf("availability edit lost the independent sharing edit: %+v", server)
	}
}
