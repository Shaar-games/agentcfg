package syncer

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentcfg/internal/config"
)

func syncTestRoot(t *testing.T) string {
	t.Helper()
	// Ownership keys use physical paths even when the runner's temp directory is an alias.
	root, err := normalizeScopeRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func mustApply(t *testing.T, cfg *config.Config, opts Options) *Plan {
	t.Helper()
	plan, err := BuildPlan(cfg, opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := plan.Apply(); err != nil {
		t.Fatal(err)
	}
	return plan
}

func readText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func skillDoc(name, body string) string {
	return "---\nname: " + name + "\ndescription: Fixture skill.\n---\n" + body
}

func TestUnknownOnlyWritesNothing(t *testing.T) {
	cfg, opts := fixture(t)
	opts.Only = []string{"mcp", "plugins"}
	if _, err := BuildPlan(cfg, opts); err == nil || !strings.Contains(err.Error(), "plugins") {
		t.Fatalf("unknown selection accepted: %v", err)
	}
	for _, rel := range []string{".cursor", ".mcp.json", filepath.Join(".agentcfg", "sync-project.json")} {
		if _, err := os.Stat(filepath.Join(cfg.Root, rel)); !os.IsNotExist(err) {
			t.Fatalf("unknown selection wrote %s (%v)", rel, err)
		}
	}
}

func TestExplicitAllCategoriesMatchFullSync(t *testing.T) {
	cfg, opts := fixture(t)
	full, err := BuildPlan(cfg, opts)
	if err != nil {
		t.Fatal(err)
	}
	opts.Only = []string{"instructions", "mcp", "skills"}
	explicit, err := BuildPlan(cfg, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(full.Changes) != len(explicit.Changes) {
		t.Fatalf("explicit categories changed the plan size: %d vs %d", len(explicit.Changes), len(full.Changes))
	}
	for i := range full.Changes {
		if full.Changes[i].Path != explicit.Changes[i].Path || full.Changes[i].Action != explicit.Changes[i].Action {
			t.Fatalf("change %d differs: %+v vs %+v", i, explicit.Changes[i], full.Changes[i])
		}
	}
}

func TestOnlyCategoryLeavesOtherOwnership(t *testing.T) {
	t.Run("skills leave mcp", func(t *testing.T) {
		cfg, opts := cursorPair(t)
		mustApply(t, cfg, opts)
		mcpPath := filepath.Join(cfg.Root, ".cursor", "mcp.json")
		before := readText(t, mcpPath)
		delete(cfg.Servers, "beta")
		notes := cfg.Skills[1].Path
		writeTestFile(t, filepath.Join(notes, "SKILL.md"), skillDoc("notes", "Updated notes.\n"))
		opts.Only = []string{"skills"}
		plan := mustApply(t, cfg, opts)
		if got := readText(t, mcpPath); got != before {
			t.Fatalf("skills-only sync rewrote MCP configuration:\n%s", got)
		}
		if !strings.Contains(readText(t, filepath.Join(cfg.Root, ".cursor", "skills", "notes", "SKILL.md")), "Updated notes.") {
			t.Fatal("selected skill was not updated")
		}
		if plan.state.Configs[mcpPath]["alpha"] == "" || plan.state.Configs[mcpPath]["beta"] == "" {
			t.Fatalf("mcp ownership was not copied forward: %+v", plan.state.Configs[mcpPath])
		}
	})
	t.Run("mcp leaves skills", func(t *testing.T) {
		cfg, opts := cursorPair(t)
		mustApply(t, cfg, opts)
		skillPath := filepath.Join(cfg.Root, ".cursor", "skills", "notes", "SKILL.md")
		before := readText(t, skillPath)
		writeTestFile(t, filepath.Join(cfg.Skills[1].Path, "SKILL.md"), skillDoc("notes", "Should stay.\n"))
		delete(cfg.Servers, "beta")
		opts.Only = []string{"mcp"}
		plan := mustApply(t, cfg, opts)
		if got := readText(t, skillPath); got != before {
			t.Fatalf("mcp-only sync rewrote a skill:\n%s", got)
		}
		mcp := readText(t, filepath.Join(cfg.Root, ".cursor", "mcp.json"))
		if strings.Contains(mcp, "beta") || !strings.Contains(mcp, "alpha") {
			t.Fatalf("selected MCP edit did not apply: %s", mcp)
		}
		notesDest := filepath.Join(cfg.Root, ".cursor", "skills", "notes")
		if plan.state.Skills[notesDest].Source == "" {
			t.Fatal("skill ownership was not copied forward")
		}
	})
}

func TestHarnessFilterLeavesOtherHarnesses(t *testing.T) {
	root := syncTestRoot(t)
	skill := filepath.Join(root, ".agentcfg", "skills", "review")
	writeTestFile(t, filepath.Join(skill, "SKILL.md"), skillDoc("review", "Review.\n"))
	cfg := &config.Config{
		Root: root,
		Servers: map[string]config.Server{
			"alpha": {Name: "alpha", Type: "stdio", Command: "alpha", Sharing: "shared"},
		},
		Skills:   []config.Skill{{Name: "review", Path: skill}},
		Settings: config.Settings{Harnesses: []string{"cursor", "claude-code"}},
	}
	opts := Options{Root: root, Home: root, Binary: filepath.Join(root, "agentcfg.exe"), SkillMode: "copy"}
	mustApply(t, cfg, opts)
	claudeMCP := filepath.Join(root, ".mcp.json")
	claudeSkill := filepath.Join(root, ".claude", "skills", "review", "SKILL.md")
	mcpBefore := readText(t, claudeMCP)
	skillBefore := readText(t, claudeSkill)
	cfg.Servers = map[string]config.Server{}
	cfg.Skills = nil
	opts.Harness = "cursor"
	plan, err := BuildPlan(cfg, opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range plan.Changes {
		if change.Path == claudeMCP || strings.Contains(change.Path, filepath.Join(".claude", "skills")) {
			t.Fatalf("unselected harness changed: %+v", change)
		}
	}
	if err := plan.Apply(); err != nil {
		t.Fatal(err)
	}
	if got := readText(t, claudeMCP); got != mcpBefore {
		t.Fatalf("claude MCP rewritten:\n%s", got)
	}
	if got := readText(t, claudeSkill); got != skillBefore {
		t.Fatalf("claude skill rewritten:\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(root, ".cursor", "skills", "review")); !os.IsNotExist(err) {
		t.Fatal("selected harness kept a removed skill")
	}
	cursorMCP := readText(t, filepath.Join(root, ".cursor", "mcp.json"))
	if strings.Contains(cursorMCP, "alpha") {
		t.Fatalf("selected harness kept a removed server: %s", cursorMCP)
	}
	if plan.state.Configs[claudeMCP]["alpha"] == "" {
		t.Fatal("claude ownership was dropped")
	}
	if plan.state.Skills[filepath.Join(root, ".claude", "skills", "review")].Source == "" {
		t.Fatal("claude skill ownership was dropped")
	}
}

func TestServerFilterPreservesOtherMCPEntries(t *testing.T) {
	for _, harness := range []string{"cursor", "codex"} {
		t.Run(harness, func(t *testing.T) {
			cfg, opts := twoServers(t, harness)
			oldBin := opts.Binary
			mustApply(t, cfg, opts)
			opts.Binary = filepath.Join(cfg.Root, "new-agentcfg.exe")
			opts.Server = "alpha"
			plan := mustApply(t, cfg, opts)
			path := nativeMCP(cfg.Root, harness)
			body := readText(t, path)
			if !strings.Contains(body, "alpha") || !strings.Contains(body, "beta") {
				t.Fatalf("filtered sync dropped an MCP entry: %s", body)
			}
			if !strings.Contains(body, "new-agentcfg.exe") || !strings.Contains(body, "old-agentcfg.exe") {
				t.Fatalf("binary update was not limited to the selected server: %s", body)
			}
			if plan.state.Configs[path]["alpha"] == "" || plan.state.Configs[path]["beta"] == "" {
				t.Fatalf("ownership missing: %+v", plan.state.Configs[path])
			}
			again, err := BuildPlan(cfg, opts)
			if err != nil || len(again.Changes) != 0 {
				t.Fatalf("selective server sync not idempotent: %v %+v", err, again)
			}
			delete(cfg.Servers, "beta")
			kept, err := BuildPlan(cfg, opts)
			if err != nil {
				t.Fatal(err)
			}
			if err := kept.Apply(); err != nil {
				t.Fatal(err)
			}
			body = readText(t, path)
			if !strings.Contains(body, "beta") || !strings.Contains(body, "old-agentcfg.exe") {
				t.Fatalf("unselected server was removed: %s", body)
			}
			if kept.state.Configs[path]["beta"] == "" {
				t.Fatal("unselected server ownership was dropped")
			}
			delete(cfg.Servers, "alpha")
			removed := mustApply(t, cfg, opts)
			body = readText(t, path)
			if strings.Contains(body, "\"alpha\"") || strings.Contains(body, "mcp_servers.alpha") || strings.Contains(body, "[mcp_servers.alpha]") {
				t.Fatalf("selected server was not removed: %s", body)
			}
			if strings.Contains(body, "beta") == false {
				t.Fatalf("remaining server was removed with the selection: %s", body)
			}
			if removed.state.Configs[path]["alpha"] != "" || removed.state.Configs[path]["beta"] == "" {
				t.Fatalf("ownership after selected removal: %+v", removed.state.Configs[path])
			}
			if strings.Contains(body, filepath.Base(oldBin)) == false && harness == "cursor" {
				t.Fatalf("preserved server lost its original command: %s", body)
			}
		})
	}
}

func TestSkillFilterPreservesOtherSkills(t *testing.T) {
	cfg, opts := cursorPair(t)
	mustApply(t, cfg, opts)
	notesDest := filepath.Join(cfg.Root, ".cursor", "skills", "notes", "SKILL.md")
	before := readText(t, notesDest)
	writeTestFile(t, filepath.Join(cfg.Skills[0].Path, "SKILL.md"), skillDoc("review", "Updated review.\n"))
	cfg.Skills = cfg.Skills[:1]
	opts.Skill = "review"
	plan := mustApply(t, cfg, opts)
	if got := readText(t, notesDest); got != before {
		t.Fatalf("unselected skill was rewritten: %s", got)
	}
	if !strings.Contains(readText(t, filepath.Join(cfg.Root, ".cursor", "skills", "review", "SKILL.md")), "Updated review.") {
		t.Fatal("selected skill was not updated")
	}
	if plan.state.Skills[filepath.Join(cfg.Root, ".cursor", "skills", "notes")].Source == "" {
		t.Fatal("unselected skill ownership was dropped")
	}
	again, err := BuildPlan(cfg, opts)
	if err != nil || len(again.Changes) != 0 {
		t.Fatalf("selective skill sync not idempotent: %v %+v", err, again)
	}
}

func TestNamedSelectionSkipsUnrelatedConflicts(t *testing.T) {
	cfg, opts := cursorPair(t)
	opts.Scope = "user"
	cfg.Settings.Harnesses = []string{"codex"}
	writeTestFile(t, filepath.Join(cfg.Root, ".agentcfg", "AGENTS.md"), "Shared.\n")
	initial := mustApply(t, cfg, opts)
	instructions := filepath.Join(cfg.Root, ".codex", "AGENTS.md")
	mcp := nativeMCP(cfg.Root, "codex")
	notes := filepath.Join(cfg.Root, ".codex", "skills", "notes")
	writeTestFile(t, instructions, "Manual instructions.\n")
	writeTestFile(t, filepath.Join(notes, "SKILL.md"), "Manual notes.\n")

	opts.Server = "alpha"
	delete(cfg.Servers, "alpha")
	after := mustApply(t, cfg, opts)
	if len(after.Changes) != 1 || after.Changes[0].Path != mcp || after.state.Configs[mcp]["alpha"] != "" {
		t.Fatal("server selection did not restrict changes to removing alpha")
	}
	writeTestFile(t, mcp, "manual invalid TOML [")
	opts.Server, opts.Skill = "", "review"
	writeTestFile(t, filepath.Join(cfg.Skills[0].Path, "SKILL.md"), skillDoc("review", "Updated.\n"))
	final := mustApply(t, cfg, opts)
	if len(final.Changes) != 1 || filepath.Base(final.Changes[0].Path) != "review" {
		t.Fatal("skill selection did not restrict changes to review")
	}
	if readText(t, mcp) != "manual invalid TOML [" || readText(t, instructions) != "Manual instructions.\n" || readText(t, filepath.Join(notes, "SKILL.md")) != "Manual notes.\n" {
		t.Fatal("an unrelated edit was overwritten")
	}
	if final.state.Blocks[mcp] != after.state.Blocks[mcp] || final.state.Configs[mcp]["beta"] != initial.state.Configs[mcp]["beta"] ||
		final.state.Skills[notes] != initial.state.Skills[notes] || final.state.Instructions[instructions] != initial.state.Instructions[instructions] {
		t.Fatal("ownership changed outside the selection")
	}
}

func TestPluginSelectionUsesSourceIDs(t *testing.T) {
	cfg, opts := cursorPair(t)
	plugin := "team." + strings.Repeat("x", 59)
	cfg.Skills[0].Name = plugin + ".review"
	cfg.Skills[1].Name = plugin + ".helpers.notes"
	standalone, managed := plugin+".local", plugin+".api.test"
	cfg.Servers[standalone] = config.Server{Name: standalone}
	cfg.Servers[managed] = config.Server{Name: managed, Plugin: plugin}
	initial := mustApply(t, cfg, opts)
	mcp := nativeMCP(cfg.Root, "cursor")
	notes := filepath.Join(cfg.Root, ".cursor", "skills", "notes")
	cfg.Servers = nil
	cfg.Skills = nil
	opts.Plugin, opts.Skill = plugin, "review"
	skills := mustApply(t, cfg, opts)
	if len(skills.Changes) != 1 || filepath.Base(skills.Changes[0].Path) != "review" || skills.state.ConfigPlugins[mcp][managed] != plugin {
		t.Fatal("relative skill selection did not preserve the plugin MCP provider")
	}
	opts.Skill = ""
	after := mustApply(t, cfg, opts)
	if after.state.Configs[mcp][managed] != "" || after.state.Configs[mcp][standalone] != initial.state.Configs[mcp][standalone] ||
		after.state.Skills[notes] != initial.state.Skills[notes] || !strings.Contains(readText(t, mcp), standalone) {
		t.Fatal("plugin selection matched a shared name prefix instead of the provider")
	}
}

func TestLegacySkillOwnershipCannotBeInferredFromDestination(t *testing.T) {
	cfg, opts := cursorPair(t)
	initial := mustApply(t, cfg, opts)
	dest := filepath.Join(cfg.Root, ".cursor", "skills", "review")
	legacy := initial.state.Skills[dest]
	legacy.Name = ""
	initial.state.Skills[dest] = legacy
	data, err := json.Marshal(initial.state)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, initial.statePath, string(data))
	opts.Skill = "review"
	cfg.Skills = nil
	if plan := mustApply(t, cfg, opts); len(plan.Changes) != 0 || plan.state.Skills[dest] != legacy {
		t.Fatal("folder name authorized deletion of an unidentified skill")
	}
	replacement := filepath.Join(cfg.Root, ".agentcfg", "plugins", "kit", "skills", "review")
	writeTestFile(t, filepath.Join(replacement, "SKILL.md"), skillDoc("review", "Replacement.\n"))
	opts.Skill = "kit.review"
	cfg.Skills = []config.Skill{{Name: opts.Skill, Path: replacement}}
	if _, err := BuildPlan(cfg, opts); err == nil || !strings.Contains(err.Error(), "cannot verify") {
		t.Fatalf("new source claimed an unidentified destination: %v", err)
	}
}

func TestPluginFilterLimitsSkillAndMCP(t *testing.T) {
	root := syncTestRoot(t)
	demoSkill := filepath.Join(root, ".agentcfg", "plugins", "demo", "skills", "review")
	otherSkill := filepath.Join(root, ".agentcfg", "plugins", "other", "skills", "note")
	localSkill := filepath.Join(root, ".agentcfg", "skills", "notes")
	writeTestFile(t, filepath.Join(demoSkill, "SKILL.md"), skillDoc("review", "Demo original.\n"))
	writeTestFile(t, filepath.Join(otherSkill, "SKILL.md"), skillDoc("note", "Other original.\n"))
	writeTestFile(t, filepath.Join(localSkill, "SKILL.md"), skillDoc("notes", "Local original.\n"))
	demoMCP := filepath.Join(root, ".agentcfg", "plugins", "demo", "mcp.json")
	otherMCP := filepath.Join(root, ".agentcfg", "plugins", "other", "mcp.json")
	localMCP := filepath.Join(root, ".agentcfg", "mcp.json")
	cfg := &config.Config{
		Root: root,
		Servers: map[string]config.Server{
			"demo.tool":  {Name: "demo.tool", Plugin: "demo", Type: "stdio", Command: "demo", Sharing: "shared", Source: demoMCP},
			"other.tool": {Name: "other.tool", Plugin: "other", Type: "stdio", Command: "other", Sharing: "shared", Source: otherMCP},
			"local":      {Name: "local", Type: "stdio", Command: "local", Sharing: "shared", Source: localMCP},
		},
		Skills: []config.Skill{
			{Name: "demo.review", Path: demoSkill},
			{Name: "other.note", Path: otherSkill},
			{Name: "notes", Path: localSkill},
		},
		Settings: config.Settings{Harnesses: []string{"cursor"}},
	}
	opts := Options{Root: root, Home: root, Binary: filepath.Join(root, "old-agentcfg.exe"), SkillMode: "copy"}
	mustApply(t, cfg, opts)
	writeTestFile(t, filepath.Join(demoSkill, "SKILL.md"), skillDoc("review", "Demo updated.\n"))
	delete(cfg.Servers, "demo.tool")
	delete(cfg.Servers, "other.tool")
	cfg.Servers["demo.extra"] = config.Server{Name: "demo.extra", Plugin: "demo", Type: "stdio", Command: "extra", Sharing: "shared", Source: demoMCP}
	cfg.Skills = []config.Skill{{Name: "demo.review", Path: demoSkill}, {Name: "notes", Path: localSkill}}
	opts.Plugin = "demo"
	plan := mustApply(t, cfg, opts)
	mcp := readText(t, filepath.Join(root, ".cursor", "mcp.json"))
	if strings.Contains(mcp, "demo.tool") || !strings.Contains(mcp, "demo.extra") || !strings.Contains(mcp, "other.tool") || !strings.Contains(mcp, "local") {
		t.Fatalf("plugin filter did not limit MCP edits: %s", mcp)
	}
	if !strings.Contains(readText(t, filepath.Join(root, ".cursor", "skills", "review", "SKILL.md")), "Demo updated.") {
		t.Fatal("selected plugin skill was not updated")
	}
	if !strings.Contains(readText(t, filepath.Join(root, ".cursor", "skills", "note", "SKILL.md")), "Other original.") {
		t.Fatal("other plugin skill was rewritten")
	}
	if !strings.Contains(readText(t, filepath.Join(root, ".cursor", "skills", "notes", "SKILL.md")), "Local original.") {
		t.Fatal("standalone skill was rewritten")
	}
	owned := plan.state.Configs[filepath.Join(root, ".cursor", "mcp.json")]
	if owned["demo.tool"] != "" || owned["demo.extra"] == "" || owned["other.tool"] == "" || owned["local"] == "" {
		t.Fatalf("plugin MCP ownership: %+v", owned)
	}
	if plan.state.Skills[filepath.Join(root, ".cursor", "skills", "note")].Source == "" || plan.state.Skills[filepath.Join(root, ".cursor", "skills", "notes")].Source == "" {
		t.Fatalf("plugin skill ownership dropped: %+v", plan.state.Skills)
	}
	again, err := BuildPlan(cfg, opts)
	if err != nil || len(again.Changes) != 0 {
		t.Fatalf("plugin filter not idempotent: %v %+v", err, again)
	}
}

func TestInstructionSelectionPreservesOtherCategories(t *testing.T) {
	home := syncTestRoot(t)
	source := filepath.Join(home, ".agentcfg", "AGENTS.md")
	writeTestFile(t, source, "# Shared\nOriginal.\n")
	cfg := &config.Config{
		Root:     home,
		Servers:  map[string]config.Server{"alpha": {Name: "alpha", Type: "stdio", Command: "alpha", Sharing: "shared"}},
		Settings: config.Settings{Harnesses: []string{"claude-code", "codex"}},
	}
	opts := Options{Root: home, Home: home, Scope: "user", Binary: filepath.Join(home, "agentcfg.exe"), SkillMode: "copy"}
	mustApply(t, cfg, opts)
	claude := filepath.Join(home, ".claude", "CLAUDE.md")
	codex := filepath.Join(home, ".codex", "AGENTS.md")
	codexMCP := filepath.Join(home, ".codex", "config.toml")

	t.Run("mcp leaves instructions", func(t *testing.T) {
		claudeBefore := readText(t, claude)
		codexBefore := readText(t, codex)
		writeTestFile(t, source, "---\nmetadata:\n  harness: none\n---\n# Gone\n")
		delete(cfg.Servers, "alpha")
		opts.Only = []string{"mcp"}
		plan := mustApply(t, cfg, opts)
		if readText(t, claude) != claudeBefore || readText(t, codex) != codexBefore {
			t.Fatal("mcp-only sync removed managed instructions")
		}
		if plan.state.Instructions[claude] == "" || plan.state.Instructions[codex] == "" {
			t.Fatalf("instruction ownership dropped: %+v", plan.state.Instructions)
		}
		if strings.Contains(readText(t, codexMCP), "alpha") {
			t.Fatal("selected MCP removal did not apply")
		}
	})
}

func TestHarnessFilterLeavesOtherInstructions(t *testing.T) {
	home := syncTestRoot(t)
	source := filepath.Join(home, ".agentcfg", "AGENTS.md")
	writeTestFile(t, source, "# Shared\nOriginal.\n")
	cfg := &config.Config{
		Root:     home,
		Settings: config.Settings{Harnesses: []string{"claude-code", "codex"}},
	}
	opts := Options{Root: home, Home: home, Scope: "user", Binary: filepath.Join(home, "agentcfg.exe"), SkillMode: "copy"}
	mustApply(t, cfg, opts)
	claude := filepath.Join(home, ".claude", "CLAUDE.md")
	before := readText(t, claude)
	writeTestFile(t, source, "# Shared\nUpdated.\n")
	opts.Harness = "codex"
	plan := mustApply(t, cfg, opts)
	if got := readText(t, claude); got != before {
		t.Fatalf("unselected instruction file rewritten: %s", got)
	}
	if !strings.Contains(readText(t, filepath.Join(home, ".codex", "AGENTS.md")), "Updated.") {
		t.Fatal("selected instruction was not updated")
	}
	if plan.state.Instructions[claude] == "" {
		t.Fatal("unselected instruction ownership was dropped")
	}
}

func cursorPair(t *testing.T) (*config.Config, Options) {
	t.Helper()
	root := syncTestRoot(t)
	review := filepath.Join(root, ".agentcfg", "skills", "review")
	notes := filepath.Join(root, ".agentcfg", "skills", "notes")
	writeTestFile(t, filepath.Join(review, "SKILL.md"), skillDoc("review", "Review.\n"))
	writeTestFile(t, filepath.Join(notes, "SKILL.md"), skillDoc("notes", "Notes.\n"))
	cfg := &config.Config{
		Root: root,
		Servers: map[string]config.Server{
			"alpha": {Name: "alpha", Type: "stdio", Command: "alpha", Sharing: "shared"},
			"beta":  {Name: "beta", Type: "stdio", Command: "beta", Sharing: "shared"},
		},
		Skills: []config.Skill{
			{Name: "review", Path: review},
			{Name: "notes", Path: notes},
		},
		Settings: config.Settings{Harnesses: []string{"cursor"}},
	}
	return cfg, Options{Root: root, Home: root, Binary: filepath.Join(root, "old-agentcfg.exe"), SkillMode: "copy"}
}

func twoServers(t *testing.T, harness string) (*config.Config, Options) {
	t.Helper()
	root := syncTestRoot(t)
	cfg := &config.Config{
		Root: root,
		Servers: map[string]config.Server{
			"alpha": {Name: "alpha", Type: "stdio", Command: "alpha", Sharing: "shared"},
			"beta":  {Name: "beta", Type: "stdio", Command: "beta", Sharing: "shared"},
		},
		Settings: config.Settings{Harnesses: []string{harness}},
	}
	return cfg, Options{Root: root, Home: root, Binary: filepath.Join(root, "old-agentcfg.exe"), SkillMode: "copy"}
}

func nativeMCP(root, harness string) string {
	if harness == "codex" {
		return filepath.Join(root, ".codex", "config.toml")
	}
	return filepath.Join(root, ".cursor", "mcp.json")
}
