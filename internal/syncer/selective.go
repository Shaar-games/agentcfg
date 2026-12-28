package syncer

import (
	"fmt"
	"path/filepath"
	"strings"
)

type selection struct {
	mcp, skills, instructions      bool
	plugin, skill, server, harness string
}

func parseSelection(opts Options) (selection, error) {
	s := selection{plugin: opts.Plugin, skill: opts.Skill, server: opts.Server, harness: opts.Harness}
	if len(opts.Only) == 0 {
		s.mcp, s.skills, s.instructions = true, true, true
	}
	for _, value := range opts.Only {
		switch value {
		case "mcp":
			s.mcp = true
		case "skills":
			s.skills = true
		case "instructions":
			s.instructions = true
		default:
			return selection{}, fmt.Errorf("unknown sync selection %q; expected mcp, skills, or instructions", value)
		}
	}
	if s.server != "" || s.skill != "" {
		s.mcp = s.mcp && s.server != ""
		s.skills = s.skills && s.skill != ""
		s.instructions = false
	}
	if s.plugin != "" {
		s.instructions = false
	}
	if !s.mcp && !s.skills && !s.instructions {
		return selection{}, fmt.Errorf("sync selection does not match any requested category")
	}
	return s, nil
}

func (s selection) allowsHarness(name string) bool {
	return s.harness == "" || s.harness == name
}

func (s selection) allowsServer(name, plugin string) bool {
	return (s.server == "" || s.server == name) && (s.plugin == "" || s.plugin == plugin)
}

func (s selection) allowsSkill(name string) bool {
	if s.plugin != "" {
		// Skill names cannot contain dots. Plugin names can.
		i := strings.LastIndexByte(name, '.')
		if i < 0 || name[:i] != s.plugin {
			return false
		}
		if name[i+1:] == s.skill {
			return true
		}
	}
	return s.skill == "" || s.skill == name
}

func (p *Plan) retainConfig(path string, old manifest) {
	if owned := old.Configs[path]; len(owned) > 0 {
		p.state.Configs[path] = owned
	}
	if plugins := old.ConfigPlugins[path]; len(plugins) > 0 {
		p.state.ConfigPlugins[path] = plugins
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
