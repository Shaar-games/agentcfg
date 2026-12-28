package pluginops

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"agentcfg/internal/config"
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
	manifest, err := config.CheckPlugin(root, cloneDir)
	if err != nil {
		return err
	}
	folder := manifest.Name
	if err := ensureNew(root, folder); err != nil {
		return err
	}
	commit, err := git.head(ctx, cloneDir)
	if err != nil {
		return err
	}
	final, err := pluginDest(root, folder)
	if err != nil {
		return err
	}
	if err := moveDir(cloneDir, final); err != nil {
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
	if _, err = fmt.Fprintf(stdout, "installed %s %s\n", folder, commit); err != nil {
		return err
	}
	return suggestMigration(root, folder, stdout)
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
	manifest, err := config.CheckPlugin(root, target)
	if err != nil {
		return err
	}
	name := manifest.Name
	if err := ensureNew(root, name); err != nil {
		return err
	}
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
	if _, err = fmt.Fprintf(stdout, "linked %s\n", name); err != nil {
		return err
	}
	return suggestMigration(root, name, stdout)
}

func checkUpdate(root, dir, name string) error {
	manifest, err := config.CheckPlugin(root, dir)
	if err != nil {
		return err
	}
	if manifest.Name != name {
		return fmt.Errorf("plugin name changed from %q to %q", name, manifest.Name)
	}
	return nil
}

func updatePlugin(ctx context.Context, root, name string, stdout io.Writer) error {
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
	if rec.Kind == kindLink {
		if err := checkLink(dest, rec.Path); err != nil {
			return err
		}
		if err := checkUpdate(root, dest, name); err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "updated %s\n", name)
		return err
	}
	if rec.Kind != kindGit {
		return fmt.Errorf("plugin %q has unknown kind %q", name, rec.Kind)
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
	if err := git.checkManaged(ctx, dest, rec); err != nil {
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
		return err
	}
	if commit == rec.Commit {
		if err := checkUpdate(root, dest, name); err != nil {
			return err
		}
	} else {
		// A running harness can see the active directory throughout validation.
		stage := filepath.Join(hooks, "candidate")
		if _, err := git.run(ctx, dest, "worktree", "add", "--detach", stage, commit); err != nil {
			return err
		}
		validationErr := checkUpdate(root, stage, name)
		_, cleanupErr := git.run(context.WithoutCancel(ctx), dest, "worktree", "remove", stage)
		if err := errors.Join(validationErr, cleanupErr); err != nil {
			return err
		}
		if err := git.checkout(ctx, dest, commit); err != nil {
			return err
		}
		prev := rec.Commit
		rec.Commit = commit
		if err := upsertProvenance(root, rec); err != nil {
			return errors.Join(err, git.checkout(context.WithoutCancel(ctx), dest, prev))
		}
	}
	_, err = fmt.Fprintf(stdout, "updated %s %s\n", name, commit)
	return err
}
