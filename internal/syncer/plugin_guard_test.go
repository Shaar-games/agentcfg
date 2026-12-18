package syncer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentcfg/internal/config"
)

func TestLoadFaultSuppressesManagedRemovals(t *testing.T) {
	root := t.TempDir()
	review := filepath.Join(root, ".agentcfg", "skills", "review")
	demoSkill := filepath.Join(root, ".agentcfg", "plugins", "demo", "skills", "check")
	writeTestFile(t, filepath.Join(review, "SKILL.md"), skillDoc("review", "Review original.\n"))
	writeTestFile(t, filepath.Join(demoSkill, "SKILL.md"), skillDoc("check", "Plugin original.\n"))
	pluginJSON := filepath.Join(root, ".agentcfg", "plugins", "demo", "plugin.json")
	fault := pluginJSON + ": invalid plugin manifest"
	cfg := &config.Config{
		Root: root,
		Servers: map[string]config.Server{
			"alpha":     {Name: "alpha", Type: "stdio", Command: "alpha", Sharing: "shared"},
			"demo.tool": {Name: "demo.tool", Type: "stdio", Command: "demo", Sharing: "shared", Source: filepath.Join(root, ".agentcfg", "plugins", "demo", "mcp.json")},
		},
		Skills: []config.Skill{
			{Name: "review", Path: review},
			{Name: "demo.check", Path: demoSkill},
		},
		Settings: config.Settings{Harnesses: []string{"cursor"}},
	}
	opts := Options{Root: root, Home: root, Binary: filepath.Join(root, "agentcfg.exe"), SkillMode: "copy"}
	mustApply(t, cfg, opts)

	writeTestFile(t, filepath.Join(review, "SKILL.md"), skillDoc("review", "Review updated.\n"))
	delete(cfg.Servers, "demo.tool")
	cfg.Servers["gamma"] = config.Server{Name: "gamma", Type: "stdio", Command: "gamma", Sharing: "shared"}
	cfg.Skills = []config.Skill{{Name: "review", Path: review}}
	cfg.LoadFaults = []string{fault}
	plan, err := BuildPlan(cfg, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(plan.Warnings, "\n"), fault) {
		t.Fatalf("warning missing fault text: %+v", plan.Warnings)
	}
	for _, change := range plan.Changes {
		if strings.Contains(change.Action, "remove managed skill") {
			t.Fatalf("load fault planned a skill removal: %+v", plan.Changes)
		}
	}
	if err := plan.Apply(); err != nil {
		t.Fatal(err)
	}
	mcp := readText(t, filepath.Join(root, ".cursor", "mcp.json"))
	if !strings.Contains(mcp, "demo.tool") || !strings.Contains(mcp, "gamma") || !strings.Contains(mcp, "alpha") {
		t.Fatalf("load fault dropped or failed to add MCP entries: %s", mcp)
	}
	if _, err := os.Stat(filepath.Join(root, ".cursor", "skills", "check", "SKILL.md")); err != nil {
		t.Fatalf("previously synced plugin skill was removed: %v", err)
	}
	if !strings.Contains(readText(t, filepath.Join(root, ".cursor", "skills", "review", "SKILL.md")), "Review updated.") {
		t.Fatal("still-loaded skill was not updated")
	}
	owned := plan.state.Configs[filepath.Join(root, ".cursor", "mcp.json")]
	if owned["demo.tool"] == "" || owned["gamma"] == "" || owned["alpha"] == "" {
		t.Fatalf("ownership after load fault: %+v", owned)
	}
	if plan.state.Skills[filepath.Join(root, ".cursor", "skills", "check")].Source == "" {
		t.Fatal("plugin skill ownership was dropped")
	}
	again, err := BuildPlan(cfg, opts)
	if err != nil || len(again.Changes) != 0 {
		t.Fatalf("load-fault sync not idempotent: %v %+v", err, again)
	}
}

func TestLoadFaultSuppressesInstructionRemoval(t *testing.T) {
	home := t.TempDir()
	source := filepath.Join(home, ".agentcfg", "AGENTS.md")
	writeTestFile(t, source, "# Shared\nKeep me.\n")
	cfg := &config.Config{Root: home, Settings: config.Settings{Harnesses: []string{"codex"}}}
	opts := Options{Root: home, Home: home, Scope: "user", Binary: filepath.Join(home, "agentcfg.exe"), SkillMode: "copy"}
	mustApply(t, cfg, opts)
	target := filepath.Join(home, ".codex", "AGENTS.md")
	before := readText(t, target)
	fault := filepath.Join(home, ".agentcfg", "plugins", "demo", "plugin.json") + ": unexpected end of JSON"
	writeTestFile(t, source, "---\nmetadata:\n  harness: none\n---\n# Ignored\n")
	cfg.LoadFaults = []string{fault}
	plan, err := BuildPlan(cfg, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(plan.Warnings, "\n"), fault) {
		t.Fatalf("warning missing fault text: %+v", plan.Warnings)
	}
	for _, change := range plan.Changes {
		if strings.Contains(change.Action, "remove managed") {
			t.Fatalf("load fault planned a removal: %+v", change)
		}
	}
	if err := plan.Apply(); err != nil {
		t.Fatal(err)
	}
	if got := readText(t, target); got != before {
		t.Fatalf("managed instructions removed after load fault: %s", got)
	}
	if plan.state.Instructions[target] == "" {
		t.Fatal("instruction ownership was dropped")
	}
}

func TestLoadFaultStillInstallsFreshEntries(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".agentcfg"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Root:       root,
		Servers:    map[string]config.Server{"alpha": {Name: "alpha", Type: "stdio", Command: "alpha", Sharing: "shared"}},
		Settings:   config.Settings{Harnesses: []string{"cursor"}},
		LoadFaults: []string{"plugin.json: broken"},
	}
	opts := Options{Root: root, Home: root, Binary: filepath.Join(root, "agentcfg.exe"), SkillMode: "copy"}
	plan := mustApply(t, cfg, opts)
	body := readText(t, filepath.Join(root, ".cursor", "mcp.json"))
	if !strings.Contains(body, "alpha") {
		t.Fatalf("load fault blocked an addition: %s", body)
	}
	if !strings.Contains(strings.Join(plan.Warnings, "\n"), "plugin.json: broken") {
		t.Fatalf("warning missing fault text: %+v", plan.Warnings)
	}
}

func TestMissingPluginWithoutLoadFaultStillPrunes(t *testing.T) {
	root := t.TempDir()
	demoSkill := filepath.Join(root, ".agentcfg", "plugins", "demo", "skills", "check")
	writeTestFile(t, filepath.Join(demoSkill, "SKILL.md"), skillDoc("check", "Plugin.\n"))
	cfg := &config.Config{
		Root: root,
		Servers: map[string]config.Server{
			"demo.tool": {Name: "demo.tool", Type: "stdio", Command: "demo", Sharing: "shared", Source: filepath.Join(root, ".agentcfg", "plugins", "demo", "mcp.json")},
		},
		Skills:   []config.Skill{{Name: "demo.check", Path: demoSkill}},
		Settings: config.Settings{Harnesses: []string{"cursor"}},
	}
	opts := Options{Root: root, Home: root, Binary: filepath.Join(root, "agentcfg.exe"), SkillMode: "copy"}
	mustApply(t, cfg, opts)
	// The plugin directory is gone from the loader's point of view: no fault was
	// recorded, so the previously synced copies are an intentional deletion.
	cfg.Servers = map[string]config.Server{}
	cfg.Skills = nil
	cfg.LoadFaults = nil
	plan := mustApply(t, cfg, opts)
	mcp := readText(t, filepath.Join(root, ".cursor", "mcp.json"))
	if strings.Contains(mcp, "demo.tool") {
		t.Fatalf("empty load faults kept a deleted plugin server: %s", mcp)
	}
	if _, err := os.Stat(filepath.Join(root, ".cursor", "skills", "check")); !os.IsNotExist(err) {
		t.Fatal("empty load faults kept a deleted plugin skill")
	}
	if plan.state.Configs[filepath.Join(root, ".cursor", "mcp.json")]["demo.tool"] != "" {
		t.Fatal("pruned server stayed in ownership")
	}
	if plan.state.Skills[filepath.Join(root, ".cursor", "skills", "check")].Source != "" {
		t.Fatal("pruned skill stayed in ownership")
	}
}
