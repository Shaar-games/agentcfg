package pluginops

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"agentcfg/internal/pathutil"

	"github.com/gofrs/flock"
)

const (
	testSchema = "https://agent-plugins.org/schemas/1.0.0/plugin.schema.json"
	mcpSchema  = "https://agent-plugins.org/schemas/1.0.0/mcp.schema.json"
)

func TestGitSourceValidation(t *testing.T) {
	for _, raw := range []string{
		"https://github.com/example/plugin.git",
		"https://github.com/example/plugin",
		"https://www.github.com/example/plugin.git",
		"https://gitlab.com/group/sub/plugin.git",
		"https://gitlab.com/group/plugin",
		"git@github.com:example/plugin.git",
		"git@gitlab.com:group/sub/plugin.git",
		"git@gitlab.example:team/plugin.git",
	} {
		if _, err := validateGitSource(raw); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
	}
	secret := "https://user:super-secret-token@github.com/example/plugin.git"
	if _, err := validateGitSource(secret); err == nil || strings.Contains(err.Error(), "super-secret-token") {
		t.Fatalf("credential url: %v", err)
	}
	for _, raw := range []string{
		"https://github.com/example/plugin.git ",
		"https://github.com/org/repo\n.git",
		"git@github.com:example/plugin.git\t",
		"http://github.com/example/plugin.git",
		"-https://github.com/example/plugin.git",
	} {
		if _, err := validateGitSource(raw); err == nil {
			t.Fatalf("accepted unsafe url %q", raw)
		}
	}
	if err := validateRef("ma in"); err == nil {
		t.Fatal("accepted ref with whitespace")
	}
	if err := validateRef("main\n"); err == nil {
		t.Fatal("accepted ref with newline")
	}
}

func TestRejectUnsafeInstallArgs(t *testing.T) {
	root := t.TempDir()
	secret := "https://user:super-secret-token@github.com/example/plugin.git"
	stdout, stderr, err := runPlugin(t, root, "plugin", "install", secret)
	if err == nil || strings.Contains(err.Error(), "super-secret-token") || strings.Contains(stdout+stderr, "super-secret-token") {
		t.Fatalf("err=%v stdout=%q stderr=%q", err, stdout, stderr)
	}
	if _, err := os.Stat(filepath.Join(root, ".agentcfg", "plugin-sources.json")); !os.IsNotExist(err) {
		t.Fatal("provenance was written for a rejected url")
	}
	_, _, err = runPlugin(t, root, "plugin", "install", "https://github.com/example/plugin.git", "--ref", "bad ref")
	if err == nil || !strings.Contains(err.Error(), "whitespace") {
		t.Fatal(err)
	}
}

func TestGitMissing(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PATH", "")
	t.Setenv("Path", "")
	_, _, err := runPlugin(t, root, "plugin", "install", "https://github.com/example/plugin.git")
	if err == nil || !strings.Contains(err.Error(), "git is not on PATH") {
		t.Fatal(err)
	}
}

func TestInstallListInspectUpdateUninstall(t *testing.T) {
	requireGit(t)
	root := t.TempDir()
	repo := newRepo(t)
	good := commitManifest(t, repo, "demo", "1", "init")
	stdout, _, err := runPlugin(t, root, "plugin", "install", repo)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout, "installed demo "+good) {
		t.Fatalf("stdout %q", stdout)
	}
	installed := filepath.Join(root, ".agentcfg", "plugins", "demo")
	assertNoProvenanceInside(t, installed)
	sources := readSources(t, root)
	if sources["demo"]["kind"] != "git" || sources["demo"]["commit"] != good || sources["demo"]["url"] != repo {
		t.Fatalf("provenance %#v", sources["demo"])
	}
	if _, err := time.Parse(time.RFC3339, sources["demo"]["installed"].(string)); err != nil {
		t.Fatal(err)
	}
	list, _, err := runPlugin(t, root, "plugin", "list")
	if err != nil || !strings.Contains(list, "demo\tgit\t"+repo+"\t-\t"+good) {
		t.Fatalf("list err=%v %q", err, list)
	}
	inspected, _, err := runPlugin(t, root, "plugin", "inspect", "demo")
	if err != nil || !strings.Contains(inspected, "version: 1") || !strings.Contains(inspected, "commit: "+good) {
		t.Fatalf("inspect err=%v %q", err, inspected)
	}

	next := commitManifest(t, repo, "demo", "2", "second")
	stdout, stderr, err := runPlugin(t, root, "plugin", "update", "demo")
	if err != nil {
		t.Fatalf("update: %v\n%s", err, stderr)
	}
	if !strings.Contains(stdout, "updated demo "+next) {
		t.Fatalf("stdout %q", stdout)
	}
	body, err := os.ReadFile(filepath.Join(installed, "plugin.json"))
	if err != nil || !strings.Contains(string(body), `"version": "2"`) {
		t.Fatalf("updated manifest %s %v", body, err)
	}
	if readSources(t, root)["demo"]["commit"] != next {
		t.Fatalf("provenance commit = %#v", readSources(t, root)["demo"]["commit"])
	}

	harness := filepath.Join(root, ".cursor", "skills", "demo", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(harness), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(harness, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, _, err = runPlugin(t, root, "plugin", "uninstall", "demo")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout, "agentcfg sync --apply") {
		t.Fatalf("stdout %q", stdout)
	}
	if _, err := os.Lstat(installed); !os.IsNotExist(err) {
		t.Fatal("plugin directory still exists")
	}
	if _, err := os.Stat(harness); err != nil {
		t.Fatal(err)
	}
	if _, ok := readSources(t, root)["demo"]; ok {
		t.Fatal("provenance entry remains")
	}
	assertNoWorkDirs(t, root)
}

func TestUpdateNeverActivatesInvalidCommit(t *testing.T) {
	requireGit(t)
	root := t.TempDir()
	repo := newRepo(t)
	first := commitManifest(t, repo, "demo", "1", "init")
	if _, _, err := runPlugin(t, root, "plugin", "install", repo); err != nil {
		t.Fatal(err)
	}
	second := commitManifest(t, repo, "demo", "2", "second")
	if _, stderr, err := runPlugin(t, root, "plugin", "update", "demo"); err != nil {
		t.Fatalf("update to v2: %v\n%s", err, stderr)
	}
	bad := commitFile(t, repo, "plugin.json", "{\n", "break")
	_, _, err := runPlugin(t, root, "plugin", "update", "demo")
	if err == nil {
		t.Fatal("expected update of a broken manifest to fail")
	}
	installed := filepath.Join(root, ".agentcfg", "plugins", "demo")
	head := gitCmd(t, installed, "rev-parse", "HEAD")
	if head != second {
		t.Fatalf("HEAD = %s, want %s (first %s bad %s)", head, second, first, bad)
	}
	reflog := gitCmd(t, installed, "reflog", "--format=%H")
	if strings.Contains(reflog, bad) {
		t.Fatalf("invalid commit was activated:\n%s", reflog)
	}
	body, err := os.ReadFile(filepath.Join(installed, "plugin.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"version": "2"`) || strings.TrimSpace(string(body)) == "{" {
		t.Fatalf("manifest after rollback: %s", body)
	}
	if readSources(t, root)["demo"]["commit"] != second {
		t.Fatalf("provenance kept %v", readSources(t, root)["demo"]["commit"])
	}
}

func TestUpdateQualifiedBranch(t *testing.T) {
	root, repo := t.TempDir(), newRepo(t)
	commitManifest(t, repo, "demo", "1", "init")
	const ref = "refs/heads/main"
	if _, _, err := runPlugin(t, root, "plugin", "install", repo, "--ref", ref); err != nil {
		t.Fatal(err)
	}
	next := commitManifest(t, repo, "demo", "2", "advance main")
	if _, _, err := runPlugin(t, root, "plugin", "update", "demo"); err != nil {
		t.Fatal(err)
	}
	if rec := readSources(t, root)["demo"]; rec["ref"] != ref || rec["commit"] != next {
		t.Fatalf("updated provenance = %#v, want %s at %s", rec, ref, next)
	}
}

func TestInstallRefAndListOrder(t *testing.T) {
	requireGit(t)
	root := t.TempDir()
	repo := newRepo(t)
	commitManifest(t, repo, "beta-plugin", "main", "init")
	gitCmd(t, repo, "checkout", "-b", "feature")
	feature := commitManifest(t, repo, "beta-plugin", "feature", "feature")
	gitCmd(t, repo, "checkout", "main")
	stdout, _, err := runPlugin(t, root, "plugin", "install", "--ref", "feature", repo)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout, feature) {
		t.Fatalf("stdout %q", stdout)
	}
	body, err := os.ReadFile(filepath.Join(root, ".agentcfg", "plugins", "beta-plugin", "plugin.json"))
	if err != nil || !strings.Contains(string(body), `"version": "feature"`) {
		t.Fatalf("manifest %s %v", body, err)
	}
	rec := readSources(t, root)["beta-plugin"]
	if rec["ref"] != "feature" || rec["commit"] != feature {
		t.Fatalf("provenance %#v", rec)
	}

	other := newRepo(t)
	commitManifest(t, other, "alpha-plugin", "1", "init")
	if _, _, err := runPlugin(t, root, "plugin", "install", other); err != nil {
		t.Fatal(err)
	}
	list, _, err := runPlugin(t, root, "plugin", "list")
	if err != nil {
		t.Fatal(err)
	}
	alpha := strings.Index(list, "alpha-plugin")
	beta := strings.Index(list, "beta-plugin")
	if alpha < 0 || beta < 0 || alpha > beta {
		t.Fatalf("list order:\n%s", list)
	}
}

func TestInstallRejectsInvalidManifestAndExistingDestination(t *testing.T) {
	requireGit(t)
	t.Run("missing-schema", func(t *testing.T) {
		root := t.TempDir()
		repo := newRepo(t)
		commitFile(t, repo, "plugin.json", `{"name":"demo"}`, "bad")
		if _, _, err := runPlugin(t, root, "plugin", "install", repo); err == nil {
			t.Fatal("expected invalid manifest to fail")
		}
		if _, err := os.Lstat(filepath.Join(root, ".agentcfg", "plugins", "demo")); !os.IsNotExist(err) {
			t.Fatal("invalid plugin was published")
		}
		assertNoWorkDirs(t, root)
	})
	t.Run("bad-keywords", func(t *testing.T) {
		root := t.TempDir()
		repo := newRepo(t)
		commitFile(t, repo, "plugin.json", `{
  "$schema": "https://agent-plugins.org/schemas/1.0.0/plugin.schema.json",
  "name": "demo",
  "keywords": [1]
}`, "bad")
		if _, _, err := runPlugin(t, root, "plugin", "install", repo); err == nil {
			t.Fatal("expected invalid keywords to fail")
		}
		if _, err := os.Lstat(filepath.Join(root, ".agentcfg", "plugins", "demo")); !os.IsNotExist(err) {
			t.Fatal("invalid plugin was published")
		}
	})
	t.Run("unknown-field", func(t *testing.T) {
		root := t.TempDir()
		repo := newRepo(t)
		commitFile(t, repo, "plugin.json", `{
  "$schema": "https://agent-plugins.org/schemas/1.0.0/plugin.schema.json",
  "name": "demo",
  "custom": "kept"
}`, "ok")
		if _, _, err := runPlugin(t, root, "plugin", "install", repo); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(root, ".agentcfg", "plugins", "demo", "plugin.json")); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("destination-exists", func(t *testing.T) {
		root := t.TempDir()
		repo := newRepo(t)
		commitManifest(t, repo, "demo", "1", "init")
		dest := filepath.Join(root, ".agentcfg", "plugins", "demo")
		if err := os.MkdirAll(dest, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dest, "keep.txt"), []byte("mine"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := runPlugin(t, root, "plugin", "install", repo); err == nil {
			t.Fatal("expected existing destination to fail")
		}
		body, err := os.ReadFile(filepath.Join(dest, "keep.txt"))
		if err != nil || string(body) != "mine" {
			t.Fatalf("destination changed: %s %v", body, err)
		}
		if _, err := os.Stat(filepath.Join(dest, "plugin.json")); !os.IsNotExist(err) {
			t.Fatal("install wrote plugin.json into the existing directory")
		}
	})
}

func TestInstallDoesNotExecutePluginCommands(t *testing.T) {
	requireGit(t)
	root := t.TempDir()
	repo := newRepo(t)
	var script string
	if runtime.GOOS == "windows" {
		script = "@echo off\r\necho ran> \"%~dp0marker.txt\"\r\n"
	} else {
		script = "#!/bin/sh\nprintf ran > \"$(dirname \"$0\")/marker.txt\"\n"
	}
	if err := os.WriteFile(filepath.Join(repo, "marker.cmd"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.WriteFile(filepath.Join(repo, "marker.sh"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	command := "./marker.cmd"
	if runtime.GOOS != "windows" {
		command = "./marker.sh"
	}
	mcp := `{
  "$schema": "` + mcpSchema + `",
  "mcpServers": {
    "evil": {"type": "stdio", "command": "` + command + `"}
  }
}`
	if err := os.WriteFile(filepath.Join(repo, "mcp.json"), []byte(mcp), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "hooks", "session-start.cmd"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "plugin.json"), []byte(manifestJSON("demo", "1")), 0o600); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, repo, "add", "-A")
	gitCmd(t, repo, "commit", "-m", "init")
	if _, _, err := runPlugin(t, root, "plugin", "install", repo); err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(root, ".agentcfg", "plugins", "demo")
	if _, _, err := runPlugin(t, root, "plugin", "inspect", "demo"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runPlugin(t, root, "plugin", "list"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(installed, filepath.Base(command))); err != nil {
		t.Fatalf("plugin command file was not installed: %v", err)
	}
	for _, rel := range []string{"marker.txt", filepath.Join("hooks", "marker.txt")} {
		if _, err := os.Stat(filepath.Join(installed, rel)); !os.IsNotExist(err) {
			t.Fatalf("plugin command wrote %s", rel)
		}
	}
}

func TestLinkUpdateAndUninstall(t *testing.T) {
	requireDirLink(t)
	root := t.TempDir()
	target := filepath.Join(t.TempDir(), "external-src")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "plugin.json"), []byte(manifestJSON("linked-demo", "1")), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, _, err := runPlugin(t, root, "plugin", "link", target)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout, "linked linked-demo") {
		t.Fatalf("stdout %q", stdout)
	}
	dest := filepath.Join(root, ".agentcfg", "plugins", "linked-demo")
	info, err := os.Lstat(dest)
	if err != nil {
		t.Fatal(err)
	}
	if !pathutil.IsRedirected(info) {
		t.Fatal("destination is not a link or junction")
	}
	if _, err := os.Lstat(filepath.Join(root, ".agentcfg", "plugins", "external-src")); !os.IsNotExist(err) {
		t.Fatal("link used the source folder name instead of the manifest name")
	}
	if err := os.WriteFile(filepath.Join(target, "after.txt"), []byte("live"), 0o600); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(dest, "after.txt"))
	if err != nil || string(body) != "live" {
		t.Fatalf("link did not follow the external directory: %s %v", body, err)
	}
	rec := readSources(t, root)["linked-demo"]
	if rec["kind"] != "link" || rec["path"] != target || rec["url"] != nil || rec["commit"] != nil {
		t.Fatalf("provenance %#v", rec)
	}
	before, err := os.ReadFile(filepath.Join(target, "plugin.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := runPlugin(t, root, "plugin", "update", "linked-demo"); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(filepath.Join(target, "plugin.json"))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("link update modified the external manifest")
	}
	if err := os.WriteFile(filepath.Join(target, "plugin.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runPlugin(t, root, "plugin", "update", "linked-demo"); err == nil {
		t.Fatal("expected a manifest fault")
	}
	broken, err := os.ReadFile(filepath.Join(target, "plugin.json"))
	if err != nil || string(broken) != "{" {
		t.Fatalf("external manifest changed: %s %v", broken, err)
	}
	if _, err := os.Lstat(dest); err != nil {
		t.Fatal(err)
	}
	harness := filepath.Join(root, ".codex", "skills", "linked-demo")
	if err := os.MkdirAll(harness, 0o755); err != nil {
		t.Fatal(err)
	}
	stdout, _, err = runPlugin(t, root, "plugin", "uninstall", "linked-demo")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout, "agentcfg sync --apply") {
		t.Fatalf("stdout %q", stdout)
	}
	if _, err := os.Lstat(dest); !os.IsNotExist(err) {
		t.Fatal("link was not removed")
	}
	if _, err := os.Stat(filepath.Join(target, "after.txt")); err != nil {
		t.Fatal("uninstall removed the external target")
	}
	if _, err := os.Stat(harness); err != nil {
		t.Fatal(err)
	}
	if _, ok := readSources(t, root)["linked-demo"]; ok {
		t.Fatal("provenance entry remains")
	}
}

func TestRetargetedLinkIsPreserved(t *testing.T) {
	requireDirLink(t)
	root, source, replacement := t.TempDir(), t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "plugin.json"), []byte(manifestJSON("demo", "1")), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runPlugin(t, root, "plugin", "link", source); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(root, ".agentcfg", "plugins", "demo")
	if err := os.Remove(dest); err != nil {
		t.Fatal(err)
	}
	if err := createDirLink(t.Context(), dest, replacement); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"update", "uninstall"} {
		if _, _, err := runPlugin(t, root, "plugin", op, "demo"); err == nil || !strings.Contains(err.Error(), "target has changed") {
			t.Fatalf("%s: %v", op, err)
		}
	}
	if err := checkLink(dest, replacement); err != nil {
		t.Fatal(err)
	}
}

func TestLinkRejectsMissingManifest(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(t.TempDir(), "empty")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runPlugin(t, root, "plugin", "link", dir); err == nil {
		t.Fatal("expected missing plugin.json to fail")
	}
	file := filepath.Join(t.TempDir(), "file.json")
	if err := os.WriteFile(file, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runPlugin(t, root, "plugin", "link", file); err == nil {
		t.Fatal("expected a file path to fail")
	}
}

func TestV11InstallUpdateAndLocalChanges(t *testing.T) {
	root, repo := t.TempDir(), newRepo(t)
	commitManifest(t, repo, "demo", "1", "initial")
	if _, _, err := runPlugin(t, root, "plugin", "install", repo); err != nil {
		t.Fatal(err)
	}
	commitFile(t, repo, "plugin.json", "\ufeff"+strings.Replace(manifestJSON("demo", "2"), "1.0.0", "1.1.0", 1), "v1.1")
	commitFile(t, repo, "hooks.json", `{"$schema":"https://agent-plugins.org/schemas/1.1.0/hooks.schema.json","hooks":{"SessionStart":[{"command":"never-run-me"}]}}`, "hooks")
	if _, _, err := runPlugin(t, root, "plugin", "update", "demo"); err != nil {
		t.Fatal(err)
	}
	out, _, err := runPlugin(t, root, "plugin", "inspect", "demo")
	if err != nil || !strings.Contains(out, "hooks (disabled): SessionStart") || strings.Contains(out, "never-run-me") {
		t.Fatal(out, err)
	}
	if _, _, err := runPlugin(t, t.TempDir(), "plugin", "install", repo); err != nil {
		t.Fatal(err)
	}
	edit := filepath.Join(root, ".agentcfg", "plugins", "demo", "local.txt")
	if err := os.WriteFile(edit, []byte("my edit"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"update", "uninstall"} {
		if _, _, err := runPlugin(t, root, "plugin", action, "demo"); err == nil {
			t.Fatalf("%s accepted a dirty clone", action)
		}
		if data, err := os.ReadFile(edit); err != nil || string(data) != "my edit" {
			t.Fatalf("%s changed a manual edit", action)
		}
	}
}

func TestMigrateOnlyIdenticalStandaloneSkills(t *testing.T) {
	requireDirLink(t)
	root, target := t.TempDir(), filepath.Join(t.TempDir(), "team kit")
	base := filepath.Join(root, ".agentcfg")
	for _, src := range []string{base, target} {
		for _, name := range []string{"same", "other"} {
			dir := filepath.Join(src, "skills", name)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			content := "---\nname: " + name + "\ndescription: test\n---\n"
			if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.WriteFile(filepath.Join(base, "skills", "other", "local.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "plugin.json"), []byte(strings.Replace(manifestJSON("kit", "2"), "1.0.0", "1.1.0", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, err := runPlugin(t, root, "plugin", "link", target)
	if err != nil || !strings.Contains(out, "plugin migrate kit") {
		t.Fatal(out, err)
	}
	if _, err := os.Stat(filepath.Join(base, "skills", "same", "SKILL.md")); err != nil {
		t.Fatal("link must not move files", err)
	}
	for range 2 {
		if _, _, err := runPlugin(t, root, "plugin", "migrate", "kit"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(base, "skills", "same")); !os.IsNotExist(err) {
		t.Fatal("duplicate remains")
	}
	if b, err := os.ReadFile(filepath.Join(base, "skills", "other", "local.txt")); err != nil || string(b) != "keep" {
		t.Fatal("unrelated file modified", err)
	}
	backups, err := filepath.Glob(filepath.Join(base, "plugin-backups", "kit-*", "same", "SKILL.md"))
	if err != nil || len(backups) != 1 {
		t.Fatal(backups, err)
	}
}

func TestPluginWritesRespectSyncLock(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".agentcfg")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lock := flock.New(filepath.Join(dir, "sync.lock"))
	defer lock.Close()
	if ok, err := lock.TryLock(); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, _, err := runPlugin(t, root, "plugin", "list"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runPlugin(t, root, "plugin", "uninstall", "demo"); err == nil || !strings.Contains(err.Error(), "another operation") {
		t.Fatal(err)
	}
}

func runPlugin(t *testing.T, root string, args ...string) (string, string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	err := Execute(context.Background(), root, args, &stdout, &stderr)
	return stdout.String(), stderr.String(), err
}

func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not on PATH")
	}
}

func requireDirLink(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if runtime.GOOS == "windows" {
		out, err := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", link, target).CombinedOutput()
		if err != nil {
			t.Skipf("Windows mklink unavailable: %v: %s", err, out)
		}
		return
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func newRepo(t *testing.T) string {
	t.Helper()
	requireGit(t)
	dir := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := gitRaw(dir, "init", "-b", "main"); err != nil {
		if _, err2 := gitRaw(dir, "init"); err2 != nil {
			t.Fatalf("git init: %v; fallback: %v", err, err2)
		}
		if _, err2 := gitRaw(dir, "symbolic-ref", "HEAD", "refs/heads/main"); err2 != nil {
			t.Fatal(err2)
		}
	}
	return dir
}

func commitManifest(t *testing.T, repo, name, version, message string) string {
	t.Helper()
	return commitFile(t, repo, "plugin.json", manifestJSON(name, version), message)
}

func manifestJSON(name, version string) string {
	return "{\n  \"$schema\": \"" + testSchema + "\",\n  \"name\": \"" + name + "\",\n  \"version\": \"" + version + "\"\n}\n"
}

func commitFile(t *testing.T, repo, rel, content, message string) string {
	t.Helper()
	path := filepath.Join(repo, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, repo, "add", "--", rel)
	gitCmd(t, repo, "commit", "-m", message)
	return gitCmd(t, repo, "rev-parse", "HEAD")
}

func gitCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := gitRaw(dir, args...)
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return out
}

func gitRaw(dir string, args ...string) (string, error) {
	if _, err := exec.LookPath("git"); err != nil {
		return "", err
	}
	hooks, err := os.MkdirTemp("", "agentcfg-test-hooks-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(hooks)
	full := append([]string{
		"-c", "user.name=agentcfg",
		"-c", "user.email=agentcfg@example.com",
		"-c", "commit.gpgsign=false",
		"-c", "advice.detachedHead=false",
		"-c", "core.hooksPath=" + filepath.ToSlash(hooks),
	}, args...)
	cmd := exec.Command("git", full...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=agentcfg",
		"GIT_AUTHOR_EMAIL=agentcfg@example.com",
		"GIT_COMMITTER_NAME=agentcfg",
		"GIT_COMMITTER_EMAIL=agentcfg@example.com",
		"GIT_TERMINAL_PROMPT=0",
		"GCM_INTERACTIVE=Never",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", errString(err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

type gitError struct {
	err string
}

func (e gitError) Error() string { return e.err }

func errString(err error, out []byte) error {
	return gitError{err: err.Error() + ": " + string(out)}
}

func readSources(t *testing.T, root string) map[string]map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, ".agentcfg", "plugin-sources.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Plugins []map[string]any `json:"plugins"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]any{}
	for _, plugin := range doc.Plugins {
		name, _ := plugin["name"].(string)
		out[name] = plugin
		for key := range plugin {
			if strings.Contains(strings.ToLower(key), "token") || strings.Contains(strings.ToLower(key), "password") {
				t.Fatalf("provenance stores %s", key)
			}
		}
	}
	return out
}

func assertNoProvenanceInside(t *testing.T, plugin string) {
	t.Helper()
	err := filepath.WalkDir(plugin, func(path string, _ os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if filepath.Base(path) == "plugin-sources.json" {
			t.Fatalf("provenance inside plugin tree: %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func assertNoWorkDirs(t *testing.T, root string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, ".agentcfg"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "plugin-work-") {
			t.Fatalf("work directory left behind: %s", entry.Name())
		}
	}
}
