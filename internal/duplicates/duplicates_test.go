package duplicates

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"agentcfg/internal/pathutil"
)

const (
	pluginSchema = "https://agent-plugins.org/schemas/1.0.0/plugin.schema.json"
	mcpSchema    = "https://agent-plugins.org/schemas/1.0.0/mcp.schema.json"
)

// Config.Load resolves macOS /var and Windows short paths before reporting.
func resolvedHome(t *testing.T) string {
	t.Helper()
	root, err := pathutil.Resolve(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func TestIdenticalPluginSkillsRecommendSingleSource(t *testing.T) {
	root := resolvedHome(t)
	body := "Review the same instructions.\n"
	writeSkill(t, filepath.Join(root, ".agentcfg", "plugins", "one", "skills", "review"), "review", body)
	writeSkill(t, filepath.Join(root, ".agentcfg", "plugins", "two", "skills", "review"), "review", body)
	writePluginManifest(t, root, "one", "one")
	writePluginManifest(t, root, "two", "two")
	putFile(t, filepath.Join(root, ".agentcfg", "plugins", "one", "skills", "review", "guide.txt"), "same bytes\n")
	putFile(t, filepath.Join(root, ".agentcfg", "plugins", "two", "skills", "review", "guide.txt"), "same bytes\n")

	before := checksumTree(t, root)
	stdout, stderr, err := run(t, root)
	if err != nil {
		t.Fatal(err)
	}
	if stderr != "" {
		t.Fatal(stderr)
	}
	if !sameChecksum(before, checksumTree(t, root)) {
		t.Fatal("duplicate report wrote files")
	}
	assertContains(t, stdout,
		filepath.Join(root, ".agentcfg", "plugins", "one", "skills", "review"),
		filepath.Join(root, ".agentcfg", "plugins", "two", "skills", "review"),
		"keep a single source; the file trees are byte-identical",
	)
	if strings.Contains(stdout, "migrate to the plugin") {
		t.Fatalf("two plugin copies are not a canonical migration:\n%s", stdout)
	}
}

func TestCanonicalAndPluginLeafRecommendsMigration(t *testing.T) {
	root := resolvedHome(t)
	body := "Shared skill body.\n"
	canonical := filepath.Join(root, ".agentcfg", "skills", "review")
	plugin := filepath.Join(root, ".agentcfg", "plugins", "demo", "skills", "review")
	writeSkill(t, canonical, "review", body)
	writeSkill(t, plugin, "review", body)
	writePluginManifest(t, root, "demo", "demo")
	putFile(t, filepath.Join(canonical, "guide.txt"), "same bytes\n")
	putFile(t, filepath.Join(plugin, "guide.txt"), "same bytes\n")

	stdout, _, err := run(t, root, "--skills")
	if err != nil {
		t.Fatal(err)
	}
	assertContains(t, stdout,
		canonical,
		plugin,
		"keep a single source; the file trees are byte-identical",
		"migrate to the plugin copy under .agentcfg/plugins (plugin demo)",
		"agentcfg plugin migrate demo",
	)
	if strings.Contains(stdout, "mcp:") {
		t.Fatalf("--skills included MCP output:\n%s", stdout)
	}
}

func TestSameManifestNameIdenticalTrees(t *testing.T) {
	root := resolvedHome(t)
	body := "One manifest shared by two directories.\n"
	alpha := filepath.Join(root, ".agentcfg", "skills", "alpha")
	beta := filepath.Join(root, ".agentcfg", "skills", "beta")
	// Both manifests declare alpha, so the directories match on skill name
	// even though one leaf does not match the manifest.
	writeSkill(t, alpha, "alpha", body)
	writeSkill(t, beta, "alpha", body)

	stdout, _, err := run(t, root, "--skills")
	if err != nil {
		t.Fatal(err)
	}
	assertContains(t, stdout, alpha, beta, "skill alpha", "byte-identical")
	if strings.Contains(stdout, "migrate to the plugin") {
		t.Fatalf("canonical copies should not recommend a plugin migration:\n%s", stdout)
	}
}

func TestSkillContentDiffAndExtraFile(t *testing.T) {
	root := resolvedHome(t)
	canonical := filepath.Join(root, ".agentcfg", "skills", "review")
	plugin := filepath.Join(root, ".agentcfg", "plugins", "demo", "skills", "review")
	writeSkill(t, canonical, "review", "canonical-body\n")
	writeSkill(t, plugin, "review", "plugin-body\n")
	writePluginManifest(t, root, "demo", "demo")
	putFile(t, filepath.Join(canonical, "notes.txt"), "only canonical\n")

	stdout, _, err := run(t, root, "--skills")
	if err != nil {
		t.Fatal(err)
	}
	assertContains(t, stdout,
		canonical,
		plugin,
		"migrate to the plugin copy under .agentcfg/plugins (plugin demo)",
		"SKILL.md content differs",
		"SKILL.md differs:",
		"-plugin-body",
		"+canonical-body",
		"other file: notes.txt",
	)
	if strings.Contains(stdout, "byte-identical") {
		t.Fatalf("different trees were reported identical:\n%s", stdout)
	}
	if strings.Contains(stdout, "truncated") {
		t.Fatalf("small diff was truncated:\n%s", stdout)
	}
	for _, line := range recommendationLines(stdout) {
		if strings.Contains(strings.ToLower(line), "twg") {
			t.Fatalf("recommendation guessed a TWG product: %s", line)
		}
	}
}

func TestSkillDiffIsBounded(t *testing.T) {
	root := t.TempDir()
	var left, right strings.Builder
	for i := range 250 {
		left.WriteString("old line ")
		left.WriteString(strings.Repeat("x", 8))
		left.WriteByte('\n')
		right.WriteString("new line ")
		right.WriteString(strings.Repeat("y", 8))
		right.WriteByte('\n')
		_ = i
	}
	writeSkill(t, filepath.Join(root, ".agentcfg", "plugins", "one", "skills", "review"), "review", left.String())
	writeSkill(t, filepath.Join(root, ".agentcfg", "plugins", "two", "skills", "review"), "review", right.String())
	writePluginManifest(t, root, "one", "one")
	writePluginManifest(t, root, "two", "two")

	stdout, _, err := run(t, root, "--skills")
	if err != nil {
		t.Fatal(err)
	}
	diff := diffLines(t, stdout)
	if len(diff) > maxDiffLines {
		t.Fatalf("diff has %d lines", len(diff))
	}
	if len(diff) != maxDiffLines || !strings.Contains(diff[len(diff)-1], "diff truncated to 200 lines") {
		t.Fatalf("diff was not bounded:\n%s", strings.Join(diff, "\n"))
	}
}

func TestSymlinkSkillsShareOneSource(t *testing.T) {
	root := resolvedHome(t)
	canonical := filepath.Join(root, ".agentcfg", "skills", "review")
	writeSkill(t, canonical, "review", "linked body\n")
	writePluginManifest(t, root, "demo", "demo")
	link := filepath.Join(root, ".agentcfg", "plugins", "demo", "skills", "review")
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(canonical, link); err != nil {
		if runtime.GOOS == "windows" || os.IsPermission(err) {
			t.Skipf("symlink unavailable: %v", err)
		}
		t.Fatal(err)
	}

	stdout, _, err := run(t, root, "--skills")
	if err != nil {
		t.Fatal(err)
	}
	assertContains(t, stdout, canonical, link, "these paths already share one source")
	if strings.Contains(stdout, "byte-identical") || strings.Contains(stdout, "SKILL.md content differs") {
		t.Fatalf("shared source was also compared as separate copies:\n%s", stdout)
	}
}

func TestMCPProvidersAreCanonicalAndPlugin(t *testing.T) {
	root := resolvedHome(t)
	writeMCP(t, filepath.Join(root, ".agentcfg", "mcp.json"), false, `{"echo":{"command":"inert"},"only-canonical":{"command":"inert"}}`)
	writePluginManifest(t, root, "demo", "demo")
	writeMCP(t, filepath.Join(root, ".agentcfg", "plugins", "demo", "mcp.json"), true, `{"echo":{"command":"inert"},"only-plugin":{"command":"inert"}}`)
	// A second definition that is not also canonical must not be reported.
	writePluginManifest(t, root, "other", "other")
	writeMCP(t, filepath.Join(root, ".agentcfg", "plugins", "other", "mcp.json"), true, `{"only-plugin":{"command":"inert"}}`)

	before := checksumTree(t, root)
	stdout, _, err := run(t, root, "--mcp")
	if err != nil {
		t.Fatal(err)
	}
	if !sameChecksum(before, checksumTree(t, root)) {
		t.Fatal("duplicate report wrote files")
	}
	canonical := filepath.Join(root, ".agentcfg", "mcp.json")
	plugin := filepath.Join(root, ".agentcfg", "plugins", "demo", "mcp.json")
	assertContains(t, stdout,
		"server echo",
		"provider: canonical "+canonical,
		"provider: plugin demo "+plugin,
		`server "echo" is defined by both the canonical configuration and plugin "demo"`,
	)
	if strings.Contains(stdout, "only-canonical") || strings.Contains(stdout, "only-plugin") {
		t.Fatalf("unique server names were reported:\n%s", stdout)
	}
	if strings.Contains(stdout, "skills:") || strings.Contains(stdout, "review") {
		t.Fatalf("--mcp included skills:\n%s", stdout)
	}
	for _, line := range recommendationLines(stdout) {
		if strings.Contains(strings.ToLower(line), "twg") {
			t.Fatalf("recommendation guessed a TWG product: %s", line)
		}
	}
}

func TestMCPCollisionWarningReportsBothSources(t *testing.T) {
	root := resolvedHome(t)
	// The loaded ids collide: canonical "demo.echo" and plugin demo's "echo".
	// The raw keys differ, so the report has to use the load warning.
	writeMCP(t, filepath.Join(root, ".agentcfg", "mcp.json"), false, `{"demo.echo":{"command":"inert"}}`)
	writePluginManifest(t, root, "demo", "demo")
	writeMCP(t, filepath.Join(root, ".agentcfg", "plugins", "demo", "mcp.json"), true, `{"echo":{"type":"stdio","command":"inert"}}`)

	stdout, _, err := run(t, root, "--mcp")
	if err != nil {
		t.Fatal(err)
	}
	assertContains(t, stdout,
		"server demo.echo",
		"provider: canonical "+filepath.Join(root, ".agentcfg", "mcp.json"),
		"provider: plugin demo "+filepath.Join(root, ".agentcfg", "plugins", "demo", "mcp.json"),
		"canonical configuration",
		"plugin \"demo\"",
	)
}

func TestNativeProvidersExcludeManagedProxies(t *testing.T) {
	root := resolvedHome(t)
	writeMCP(t, filepath.Join(root, ".agentcfg", "mcp.json"), false, `{"echo":{"command":"inert"},"other":{"command":"inert"}}`)
	native := filepath.Join(root, ".cursor", "mcp.json")
	writeMCP(t, native, false, `{"echo":{"command":"native","args":["secret-value"]},"other":{"command":"agentcfg","args":["connect","--server","other","--harness","cursor"]}}`)
	out, _, err := run(t, root, "--mcp")
	if err != nil {
		t.Fatal(err)
	}
	assertContains(t, out, "server echo", "provider: native cursor "+native, "provider: canonical")
	if strings.Contains(out, "secret-value") || strings.Contains(out, "server other") {
		t.Fatalf("credentials or managed proxies were reported: %s", out)
	}
}

func TestEnabledNativePluginProviders(t *testing.T) {
	root := resolvedHome(t)
	const entries = `{"echo":{"command":"inert","env":{"API_KEY":"secret-value"}},"off":{"command":"inert"}}`
	writeMCP(t, filepath.Join(root, ".agentcfg", "mcp.json"), false, entries)
	putFile(t, filepath.Join(root, ".codex", "config.toml"), `[plugins."kit@tools"]
enabled = true
[plugins."kit@tools".mcp_servers.off]
enabled = false
[plugins."disabled@tools"]
enabled = false
[plugins."ambiguous@tools"]
enabled = true`)
	for _, path := range []string{"kit/1", "disabled/1", "ambiguous/1", "ambiguous/2"} {
		writeMCP(t, filepath.Join(root, ".codex", "plugins", "cache", "tools", path, ".mcp.json"), false, entries)
	}
	claude := filepath.Join(root, ".claude", "plugins", "cache", "tools", "review", "1")
	writeMCP(t, filepath.Join(claude, ".mcp.json"), false, `{"echo":{"command":"inert"}}`)
	putFile(t, filepath.Join(root, ".claude", "settings.json"), `{"enabledPlugins":{"review@tools":true,"other@tools":true}}`)
	install, err := json.Marshal(claude)
	if err != nil {
		t.Fatal(err)
	}
	putFile(t, filepath.Join(root, ".claude", "plugins", "installed_plugins.json"), `{"plugins":{"review@tools":[{"scope":"user","installPath":`+string(install)+`}],"other@tools":[{"scope":"project","installPath":`+string(install)+`}]}}`)
	out, _, err := run(t, root, "--mcp")
	if err != nil {
		t.Fatal(err)
	}
	assertContains(t, out, "server echo", "provider: native codex plugin kit@tools", "provider: native claude-code plugin review@tools", "provider: canonical")
	for _, excluded := range []string{"secret-value", "server off", "other@tools", "ambiguous@tools", "disabled@tools"} {
		if strings.Contains(out, excluded) {
			t.Fatalf("reported %q: %s", excluded, out)
		}
	}
}

func TestTWGRecommendationRequiresManagedSource(t *testing.T) {
	root := resolvedHome(t)
	writeSkill(t, filepath.Join(root, ".agentcfg", "skills", "review"), "review", "local\n")
	source := filepath.Join(root, ".twg", "skills", "review")
	writeSkill(t, source, "review", "external\n")
	dest := filepath.Join(root, ".cursor", "skills", "review")
	if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(source, dest); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	out, _, err := run(t, root, "--skills")
	if err != nil {
		t.Fatal(err)
	}
	assertContains(t, out, "managed by TWG", source)
}

func TestFlagsFilterSections(t *testing.T) {
	root := t.TempDir()
	writeSkill(t, filepath.Join(root, ".agentcfg", "skills", "review"), "review", "canonical-body\n")
	writeSkill(t, filepath.Join(root, ".agentcfg", "plugins", "demo", "skills", "review"), "review", "plugin-body\n")
	writePluginManifest(t, root, "demo", "demo")
	writeMCP(t, filepath.Join(root, ".agentcfg", "mcp.json"), false, `{"echo":{"command":"inert"}}`)
	writeMCP(t, filepath.Join(root, ".agentcfg", "plugins", "demo", "mcp.json"), true, `{"echo":{"command":"inert"}}`)

	both, _, err := run(t, root)
	if err != nil {
		t.Fatal(err)
	}
	assertContains(t, both, "skills:", "skill review", "mcp:", "server echo")

	skills, _, err := run(t, root, "--skills")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(skills, "echo") || strings.Contains(skills, "mcp:") {
		t.Fatalf("--skills leaked MCP details:\n%s", skills)
	}
	mcp, _, err := run(t, root, "--mcp")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(mcp, "review") || strings.Contains(mcp, "skills:") {
		t.Fatalf("--mcp leaked skill details:\n%s", mcp)
	}

	again, _, err := run(t, root, "--mcp", "--skills")
	if err != nil {
		t.Fatal(err)
	}
	assertContains(t, again, "skill review", "server echo")
}

func TestNoDuplicates(t *testing.T) {
	root := t.TempDir()
	writeSkill(t, filepath.Join(root, ".agentcfg", "skills", "review"), "review", "only one\n")
	writeMCP(t, filepath.Join(root, ".agentcfg", "mcp.json"), false, `{"echo":{"command":"inert"}}`)

	stdout, stderr, err := run(t, root)
	if err != nil {
		t.Fatal(err)
	}
	if stderr != "" {
		t.Fatal(stderr)
	}
	assertContains(t, stdout, "skills:\n  no duplicates\n", "mcp:\n  no duplicates\n")
}

func TestUsageErrors(t *testing.T) {
	root := t.TempDir()
	for _, args := range [][]string{{"--apply"}, {"--unknown"}, {"extra"}, {"--skills", "--apply"}} {
		stdout, stderr, err := run(t, root, args...)
		if err == nil {
			t.Fatalf("args %q returned nil", args)
		}
		if stdout != "" {
			t.Fatalf("args %q wrote a report:\n%s", args, stdout)
		}
		if !strings.Contains(stderr, "usage: duplicates [--skills] [--mcp]") {
			t.Fatalf("args %q stderr = %q", args, stderr)
		}
	}
}

func TestInvalidConfigReturnsError(t *testing.T) {
	root := t.TempDir()
	putFile(t, filepath.Join(root, ".agentcfg", "agentcfg.json"), `{"harnesses":"nope"}`)
	stdout, _, err := run(t, root)
	if err == nil {
		t.Fatal("expected load error")
	}
	if stdout != "" {
		t.Fatalf("wrote a report after load failure:\n%s", stdout)
	}
}

func TestCancelledContext(t *testing.T) {
	root := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var stdout, stderr bytes.Buffer
	err := Execute(ctx, root, nil, &stdout, &stderr)
	if err == nil {
		t.Fatal("expected cancellation")
	}
}

func run(t *testing.T, root string, args ...string) (string, string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	err := Execute(context.Background(), root, args, &stdout, &stderr)
	return stdout.String(), stderr.String(), err
}

func writeSkill(t *testing.T, dir, name, body string) {
	t.Helper()
	content := "---\nname: " + name + "\ndescription: Fixture skill for duplicate checks.\n---\n" + body
	putFile(t, filepath.Join(dir, "SKILL.md"), content)
}

func writePluginManifest(t *testing.T, root, folder, name string) {
	t.Helper()
	putFile(t, filepath.Join(root, ".agentcfg", "plugins", folder, "plugin.json"),
		`{"$schema":"`+pluginSchema+`","name":"`+name+`"}`)
}

func writeMCP(t *testing.T, path string, portable bool, servers string) {
	t.Helper()
	var content string
	if portable {
		content = `{"$schema":"` + mcpSchema + `","mcpServers":` + servers + `}`
	} else {
		content = `{"mcpServers":` + servers + `}`
	}
	putFile(t, path, content)
}

func putFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertContains(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Fatalf("output lacks %q:\n%s", part, text)
		}
	}
}

func recommendationLines(text string) []string {
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "recommendation:") {
			lines = append(lines, line)
		}
	}
	return lines
}

func diffLines(t *testing.T, text string) []string {
	t.Helper()
	const marker = "  SKILL.md differs:\n"
	index := strings.Index(text, marker)
	if index < 0 {
		t.Fatalf("missing diff marker:\n%s", text)
	}
	rest := text[index+len(marker):]
	var lines []string
	for _, line := range strings.Split(rest, "\n") {
		if line == "" {
			break
		}
		if !strings.HasPrefix(line, "  ") {
			break
		}
		lines = append(lines, strings.TrimPrefix(line, "  "))
	}
	return lines
}

func checksumTree(t *testing.T, root string) map[string]string {
	t.Helper()
	sums := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			sums[rel] = "link:" + target
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		sums[rel] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return sums
}

func sameChecksum(before, after map[string]string) bool {
	if len(before) != len(after) {
		return false
	}
	for key, value := range before {
		if after[key] != value {
			return false
		}
	}
	return true
}
