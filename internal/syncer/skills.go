package syncer

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"agentcfg/internal/config"
	"agentcfg/internal/fsstate"
	"agentcfg/internal/pathutil"
)

type skillRecord struct {
	Name        string `json:"name,omitempty"`
	Source      string `json:"source"`
	SourceHash  string `json:"sourceHash"`
	Fingerprint string `json:"fingerprint"`
	Mode        string `json:"mode"`
}

type skillChange struct {
	source, sourceHash, beforeHash, mode string
	remove                               bool
	adoptionHash                         string
	adoptionSource, nativeLinkTarget     string
	restoreLink                          bool
	sourceAlias                          string
}

func canonicalSkill(c *config.Config, name string) *config.Skill {
	for i := range c.Skills {
		if c.Skills[i].Name == name {
			return &c.Skills[i]
		}
	}
	return nil
}

func treeFingerprint(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if redirected(info) {
		target, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		kind := "link:"
		if info.Mode()&os.ModeSymlink == 0 {
			kind = "junction:"
		}
		return kind + filepath.Clean(target), nil
	}
	if !info.IsDir() {
		return "", fmt.Errorf("skill path is not a directory: %s", path)
	}
	hash := sha256.New()
	err = filepath.WalkDir(path, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(path, current)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if redirected(info) {
			return fmt.Errorf("skill tree contains a symlink; use a direct source directory without nested links: %s", current)
		}
		if !entry.IsDir() && !info.Mode().IsRegular() {
			return fmt.Errorf("unsupported special file in skill: %s", current)
		}
		_, _ = fmt.Fprintf(hash, "%s\x00%d\x00", filepath.ToSlash(rel), info.Mode())
		if entry.IsDir() {
			return nil
		}
		file, err := os.Open(current)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(hash, file)
		closeErr := file.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
	if err != nil {
		return "", err
	}
	return "tree:" + hex.EncodeToString(hash.Sum(nil)), nil
}

func (p *Plan) planSkills(t target, c *config.Config, selected bool, mode string, old manifest) error {
	if !p.selection.skills || !p.selection.allowsHarness(t.name) {
		if p.selection.skills {
			p.retainSkillsUnder(t.skills, old)
		}
		return nil
	}
	desired := map[string]config.Skill{}
	for _, skill := range c.Skills {
		if !p.selection.allowsSkill(skill.Name) {
			continue
		}
		destination := filepath.Join(t.skills, filepath.Base(skill.Path))
		if filepath.Clean(destination) == filepath.Clean(skill.Path) {
			if selected && !config.Allows(skill.Harnesses, t.name) {
				p.Warnings = append(p.Warnings, fmt.Sprintf("%s discovers canonical skill %s natively; harness filters cannot hide source files from a native scanner", t.name, skill.Name))
			}
			continue // Canonical source is already a native location. Never adopt it.
		}
		if !selected || !config.Allows(skill.Harnesses, t.name) {
			continue
		}
		if other, exists := desired[destination]; exists {
			return fmt.Errorf("skills %s and %s both install as %s; rename one at its source", other.Name, skill.Name, destination)
		}
		desired[destination] = skill
	}
	paths := map[string]bool{}
	for path := range desired {
		paths[path] = true
	}
	for path, previous := range old.Skills {
		if filepath.Dir(path) != t.skills {
			continue
		}
		if p.keepManagedSkill(previous) {
			if _, wanted := desired[path]; !wanted {
				p.state.Skills[path] = previous
				continue
			}
			if previous.Name != "" && previous.Name != desired[path].Name {
				return fmt.Errorf("skill %q already owns destination %s outside this selection", previous.Name, path)
			}
		}
		paths[path] = true
	}
	if p.adoption != nil {
		for path := range p.adoption.skills {
			if sameAdoptionPath(filepath.Dir(path), t.skills) {
				paths[path] = true
			}
		}
	}
	if len(paths) == 0 {
		return nil // No generated skill is needed or previously owned here.
	}
	if err := ensureNoSymlinkParents(p.base, t.skills); err != nil {
		return err
	}
	ordered := make([]string, 0, len(paths))
	for path := range paths {
		ordered = append(ordered, path)
	}
	sort.Strings(ordered)
	for _, destination := range ordered {
		if desired[destination].Path == "" && p.adoption != nil && p.adoption.skills[destination].CanonicalName != "" {
			if err := p.planImportedSkillRemoval(destination, c); err != nil {
				return err
			}
			continue
		}
		if err := p.planSkill(destination, desired[destination], desired[destination].Path != "", mode, old.Skills[destination]); err != nil {
			return err
		}
	}
	return nil
}

func (p *Plan) planImportedSkillRemoval(path string, c *config.Config) error {
	proof := p.adoption.skills[path]
	canonical := canonicalSkill(c, proof.CanonicalName)
	if canonical == nil {
		return fmt.Errorf("native skill has no confirmed canonical import: %s", path)
	}
	if err := p.planSkill(path, *canonical, true, "copy", skillRecord{}); err != nil {
		return err
	}
	delete(p.state.Skills, path)
	change := &p.Changes[len(p.Changes)-1]
	change.skill.remove = true
	change.Action = "remove imported skill"
	return nil
}

func (p *Plan) planSkill(destination string, skill config.Skill, wanted bool, mode string, previous skillRecord) error {
	var adoption SkillAdoption
	if p.adoption != nil {
		adoption = p.adoption.skills[destination]
	}
	fingerprint := treeFingerprint
	if adoption.CanonicalName != "" {
		fingerprint = adoptionEntryFingerprint
	}
	current, err := fingerprint(destination)
	exists := err == nil
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if previous.Fingerprint != "" && (!exists || current != previous.Fingerprint) {
		return fmt.Errorf("managed skill was modified or removed manually: %s", destination)
	}
	if !wanted {
		p.Changes = append(p.Changes, Change{Path: destination, Action: "remove managed skill", exists: exists,
			skill: &skillChange{beforeHash: current, remove: true}})
		return nil
	}
	if exists && previous.Fingerprint == "" && adoption.CanonicalName == "" {
		return fmt.Errorf("skill destination exists and is not owned by agentcfg: %s", destination)
	}
	source, err := pathutil.Resolve(skill.Path)
	if err != nil {
		return err
	}
	if previous.Name == "" && previous.Source != "" && p.keepManagedSkill(previous) && !sameAdoptionPath(source, previous.Source) {
		return fmt.Errorf("cannot verify the selected skill owns %s; run a full sync first", destination)
	}
	rel, err := filepath.Rel(source, destination)
	if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("refusing to copy a skill into itself: %s", destination)
	}
	sourceFingerprint := sourceTreeFingerprint
	sourceHash, err := sourceFingerprint(source)
	if err != nil {
		return err
	}
	var nativeSource, linkTarget string
	if adoption.CanonicalName != "" {
		if !exists || adoption.CanonicalName != skill.Name {
			return fmt.Errorf("scanner-approved skill destination no longer matches %q: %s", skill.Name, destination)
		}
		var nativeErr error
		nativeSource, linkTarget, nativeErr = p.adoptedSkillSource(destination, adoption.Source)
		if nativeErr != nil {
			return nativeErr
		}
		nativeHash, nativeErr := SkillTreeSHA256(nativeSource)
		canonicalHash, sourceErr := SkillTreeSHA256(source)
		if nativeErr != nil {
			return nativeErr
		}
		if sourceErr != nil {
			return sourceErr
		}
		if !strings.EqualFold(nativeHash, adoption.TreeSHA256) || nativeHash != canonicalHash {
			return fmt.Errorf("skill adoption requires the scanned native tree and canonical source to be byte-identical: %s", destination)
		}
		adoption.TreeSHA256 = nativeHash
		p.Warnings = append(p.Warnings, fmt.Sprintf("explicitly adopt existing native skill %q for %s (%s)", skill.Name, adoption.Harness, destination))
	}
	record := skillRecord{Name: skill.Name, Source: source, SourceHash: sourceHash, Mode: mode}
	p.state.Skills[destination] = record
	compatibleMode := mode == "auto" || mode == previous.Mode
	if adoption.CanonicalName == "" && exists && compatibleMode && previous.Source == source && (previous.Mode == "symlink" || previous.SourceHash == sourceHash) {
		previous.Name, previous.SourceHash = skill.Name, sourceHash
		p.state.Skills[destination] = previous
		return nil
	}
	action := "sync skill (" + mode + ")"
	if adoption.CanonicalName != "" {
		action = "adopt existing skill (" + mode + ")"
	}
	p.Changes = append(p.Changes, Change{Path: destination, Action: action, exists: exists, adopted: adoption.CanonicalName != "",
		skill: &skillChange{source: source, sourceHash: sourceHash, beforeHash: current, mode: mode, adoptionHash: adoption.TreeSHA256,
			adoptionSource: nativeSource, nativeLinkTarget: linkTarget, sourceAlias: skill.Path}})
	return nil
}

func sourceTreeFingerprint(path string) (string, error) {
	snapshot, err := fsstate.Capture(path, fsstate.Options{FollowLinks: true})
	if err != nil {
		return "", err
	}
	return snapshot.State, nil
}

func copySkill(source, destination string) error {
	if err := os.MkdirAll(filepath.Dir(destination), 0700); err != nil {
		return err
	}
	_, err := fsstate.Copy(source, destination, fsstate.Options{FollowLinks: true})
	return err
}
