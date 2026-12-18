package syncer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"agentcfg/internal/config"

	"github.com/pelletier/go-toml/v2"
	"github.com/tailscale/hujson"
)

// selection is the plan-time view of Options filters. Zero Options produce a
// selection that admits every category, plugin, skill, server, and harness.
type selection struct {
	mcp, skills, instructions bool
	plugin, skill, server     string
	harness                   string
}

func parseSelection(opts Options) (selection, error) {
	sel := selection{mcp: true, skills: true, instructions: true, plugin: opts.Plugin, skill: opts.Skill, server: opts.Server, harness: opts.Harness}
	if len(opts.Only) == 0 {
		return sel, nil
	}
	sel.mcp, sel.skills, sel.instructions = false, false, false
	for _, value := range opts.Only {
		switch value {
		case "mcp":
			sel.mcp = true
		case "skills":
			sel.skills = true
		case "instructions":
			sel.instructions = true
		default:
			return selection{}, fmt.Errorf("unknown sync selection %q; expected mcp, skills, or instructions", value)
		}
	}
	return sel, nil
}

func (s selection) allowsHarness(name string) bool {
	return s.harness == "" || s.harness == name
}

func (s selection) allowsServer(name string, server config.Server) bool {
	if s.server != "" && name != s.server {
		return false
	}
	if s.plugin != "" && !pluginContent(s.plugin, name, server.Source) {
		return false
	}
	return true
}

func (s selection) allowsSkill(name, path string) bool {
	if s.skill != "" && name != s.skill {
		return false
	}
	if s.plugin != "" && !pluginContent(s.plugin, name, path) {
		return false
	}
	return true
}

func (s selection) preservesServer(name string) bool {
	if s.server == "" && s.plugin == "" {
		return false
	}
	return !s.matchesOwnedServer(name)
}

func (s selection) matchesOwnedServer(name string) bool {
	if s.server != "" && name != s.server {
		return false
	}
	if s.plugin != "" && !pluginContent(s.plugin, name, "") {
		return false
	}
	return true
}

func (s selection) preservesSkill(source, destination string) bool {
	if s.skill == "" && s.plugin == "" {
		return false
	}
	return !s.matchesOwnedSkill(source, destination)
}

func (s selection) matchesOwnedSkill(source, destination string) bool {
	pluginDir, base, inPlugin := skillSourceParts(source)
	if base == "" {
		base = filepath.Base(destination)
	}
	var names []string
	if inPlugin && pluginDir != "" && base != "" {
		names = append(names, pluginDir+"."+base)
	} else if base != "" {
		names = append(names, base)
	}
	if s.plugin != "" {
		matched := pathUnderPlugin(source, s.plugin) || (inPlugin && pluginDir == s.plugin)
		for _, name := range names {
			if pluginContent(s.plugin, name, "") {
				matched = true
			}
		}
		if !matched {
			return false
		}
	}
	if s.skill != "" {
		matched := false
		for _, name := range names {
			if name == s.skill {
				matched = true
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

func pluginContent(plugin, name, source string) bool {
	if plugin == "" {
		return true
	}
	if name == plugin || strings.HasPrefix(name, plugin+".") {
		return true
	}
	return pathUnderPlugin(source, plugin)
}

func pathUnderPlugin(path, plugin string) bool {
	if path == "" || plugin == "" || strings.ContainsAny(plugin, `/\`) {
		return false
	}
	parts := strings.Split(filepath.ToSlash(filepath.Clean(path)), "/")
	for i := 0; i+2 < len(parts); i++ {
		if parts[i] == ".agentcfg" && parts[i+1] == "plugins" && parts[i+2] == plugin {
			return true
		}
	}
	return false
}

func skillSourceParts(source string) (pluginDir, base string, inPlugin bool) {
	if source == "" {
		return "", "", false
	}
	parts := strings.Split(filepath.ToSlash(filepath.Clean(source)), "/")
	for i := 0; i+1 < len(parts); i++ {
		if parts[i] != ".agentcfg" {
			continue
		}
		if parts[i+1] == "plugins" && i+2 < len(parts) {
			dir := parts[i+2]
			name := filepath.Base(source)
			if i+4 < len(parts) && parts[i+3] == "skills" {
				name = parts[i+4]
			}
			return dir, name, true
		}
		if parts[i+1] == "skills" && i+2 < len(parts) {
			return "", parts[i+2], false
		}
	}
	return "", filepath.Base(source), false
}

func (p *Plan) limitSkillChanges() bool {
	return p.selection.skill != "" || p.selection.plugin != "" || p.selection.harness != "" || p.blockManagedRemoval()
}

func (p *Plan) retainConfig(path string, old manifest) {
	if owned := old.Configs[path]; len(owned) > 0 {
		copied := make(map[string]string, len(owned))
		for name, hash := range owned {
			copied[name] = hash
		}
		p.state.Configs[path] = copied
	}
	if block := old.Blocks[path]; block != "" {
		p.state.Blocks[path] = block
	}
}

func (p *Plan) retainSkillsUnder(dir string, old manifest) {
	for path, record := range old.Skills {
		if filepath.Dir(path) == dir {
			p.state.Skills[path] = record
		}
	}
}

// preparePreservedMCP keeps owned MCP entries that this plan must not edit.
// Codex rewrites its whole managed block, so a TOML file with nothing editable
// to change is left byte-for-byte alone after the usual conflict checks.
// JSON files are patched per entry; preserved entries are fed back as their
// current objects so editJSON does not remove them.
func (p *Plan) preparePreservedMCP(t target, desired map[string]map[string]any, old manifest) (bool, map[string]map[string]any, error) {
	previous := old.Configs[t.path]
	if !p.preservesAnyMCP(previous, desired) {
		return false, desired, nil
	}
	if t.toml && !p.mcpHasEdits(desired, previous) {
		if err := p.verifyFrozenMCP(t, previous, old.Blocks[t.path]); err != nil {
			return false, nil, err
		}
		p.retainConfig(t.path, old)
		return true, desired, nil
	}
	next, err := p.withPreservedMCP(t, desired, previous)
	return false, next, err
}

func (p *Plan) preservesAnyMCP(previous map[string]string, desired map[string]map[string]any) bool {
	for name := range previous {
		if _, ok := desired[name]; !ok && p.keepOwnedMCP(name) {
			return true
		}
	}
	return false
}

func (p *Plan) mcpHasEdits(desired map[string]map[string]any, previous map[string]string) bool {
	for name, wanted := range desired {
		if previous[name] != digest(wanted) {
			return true
		}
	}
	for name := range previous {
		if _, ok := desired[name]; ok || p.keepOwnedMCP(name) {
			continue
		}
		return true
	}
	return false
}

func (p *Plan) withPreservedMCP(t target, desired map[string]map[string]any, previous map[string]string) (map[string]map[string]any, error) {
	var missing []string
	for name := range previous {
		if _, ok := desired[name]; !ok && p.keepOwnedMCP(name) {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		return desired, nil
	}
	before, _, err := readOptional(t.path)
	if err != nil {
		return nil, err
	}
	entries, err := managedMCPEntries(t, before)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", t.path, err)
	}
	planned := make(map[string]map[string]any, len(desired)+len(missing))
	for name, entry := range desired {
		planned[name] = entry
	}
	for _, name := range missing {
		entry, ok := entries[name].(map[string]any)
		if !ok {
			continue
		}
		planned[name] = cloneAnyMap(entry)
	}
	return planned, nil
}

func (p *Plan) verifyFrozenMCP(t target, previous map[string]string, block string) error {
	before, _, err := readOptional(t.path)
	if err != nil {
		return err
	}
	entries, err := managedMCPEntries(t, before)
	if err != nil {
		return fmt.Errorf("%s: %w", t.path, err)
	}
	desired := make(map[string]map[string]any, len(previous))
	for name := range previous {
		entry, ok := entries[name].(map[string]any)
		if !ok {
			continue
		}
		desired[name] = entry
	}
	if _, _, _, err := editTOML(before, desired, previous, block); err != nil {
		return fmt.Errorf("%s: %w", t.path, err)
	}
	return nil
}

func managedMCPEntries(t target, before []byte) (map[string]any, error) {
	if t.toml {
		return tomlEntries(t.key, before)
	}
	return jsonEntries(t.key, before)
}

func jsonEntries(key string, before []byte) (map[string]any, error) {
	before = bytes.TrimPrefix(before, []byte{0xef, 0xbb, 0xbf})
	if len(bytes.TrimSpace(before)) == 0 {
		return map[string]any{}, nil
	}
	if _, err := uniqueJSONObject(before); err != nil {
		return nil, err
	}
	standard, err := hujson.Standardize(append([]byte(nil), before...))
	if err != nil {
		return nil, err
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(standard, &document); err != nil || document == nil {
		return nil, fmt.Errorf("configuration must be an object")
	}
	raw, ok := document[key]
	if !ok {
		return map[string]any{}, nil
	}
	entries := map[string]any{}
	if err := json.Unmarshal(raw, &entries); err != nil || entries == nil {
		return nil, fmt.Errorf("%s must be an object", key)
	}
	return entries, nil
}

func tomlEntries(key string, before []byte) (map[string]any, error) {
	before = bytes.TrimPrefix(before, []byte{0xef, 0xbb, 0xbf})
	if len(bytes.TrimSpace(before)) == 0 {
		return map[string]any{}, nil
	}
	var document map[string]any
	if err := toml.Unmarshal(before, &document); err != nil {
		return nil, err
	}
	entries, _ := document[key].(map[string]any)
	if entries == nil {
		return map[string]any{}, nil
	}
	return entries, nil
}

func cloneAnyMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

// planSharedSkillsFiltered is the selective form of the shared-skill migration.
// The unfiltered path stays in planSharedSkills so a zero Options value keeps
// today's behavior. Shared copies are not a harness destination, so a harness
// limit leaves them owned and on disk.
func (p *Plan) planSharedSkillsFiltered(c *config.Config, old manifest) error {
	paths := map[string]bool{}
	for path := range old.Skills {
		if IsSharedSkillPath(p.base, path) {
			paths[path] = true
		}
	}
	if p.adoption != nil {
		for path := range p.adoption.skills {
			if legacySkillPath(p.base, path) {
				paths[path] = true
			}
		}
	}
	ordered := make([]string, 0, len(paths))
	for path := range paths {
		ordered = append(ordered, path)
	}
	sort.Strings(ordered)
	for _, path := range ordered {
		previous := old.Skills[path]
		if p.keepSharedSkill(previous, path) {
			if previous.Source != "" || previous.Fingerprint != "" || previous.SourceHash != "" || previous.Mode != "" {
				p.state.Skills[path] = previous
			}
			continue
		}
		if err := ensureNoSymlinkParents(p.base, filepath.Dir(path)); err != nil {
			return err
		}
		if previous.Fingerprint != "" {
			if err := p.planSkill(path, config.Skill{}, false, "", previous); err != nil {
				return err
			}
		} else if err := p.planImportedSkillRemoval(path, c); err != nil {
			return err
		}
		p.Changes[len(p.Changes)-1].Action = "remove shared skill"
		p.migratesSharedSkills = true
	}
	return nil
}

func (p *Plan) keepSharedSkill(previous skillRecord, path string) bool {
	if p.blockManagedRemoval() {
		return true
	}
	if p.selection.harness != "" {
		return true
	}
	if p.selection.skill == "" && p.selection.plugin == "" {
		return false
	}
	return !p.selection.matchesOwnedSkill(previous.Source, path)
}
