package syncer

import (
	"path/filepath"

	"agentcfg/internal/config"
)

// UserSkillPaths uses the same destinations as sync, including plugin skills
// whose qualified name differs from the name of the source directory.
func UserSkillPaths(home string, skill config.Skill) map[string]string {
	paths := map[string]string{}
	if !filepath.IsAbs(home) || !filepath.IsAbs(skill.Path) {
		return paths
	}
	for _, target := range registry(home, "user") {
		paths[target.name] = filepath.Join(target.skills, filepath.Base(skill.Path))
	}
	return paths
}
