package duplicates

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"agentcfg/internal/config"

	"gopkg.in/yaml.v3"
)

type skillDir struct {
	Leaf      string
	Manifest  string
	Path      string
	Plugin    string
	Canonical bool
}

func skillSection(ctx context.Context, cfg *config.Config) (string, error) {
	skills, err := discoverSkills(ctx, cfg)
	if err != nil {
		return "", err
	}
	pairs := relatedPairs(skills)
	var b strings.Builder
	b.WriteString("skills:\n")
	if len(pairs) == 0 {
		b.WriteString("  no duplicates\n")
		return b.String(), nil
	}
	trees := map[string]treeResult{}
	for i, pair := range pairs {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if i > 0 {
			b.WriteByte('\n')
		}
		writeSkillPair(&b, cfg.Root, pair, trees)
	}
	return b.String(), nil
}

type skillPair struct {
	A skillDir
	B skillDir
}

func relatedPairs(skills []skillDir) []skillPair {
	sort.Slice(skills, func(i, j int) bool {
		if skills[i].Path == skills[j].Path {
			return skills[i].Leaf < skills[j].Leaf
		}
		return skills[i].Path < skills[j].Path
	})
	var pairs []skillPair
	for i := range skills {
		for j := i + 1; j < len(skills); j++ {
			if samePath(skills[i].Path, skills[j].Path) {
				continue
			}
			if !relatedSkill(skills[i], skills[j]) {
				continue
			}
			pairs = append(pairs, skillPair{A: skills[i], B: skills[j]})
		}
	}
	return pairs
}

func relatedSkill(a, b skillDir) bool {
	if a.Leaf != "" && a.Leaf == b.Leaf {
		return true
	}
	return a.Manifest != "" && a.Manifest == b.Manifest
}

func writeSkillPair(b *strings.Builder, root string, pair skillPair, trees map[string]treeResult) {
	fmt.Fprintf(b, "skill %s\n", pairTitle(pair))
	fmt.Fprintf(b, "  path: %s\n", pair.A.Path)
	fmt.Fprintf(b, "  path: %s\n", pair.B.Path)
	if resolved, ok := sharedSource(pair.A.Path, pair.B.Path); ok {
		fmt.Fprintf(b, "  recommendation: these paths already share one source (resolved %s)\n", resolved)
		return
	}
	left := cachedTree(trees, pair.A.Path)
	right := cachedTree(trees, pair.B.Path)
	identical := left.err == nil && right.err == nil && sameTree(left.files, right.files)
	if identical {
		b.WriteString("  recommendation: keep a single source; the file trees are byte-identical\n")
	}
	if recommendMigrate(root, pair.A, pair.B) {
		plugin := pluginSide(root, pair)
		if plugin.Plugin != "" {
			fmt.Fprintf(b, "  recommendation: migrate to the plugin copy under .agentcfg/plugins (plugin %s)\n", plugin.Plugin)
		} else {
			b.WriteString("  recommendation: migrate to the plugin copy under .agentcfg/plugins\n")
		}
	}
	if identical {
		return
	}
	if left.err != nil || right.err != nil {
		fmt.Fprintf(b, "  recommendation: could not compare file trees: %s / %s\n", errText(left.err), errText(right.err))
	}
	aFile, aErr := os.ReadFile(filepath.Join(pair.A.Path, "SKILL.md"))
	bFile, bErr := os.ReadFile(filepath.Join(pair.B.Path, "SKILL.md"))
	if aErr != nil || bErr != nil {
		fmt.Fprintf(b, "  recommendation: could not read SKILL.md: %s / %s\n", errText(aErr), errText(bErr))
		return
	}
	if bytes.Equal(aFile, bFile) {
		if left.err == nil && right.err == nil {
			b.WriteString("  recommendation: SKILL.md matches; other files in the skill directories differ\n")
			for _, rel := range changedFiles(left.files, right.files) {
				fmt.Fprintf(b, "  other file: %s\n", rel)
			}
		}
		return
	}
	b.WriteString("  recommendation: SKILL.md content differs\n")
	b.WriteString("  SKILL.md differs:\n")
	diff := unifiedDiff(filepath.Join(pair.A.Path, "SKILL.md"), filepath.Join(pair.B.Path, "SKILL.md"), aFile, bFile, maxDiffLines)
	for _, line := range strings.Split(diff, "\n") {
		fmt.Fprintf(b, "  %s\n", line)
	}
	if left.err == nil && right.err == nil {
		for _, rel := range withoutSkill(changedFiles(left.files, right.files)) {
			fmt.Fprintf(b, "  other file: %s\n", rel)
		}
	}
}

func pluginSide(root string, pair skillPair) skillDir {
	if under(root, filepath.Join(".agentcfg", "plugins"), pair.A.Path) {
		return pair.A
	}
	return pair.B
}

func pairTitle(pair skillPair) string {
	if pair.A.Manifest != "" && pair.A.Manifest == pair.B.Manifest {
		return pair.A.Manifest
	}
	if pair.A.Leaf != "" && pair.A.Leaf == pair.B.Leaf {
		return pair.A.Leaf
	}
	if pair.A.Manifest != "" {
		return pair.A.Manifest
	}
	return pair.A.Leaf
}

func recommendMigrate(root string, a, b skillDir) bool {
	if a.Leaf == "" || a.Leaf != b.Leaf {
		return false
	}
	aPlugin := under(root, filepath.Join(".agentcfg", "plugins"), a.Path)
	bPlugin := under(root, filepath.Join(".agentcfg", "plugins"), b.Path)
	aCanon := under(root, filepath.Join(".agentcfg", "skills"), a.Path) && !aPlugin
	bCanon := under(root, filepath.Join(".agentcfg", "skills"), b.Path) && !bPlugin
	return (aCanon && bPlugin) || (bCanon && aPlugin)
}

func errText(err error) string {
	if err == nil {
		return "ok"
	}
	return err.Error()
}

type treeResult struct {
	files map[string]string
	err   error
}

func cachedTree(cache map[string]treeResult, path string) treeResult {
	if result, ok := cache[path]; ok {
		return result
	}
	files, err := treeFiles(path)
	result := treeResult{files: files, err: err}
	cache[path] = result
	return result
}

func treeFiles(path string) (map[string]string, error) {
	root := path
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		root = resolved
	}
	files := map[string]string{}
	err := filepath.WalkDir(root, func(current string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if len(files) > 10000 {
			return fmt.Errorf("skill tree exceeds entry limit")
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, current)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(current)
			if err != nil {
				return err
			}
			files[rel] = "link:" + target
			return nil
		}
		if entry.IsDir() {
			files[rel] = "dir"
			return nil
		}
		if !info.Mode().IsRegular() {
			files[rel] = "other"
			return nil
		}
		sum, err := hashFile(current)
		if err != nil {
			return err
		}
		files[rel] = sum
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

func hashFile(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	digest := sha256.New()
	if _, err = io.Copy(digest, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func sameTree(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if b[key] != value {
			return false
		}
	}
	return true
}

func changedFiles(a, b map[string]string) []string {
	seen := map[string]struct{}{}
	for key, value := range a {
		if b[key] != value {
			seen[key] = struct{}{}
		}
	}
	for key, value := range b {
		if a[key] != value {
			seen[key] = struct{}{}
		}
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) > 20 {
		names = append(names[:20], "... "+fmt.Sprint(len(names)-20)+" more")
	}
	return names
}

func withoutSkill(names []string) []string {
	var out []string
	for _, name := range names {
		if name == "SKILL.md" {
			continue
		}
		out = append(out, name)
	}
	return out
}

func discoverSkills(ctx context.Context, cfg *config.Config) ([]skillDir, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var skills []skillDir
	found, err := scanSkillParent(ctx, filepath.Join(cfg.Root, ".agentcfg", "skills"), "", true)
	if err != nil {
		return nil, err
	}
	skills = append(skills, found...)
	pluginsRoot := filepath.Join(cfg.Root, ".agentcfg", "plugins")
	entries, err := os.ReadDir(pluginsRoot)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		dir := filepath.Join(pluginsRoot, entry.Name())
		info, statErr := os.Stat(dir)
		if statErr != nil || !info.IsDir() {
			continue
		}
		found, err = scanSkillParent(ctx, filepath.Join(dir, "skills"), readPluginName(dir), false)
		if err != nil {
			return nil, err
		}
		skills = append(skills, found...)
	}
	for _, skill := range cfg.Skills {
		if skill.Path == "" || hasSkillPath(skills, skill.Path) {
			continue
		}
		plugins := under(cfg.Root, filepath.Join(".agentcfg", "plugins"), skill.Path)
		canon := under(cfg.Root, filepath.Join(".agentcfg", "skills"), skill.Path) && !plugins
		plugin := ""
		if plugins {
			plugin = pluginNameAt(cfg.Root, skill.Path)
		}
		skills = append(skills, skillDir{
			Leaf:      filepath.Base(skill.Path),
			Manifest:  manifestName(skill.Path),
			Path:      skill.Path,
			Plugin:    plugin,
			Canonical: canon,
		})
	}
	return skills, nil
}

func hasSkillPath(skills []skillDir, path string) bool {
	for _, skill := range skills {
		if samePath(skill.Path, path) {
			return true
		}
	}
	return false
}

func scanSkillParent(ctx context.Context, parent, plugin string, canonical bool) ([]skillDir, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(parent)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var skills []skillDir
	for _, entry := range entries {
		path := filepath.Join(parent, entry.Name())
		if !isSkillDir(path) {
			continue
		}
		skills = append(skills, skillDir{
			Leaf:      entry.Name(),
			Manifest:  manifestName(path),
			Path:      path,
			Plugin:    plugin,
			Canonical: canonical,
		})
	}
	return skills, nil
}

func isSkillDir(path string) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	if info.Mode()&os.ModeSymlink != 0 {
		followed, err := os.Stat(path)
		if err != nil || !followed.IsDir() {
			return false
		}
	} else if !info.IsDir() {
		return false
	}
	skill, err := os.Stat(filepath.Join(path, "SKILL.md"))
	return err == nil && skill.Mode().IsRegular()
}

func manifestName(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if err != nil {
		return ""
	}
	front, err := frontmatter(data)
	if err != nil {
		return ""
	}
	var document struct {
		Name string `yaml:"name"`
	}
	if yaml.Unmarshal(front, &document) != nil {
		return ""
	}
	return strings.TrimSpace(document.Name)
}

func frontmatter(data []byte) ([]byte, error) {
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) < 2 || strings.TrimSpace(lines[0]) != "---" {
		return nil, fmt.Errorf("missing frontmatter")
	}
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			return []byte(strings.Join(lines[1:i], "\n")), nil
		}
	}
	return nil, fmt.Errorf("unclosed frontmatter")
}

func pluginNameAt(root, skillPath string) string {
	plugins := filepath.Join(root, ".agentcfg", "plugins")
	rel, err := filepath.Rel(plugins, skillPath)
	if err != nil {
		return ""
	}
	folder := rel
	if i := strings.IndexAny(rel, `/\`); i >= 0 {
		folder = rel[:i]
	}
	if folder == "" || folder == "." || folder == ".." {
		return ""
	}
	return readPluginName(filepath.Join(plugins, folder))
}
