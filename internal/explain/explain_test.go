package explain

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"agentcfg/internal/config"
)

func TestExecuteSkillDestinations(t *testing.T) {
	root := t.TempDir()
	writeSkill(t, filepath.Join(root, ".agentcfg", "skills", "review"), "cursor")
	before := fileCount(t, root)

	var stdout, stderr bytes.Buffer
	err := Execute(context.Background(), root, []string{"explain", "skill", "review", "--harness", "codex"}, &stdout, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr: %s", stderr.String())
	}
	if fileCount(t, root) != before {
		t.Fatal("explain created or removed files")
	}
	cfg, err := config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	output := stdout.String()
	for _, line := range []string{
		"Skill: review",
		"Source: canonical",
		"Installation: directory",
		"Source path: " + cfg.Skills[0].Path,
		"Destinations:",
		"  claude-code: Not selected",
		"  codex: Not selected [requested]",
		"  cursor: Not installed",
		"  opencode: Not selected",
		"  gemini: Not selected",
	} {
		if !strings.Contains(output, line) {
			t.Fatalf("missing %q\n%s", line, output)
		}
	}
	if strings.Contains(output, "Plugin:") || strings.Contains(output, "Absent from") {
		t.Fatalf("unexpected plugin or absence line:\n%s", output)
	}

	stdout.Reset()
	if err := Execute(context.Background(), root, []string{"skill", "review", "--harness=cursor"}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "  cursor: Not installed [requested]") {
		t.Fatalf("requested unsynced harness was not marked:\n%s", stdout.String())
	}
}

func TestExecuteMCPFilterAndRedaction(t *testing.T) {
	root := t.TempDir()
	writeJSON(t, filepath.Join(root, ".agentcfg", "agentcfg.json"), map[string]any{
		"harnesses": []string{"cursor", "codex"},
	})
	writeJSON(t, filepath.Join(root, ".agentcfg", "mcp.json"), map[string]any{
		"mcpServers": map[string]any{
			"local": map[string]any{
				"command":   "node",
				"args":      []string{"server.js"},
				"cwd":       "",
				"harnesses": []string{"cursor"},
				"sharing":   "isolated",
				"env":       map[string]string{"API_TOKEN": "super-secret-env-value"},
			},
			"remote": map[string]any{
				"url":     "https://user:s3cret@mcp.example.test:8443/mcp?token=query-token-value",
				"headers": map[string]string{"Authorization": "Bearer header-secret"},
			},
			"oauthd": map[string]any{
				"url": "https://auth.example.test/mcp",
				"oauth": map[string]any{
					"clientId":            "oauth-client-id-secret",
					"issuer":              "https://issuer.example.test",
					"clientSecretEnv":     "OAUTH_CLIENT_SECRET_NAME",
					"redirectUrl":         "http://127.0.0.1:9/callback",
					"dynamicRegistration": false,
				},
			},
		},
	})

	var stdout, stderr bytes.Buffer
	if err := Execute(context.Background(), root, []string{"explain", "mcp", "local", "--harness", "codex"}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	output := stdout.String()
	for _, line := range []string{
		"MCP: local",
		"Source: canonical",
		"Type: stdio",
		"Sharing: isolated",
		"Installation: directory",
		"Source path: " + cfg.Servers["local"].Source,
		"  cursor: Not installed",
		"  codex: Not selected [requested]",
		"Absent from codex: harness filter",
	} {
		if !strings.Contains(output, line) {
			t.Fatalf("missing %q\n%s", line, output)
		}
	}
	if strings.Contains(output, "Host:") || strings.Contains(output, "super-secret-env-value") || strings.Contains(output, "Plugin:") {
		t.Fatalf("stdio report leaked env, host, or plugin fields:\n%s", output)
	}

	stdout.Reset()
	if err := Execute(context.Background(), root, []string{"explain", "mcp", "remote"}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	remote := stdout.String()
	if !strings.Contains(remote, "Host: mcp.example.test:8443") || !strings.Contains(remote, "Type: streamable-http") || !strings.Contains(remote, "Sharing: shared") {
		t.Fatalf("remote report:\n%s", remote)
	}
	if strings.Contains(remote, "Absent from") {
		t.Fatalf("unfiltered server reported a harness absence:\n%s", remote)
	}
	for _, secret := range []string{"s3cret", "query-token-value", "header-secret", "Bearer", "user:s3cret", "https://user"} {
		if strings.Contains(remote, secret) {
			t.Fatalf("remote report contains %q\n%s", secret, remote)
		}
	}

	stdout.Reset()
	if err := Execute(context.Background(), root, []string{"explain", "mcp", "oauthd", "--harness", "cursor"}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	oauth := stdout.String()
	if !strings.Contains(oauth, "Host: auth.example.test") || !strings.Contains(oauth, "  cursor: Not installed [requested]") {
		t.Fatalf("oauth report:\n%s", oauth)
	}
	for _, secret := range []string{"oauth-client-id-secret", "OAUTH_CLIENT_SECRET_NAME", "issuer.example.test", "127.0.0.1"} {
		if strings.Contains(oauth, secret) {
			t.Fatalf("oauth report contains %q\n%s", secret, oauth)
		}
	}
}

func TestExecuteUnknownAndUsage(t *testing.T) {
	root := t.TempDir()
	var stdout, stderr bytes.Buffer
	err := Execute(context.Background(), root, []string{"explain", "skill", "missing"}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), `unknown skill "missing"`) || stdout.Len() != 0 {
		t.Fatalf("skill error: %v\n%s", err, stdout.String())
	}
	err = Execute(context.Background(), root, []string{"explain", "mcp", "missing"}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), `unknown MCP server "missing"`) {
		t.Fatal(err)
	}
	err = Execute(context.Background(), root, []string{"explain"}, &stdout, &stderr)
	if !errors.Is(err, errUsage) {
		t.Fatal(err)
	}
	err = Execute(context.Background(), root, []string{"explain", "skill", "review", "--harness"}, &stdout, &stderr)
	if err == nil || stderr.Len() == 0 {
		t.Fatalf("missing harness value: err=%v stderr=%s", err, stderr.String())
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = Execute(ctx, root, []string{"explain", "skill", "review"}, io.Discard, io.Discard)
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestExecutePluginFromLoad(t *testing.T) {
	root := t.TempDir()
	plugin := filepath.Join(root, ".agentcfg", "plugins", "demo")
	writeJSON(t, filepath.Join(plugin, "plugin.json"), map[string]any{
		"$schema":     "https://agent-plugins.org/schemas/1.0.0/plugin.schema.json",
		"name":        "demo",
		"displayName": "Demo Helper",
		"version":     "9.9.9",
	})
	writeJSON(t, filepath.Join(plugin, "mcp.json"), map[string]any{
		"$schema": "https://agent-plugins.org/schemas/1.0.0/mcp.schema.json",
		"mcpServers": map[string]any{
			"tool": map[string]any{"type": "stdio", "command": "node"},
		},
	})
	writeSkill(t, filepath.Join(plugin, "skills", "review"), "cursor")
	cfg, err := config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Plugins) != 1 || len(cfg.Skills) != 1 || cfg.Skills[0].Name != "demo.review" {
		t.Fatalf("fixture plugins=%d skills=%v warnings=%v", len(cfg.Plugins), cfg.Skills, cfg.Warnings)
	}

	var stdout bytes.Buffer
	if err := Execute(context.Background(), root, []string{"explain", "skill", "review", "--harness", "codex"}, &stdout, io.Discard); err != nil {
		t.Fatal(err)
	}
	output := stdout.String()
	for _, line := range []string{
		"Skill: demo.review",
		"Source: plugin",
		"Plugin: demo",
		"Display name: Demo Helper",
		"Version: 9.9.9",
		"Installation: directory",
		"Source path: " + cfg.Skills[0].Path,
		"  cursor: Not installed",
		"  codex: Not selected [requested]",
	} {
		if !strings.Contains(output, line) {
			t.Fatalf("missing %q\n%s", line, output)
		}
	}

	stdout.Reset()
	if err := Execute(context.Background(), root, []string{"explain", "mcp", "demo.tool"}, &stdout, io.Discard); err != nil {
		t.Fatal(err)
	}
	mcp := stdout.String()
	for _, line := range []string{
		"MCP: demo.tool",
		"Source: plugin",
		"Type: stdio",
		"Sharing: shared",
		"Plugin: demo",
		"Display name: Demo Helper",
		"Version: 9.9.9",
		"Installation: directory",
		"Source path: " + cfg.Servers["demo.tool"].Source,
	} {
		if !strings.Contains(mcp, line) {
			t.Fatalf("missing %q\n%s", line, mcp)
		}
	}
}

func TestExplainChecksNativeDestinations(t *testing.T) {
	root := t.TempDir()
	writeSkill(t, filepath.Join(root, ".agentcfg", "skills", "review"), "cursor")
	dest := filepath.Join(root, ".cursor", "skills", "review")
	writeSkill(t, dest, "cursor")
	writeJSON(t, filepath.Join(root, ".agentcfg", "mcp.json"), map[string]any{
		"mcpServers": map[string]any{"demo": map[string]any{"command": "inert"}},
	})
	writeJSON(t, filepath.Join(root, ".cursor", "mcp.json"), map[string]any{
		"mcpServers": map[string]any{"demo": map[string]any{"command": "agentcfg", "args": []string{"connect", "--server", "demo", "--harness", "cursor"}}},
	})
	writeJSON(t, filepath.Join(root, ".claude.json"), map[string]any{
		"mcpServers": map[string]any{"demo": map[string]any{"command": "foreign", "args": []string{"secret-value"}}},
	})
	check := func(kind, name, want string) {
		t.Helper()
		var out bytes.Buffer
		err := Execute(context.Background(), root, []string{kind, name}, &out, io.Discard)
		if err != nil || !strings.Contains(out.String(), want) || strings.Contains(out.String(), "secret-value") {
			t.Fatalf("want %q, got %s (%v)", want, out.String(), err)
		}
	}
	check("skill", "review", "cursor: Installed")
	writeSkill(t, dest, "codex")
	check("skill", "review", "cursor: Different content")
	check("mcp", "demo", "cursor: Installed")
	check("mcp", "demo", "claude-code: Native provider")
	writeJSON(t, filepath.Join(root, ".codex", "plugins", "cache", "team", "helper", "local", "mcp.json"), map[string]any{
		"mcpServers": map[string]any{"remote": map[string]any{"url": "https://example.test?token=secret-value"}},
	})
	if err := os.WriteFile(filepath.Join(root, ".codex", "config.toml"), []byte("[plugins.\"helper@team\"]\nenabled = true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	check("mcp", "remote", "Native plugin: codex helper@team")
}

func TestPluginMatchPrintsMetadata(t *testing.T) {
	root := t.TempDir()
	outer := filepath.Join(root, "outer")
	inner := filepath.Join(outer, "inner")
	if err := os.MkdirAll(inner, 0o700); err != nil {
		t.Fatal(err)
	}
	sibling := filepath.Join(root, "outer-backup")
	cfg := &config.Config{
		Settings: config.Settings{Harnesses: []string{"cursor", "codex"}},
		Plugins: []config.PluginSummary{
			{Name: "outer", DisplayName: "Outer Tools", Version: "1.0.0", Path: outer},
			{Name: "inner", DisplayName: "Inner Tools", Version: "2.0.0", Path: inner},
		},
		Skills: []config.Skill{{
			Name: "inner.review", Path: filepath.Join(inner, "skills", "review"), Harnesses: []string{"cursor"},
		}},
		Servers: map[string]config.Server{
			"inner.remote": {
				Name: "inner.remote", Type: "streamable-http", Sharing: "isolated",
				Source:    filepath.Join(inner, "mcp.json"),
				URL:       "https://user:s3cret@plugins.example.test/hidden?token=query-token-value",
				Env:       map[string]string{"API_TOKEN": "super-secret-env-value"},
				Headers:   map[string]string{"Authorization": "Bearer header-secret"},
				Harnesses: []string{"none"},
				OAuth:     &config.OAuthConfig{ClientID: "oauth-client-id-secret"},
			},
		},
	}

	var stdout bytes.Buffer
	if err := explainSkill(cfg, "inner.review", "codex", &stdout); err != nil {
		t.Fatal(err)
	}
	output := stdout.String()
	for _, line := range []string{
		"Skill: inner.review",
		"Source: plugin",
		"Plugin: inner",
		"Display name: Inner Tools",
		"Version: 2.0.0",
		"Installation: directory",
		"Source path: " + filepath.Join(inner, "skills", "review"),
		"  cursor: Not installed",
		"  codex: Not selected [requested]",
	} {
		if !strings.Contains(output, line) {
			t.Fatalf("missing %q\n%s", line, output)
		}
	}
	if strings.Contains(output, "Outer Tools") || strings.Contains(output, "1.0.0") {
		t.Fatalf("shorter plugin prefix won:\n%s", output)
	}

	stdout.Reset()
	cfg.Skills = append(cfg.Skills, config.Skill{Name: "plain", Path: filepath.Join(sibling, "plain")})
	if err := explainSkill(cfg, "plain", "", &stdout); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "Source: canonical") || strings.Contains(stdout.String(), "Plugin:") {
		t.Fatalf("sibling path matched a plugin:\n%s", stdout.String())
	}

	stdout.Reset()
	if err := explainMCP(cfg, "inner.remote", "cursor", &stdout); err != nil {
		t.Fatal(err)
	}
	remote := stdout.String()
	for _, line := range []string{
		"MCP: inner.remote",
		"Source: plugin",
		"Type: streamable-http",
		"Sharing: isolated",
		"Plugin: inner",
		"Display name: Inner Tools",
		"Version: 2.0.0",
		"Installation: directory",
		"Host: plugins.example.test",
		"  cursor: Not selected [requested]",
		"  codex: Not selected",
		"Absent from cursor: harness filter",
	} {
		if !strings.Contains(remote, line) {
			t.Fatalf("missing %q\n%s", line, remote)
		}
	}
	for _, secret := range []string{"s3cret", "query-token-value", "header-secret", "super-secret-env-value", "oauth-client-id-secret", "Bearer"} {
		if strings.Contains(remote, secret) {
			t.Fatalf("plugin MCP report contains %q\n%s", secret, remote)
		}
	}
}

func TestLinkedInstallation(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(t.TempDir(), "plugin")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "linked-plugin")
	kind := linkDir(t, target, link)
	cfg := &config.Config{
		Settings: config.Settings{Harnesses: []string{"cursor"}},
		Plugins:  []config.PluginSummary{{Name: "demo", DisplayName: "Demo", Version: "1.4.2", Path: link}},
		Skills:   []config.Skill{{Name: "demo.review", Path: filepath.Join(link, "skills", "review")}},
	}
	var stdout bytes.Buffer
	if err := explainSkill(cfg, "demo.review", "", &stdout); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "Installation: "+kind) || !strings.Contains(stdout.String(), "Version: 1.4.2") {
		t.Fatalf("installation %s\n%s", kind, stdout.String())
	}
}

func TestExecuteLinkedPlugin(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(t.TempDir(), "payload")
	writeJSON(t, filepath.Join(target, "plugin.json"), map[string]any{
		"$schema":     "https://agent-plugins.org/schemas/1.0.0/plugin.schema.json",
		"name":        "demo",
		"displayName": "Linked Demo",
		"version":     "3.1.0",
	})
	writeSkill(t, filepath.Join(target, "skills", "review"), "")
	link := filepath.Join(root, ".agentcfg", "plugins", "demo")
	kind := linkDir(t, target, link)

	var stdout bytes.Buffer
	if err := Execute(context.Background(), root, []string{"explain", "skill", "demo.review"}, &stdout, io.Discard); err != nil {
		t.Fatal(err)
	}
	output := stdout.String()
	for _, line := range []string{
		"Skill: demo.review",
		"Source: plugin",
		"Plugin: demo",
		"Display name: Linked Demo",
		"Version: 3.1.0",
		"Installation: " + kind,
	} {
		if !strings.Contains(output, line) {
			t.Fatalf("missing %q\n%s", line, output)
		}
	}
}

func TestWindowsJunctionSkill(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("junctions are Windows reparse points")
	}
	root := t.TempDir()
	target := filepath.Join(t.TempDir(), "review")
	writeSkill(t, target, "cursor")
	link := filepath.Join(root, ".agentcfg", "skills", "review")
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	output, err := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", link, target).CombinedOutput()
	if err != nil {
		t.Skipf("junction unavailable: %v: %s", err, output)
	}
	cfg, err := config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Skills) != 1 {
		t.Fatalf("skills: %+v warnings: %v", cfg.Skills, cfg.Warnings)
	}
	var stdout bytes.Buffer
	if err := Execute(context.Background(), root, []string{"explain", "skill", "review"}, &stdout, io.Discard); err != nil {
		t.Fatal(err)
	}
	text := stdout.String()
	for _, line := range []string{
		"Source: canonical",
		"Installation: junction",
		"Source path: " + cfg.Skills[0].Path,
		"  cursor: Not installed",
	} {
		if !strings.Contains(text, line) {
			t.Fatalf("missing %q\n%s", line, text)
		}
	}
}

func TestWindowsJunctionPlugin(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("junctions are Windows reparse points")
	}
	root := t.TempDir()
	target := filepath.Join(t.TempDir(), "payload")
	writeJSON(t, filepath.Join(target, "plugin.json"), map[string]any{
		"$schema":     "https://agent-plugins.org/schemas/1.0.0/plugin.schema.json",
		"name":        "demo",
		"displayName": "Junction Demo",
		"version":     "4.0.0",
	})
	writeSkill(t, filepath.Join(target, "skills", "review"), "cursor")
	link := filepath.Join(root, ".agentcfg", "plugins", "demo")
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	output, err := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", link, target).CombinedOutput()
	if err != nil {
		t.Skipf("junction unavailable: %v: %s", err, output)
	}
	var stdout bytes.Buffer
	if err := Execute(context.Background(), root, []string{"explain", "skill", "demo.review", "--harness", "codex"}, &stdout, io.Discard); err != nil {
		t.Fatal(err)
	}
	text := stdout.String()
	for _, line := range []string{
		"Skill: demo.review",
		"Source: plugin",
		"Plugin: demo",
		"Display name: Junction Demo",
		"Version: 4.0.0",
		"Installation: junction",
		"  cursor: Not installed",
		"  codex: Not selected [requested]",
	} {
		if !strings.Contains(text, line) {
			t.Fatalf("missing %q\n%s", line, text)
		}
	}
}

func writeSkill(t *testing.T, dir, harness string) {
	t.Helper()
	name := filepath.Base(dir)
	body := "---\nname: " + name + "\ndescription: Review the supplied source when asked.\n"
	if harness != "" {
		body += "metadata:\n  harness: " + harness + "\n"
	}
	body += "---\nRead the supplied source and report findings.\n"
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeJSON(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func fileCount(t *testing.T, root string) int {
	t.Helper()
	count := 0
	err := filepath.WalkDir(root, func(string, os.DirEntry, error) error {
		count++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return count
}

func linkDir(t *testing.T, target, link string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err == nil {
		return "symlink"
	} else if runtime.GOOS != "windows" {
		t.Skipf("symlink unavailable: %v", err)
	}
	output, err := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", link, target).CombinedOutput()
	if err != nil {
		t.Skipf("junction unavailable: %v: %s", err, output)
	}
	return "junction"
}
