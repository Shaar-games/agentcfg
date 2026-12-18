package pluginops

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"agentcfg/internal/pathutil"
)

func installGit(ctx context.Context, root string, args []string, stdout io.Writer) error {
	remote, ref, err := parseInstall(args)
	if err != nil {
		return err
	}
	if err := validateRef(ref); err != nil {
		return err
	}
	source, err := validateGitSource(remote)
	if err != nil {
		return err
	}
	if err := lookGit(); err != nil {
		return err
	}
	if _, err := loadProvenance(root); err != nil {
		return err
	}
	base := filepath.Join(root, ".agentcfg")
	if err := os.MkdirAll(base, 0o755); err != nil {
		return err
	}
	work, err := os.MkdirTemp(base, "plugin-work-")
	if err != nil {
		return err
	}
	defer removeWork(root, work)
	hooks := filepath.Join(work, "no-hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		return err
	}
	git := gitCLI{hooks: hooks}
	cloneDir := filepath.Join(work, "repo")
	if err := git.clone(ctx, source.Remote, cloneDir); err != nil {
		return err
	}
	if ref != "" {
		commit, err := git.resolveOrFetch(ctx, cloneDir, ref)
		if err != nil {
			return err
		}
		if err := git.checkout(ctx, cloneDir, commit); err != nil {
			return err
		}
	}
	folder := "candidate"
	if name, peekErr := peekPluginName(cloneDir); peekErr == nil {
		folder = name
		if err := ensureNew(root, name); err != nil {
			return err
		}
	}
	staged := filepath.Join(work, "stage", ".agentcfg", "plugins", folder)
	if err := moveDir(cloneDir, staged); err != nil {
		return err
	}
	// Place the clone where config.Load discovers plugins, and publish only
	// after that load accepts the manifest.
	if err := loadProblems(filepath.Join(work, "stage"), folder); err != nil {
		return err
	}
	commit, err := git.head(ctx, staged)
	if err != nil {
		return err
	}
	final, err := pluginDest(root, folder)
	if err != nil {
		return err
	}
	if err := moveDir(staged, final); err != nil {
		return err
	}
	rec := record{
		Name:      folder,
		Kind:      kindGit,
		URL:       source.Stored,
		Ref:       ref,
		Commit:    commit,
		Installed: installedNow(),
	}
	if err := upsertProvenance(root, rec); err != nil {
		_ = removeClone(final)
		return err
	}
	_, err = fmt.Fprintf(stdout, "installed %s %s\n", folder, commit)
	return err
}

func parseInstall(args []string) (remote, ref string, err error) {
	seenURL := false
	seenRef := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			return "", "", errors.New("unexpected argument \"--\"")
		case arg == "--ref":
			if seenRef {
				return "", "", errors.New("duplicate --ref")
			}
			if i+1 >= len(args) {
				return "", "", errors.New("--ref requires a value")
			}
			i++
			ref = args[i]
			seenRef = true
			if ref == "" || strings.HasPrefix(ref, "-") {
				return "", "", errors.New("--ref requires a value")
			}
		case strings.HasPrefix(arg, "-"):
			return "", "", fmt.Errorf("unknown flag %s", arg)
		default:
			if seenURL {
				return "", "", fmt.Errorf("unexpected argument %q", arg)
			}
			remote = arg
			seenURL = true
		}
	}
	if !seenURL || remote == "" {
		return "", "", errors.New("plugin install requires a git url")
	}
	return remote, ref, nil
}

func linkPlugin(ctx context.Context, root string, args []string, stdout io.Writer) error {
	if len(args) != 1 || args[0] == "" {
		return errors.New("plugin link requires a path")
	}
	if hasControl(args[0]) {
		return errors.New("link path contains control characters")
	}
	if _, err := loadProvenance(root); err != nil {
		return err
	}
	target, err := filepath.Abs(args[0])
	if err != nil {
		return err
	}
	target = filepath.Clean(target)
	info, err := os.Stat(target)
	if err != nil || !info.IsDir() {
		return errors.New("link path must be an existing directory")
	}
	manifestPath := filepath.Join(target, "plugin.json")
	manifestInfo, err := os.Stat(manifestPath)
	if err != nil || !manifestInfo.Mode().IsRegular() {
		return errors.New("link path must contain plugin.json")
	}
	name, err := peekPluginName(target)
	if err != nil {
		return err
	}
	if err := ensureNew(root, name); err != nil {
		return err
	}
	base := filepath.Join(root, ".agentcfg")
	if err := os.MkdirAll(base, 0o755); err != nil {
		return err
	}
	work, err := os.MkdirTemp(base, "plugin-work-")
	if err != nil {
		return err
	}
	defer removeWork(root, work)
	stageRoot := filepath.Join(work, "stage")
	stageLink := filepath.Join(stageRoot, ".agentcfg", "plugins", name)
	defer func() { _ = os.Remove(stageLink) }()
	if err := createDirLink(ctx, stageLink, target); err != nil {
		return err
	}
	if err := loadProblems(stageRoot, name); err != nil {
		return err
	}
	_ = os.Remove(stageLink)
	final, err := pluginDest(root, name)
	if err != nil {
		return err
	}
	if err := createDirLink(ctx, final, target); err != nil {
		return err
	}
	rec := record{
		Name:      name,
		Kind:      kindLink,
		Path:      target,
		Installed: installedNow(),
	}
	if err := upsertProvenance(root, rec); err != nil {
		_ = removeLink(final)
		return err
	}
	_, err = fmt.Fprintf(stdout, "linked %s\n", name)
	return err
}

func updatePlugin(ctx context.Context, root, name string, stdout, stderr io.Writer) error {
	doc, err := loadProvenance(root)
	if err != nil {
		return err
	}
	rec, ok := doc.find(name)
	if !ok {
		return fmt.Errorf("plugin %q is not installed", name)
	}
	dest, err := pluginDest(root, rec.Name)
	if err != nil {
		return err
	}
	info, err := os.Lstat(dest)
	if err != nil {
		return err
	}
	if rec.Kind == kindLink {
		if !pathutil.IsRedirected(info) {
			return fmt.Errorf("link install %s is not a link", name)
		}
		// The external directory is not modified. Load reports a manifest fault.
		if err := loadProblems(root, name); err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "updated %s\n", name)
		return err
	}
	if rec.Kind != kindGit {
		return fmt.Errorf("plugin %q has unknown kind %q", name, rec.Kind)
	}
	if pathutil.IsRedirected(info) {
		return fmt.Errorf("git install %s is a link; refusing to update", name)
	}
	if err := validateRef(rec.Ref); err != nil {
		return err
	}
	workParent := filepath.Join(root, ".agentcfg")
	if err := os.MkdirAll(workParent, 0o755); err != nil {
		return err
	}
	hooks, err := os.MkdirTemp(workParent, "plugin-work-")
	if err != nil {
		return err
	}
	defer removeWork(root, hooks)
	git := gitCLI{hooks: hooks}
	prev, err := git.head(ctx, dest)
	if err != nil {
		return err
	}
	if err := git.fetch(ctx, dest); err != nil {
		return err
	}
	var commit string
	if rec.Ref == "" {
		commit, err = git.remoteDefault(ctx, dest)
	} else {
		commit, err = git.resolveOrFetch(ctx, dest, rec.Ref)
	}
	if err != nil {
		return rollbackIfMoved(ctx, git, dest, prev, name, stderr, err)
	}
	if commit != prev {
		if err := git.checkout(ctx, dest, commit); err != nil {
			return rollbackIfMoved(ctx, git, dest, prev, name, stderr, err)
		}
	}
	if err := loadProblems(root, name); err != nil {
		return rollbackIfMoved(ctx, git, dest, prev, name, stderr, err)
	}
	head, err := git.head(ctx, dest)
	if err != nil {
		return rollbackIfMoved(ctx, git, dest, prev, name, stderr, err)
	}
	if rec.Commit != head {
		rec.Commit = head
		if err := upsertProvenance(root, rec); err != nil {
			return rollbackIfMoved(ctx, git, dest, prev, name, stderr, err)
		}
	}
	_, err = fmt.Fprintf(stdout, "updated %s %s\n", name, head)
	return err
}

func rollbackIfMoved(ctx context.Context, git gitCLI, dir, prev, name string, stderr io.Writer, cause error) error {
	head, err := git.head(ctx, dir)
	if err == nil && head == prev {
		return cause
	}
	if err := git.reset(ctx, dir, prev); err != nil {
		fmt.Fprintf(stderr, "rollback failed for %s\n", name)
		return fmt.Errorf("%w; git reset --hard %s failed: %v", cause, prev, err)
	}
	fmt.Fprintf(stderr, "rolled back %s to %s\n", name, prev)
	return cause
}
