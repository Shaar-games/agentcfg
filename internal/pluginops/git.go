package pluginops

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"agentcfg/internal/pathutil"
)

var commitHash = regexp.MustCompile(`^[0-9a-f]{40}$|^[0-9a-f]{64}$`)

type gitSource struct {
	Remote string
	Stored string
}

type gitCLI struct {
	hooks string
}

func lookGit() error {
	if _, err := exec.LookPath("git"); err != nil {
		return errors.New("git is not on PATH")
	}
	return nil
}

func (g gitCLI) run(ctx context.Context, dir string, args ...string) (string, error) {
	if err := lookGit(); err != nil {
		return "", err
	}
	prefix := []string{
		"-c", "core.hooksPath=" + filepath.ToSlash(g.hooks),
		"-c", "advice.detachedHead=false",
	}
	if dir != "" {
		prefix = append(prefix, "-C", dir)
	}
	cmd := exec.CommandContext(ctx, "git", append(prefix, args...)...)
	cmd.WaitDelay = 3 * time.Second
	cmd.Env = gitEnv()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return "", errors.New("git is not on PATH")
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if len(msg) > 500 {
			msg = msg[:500]
		}
		sub := "git"
		if len(args) > 0 {
			sub = args[0]
		}
		if msg == "" {
			return "", fmt.Errorf("git %s: %w", sub, err)
		}
		return "", fmt.Errorf("git %s: %s", sub, msg)
	}
	return strings.TrimSpace(stdout.String()), nil
}

func gitEnv() []string {
	out := make([]string, 0, len(os.Environ())+2)
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		switch strings.ToUpper(key) {
		case "GIT_TERMINAL_PROMPT", "GCM_INTERACTIVE", "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE":
			continue
		}
		out = append(out, entry)
	}
	out = append(out, "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=Never")
	return out
}

func (g gitCLI) clone(ctx context.Context, remote, dest string) error {
	_, err := g.run(ctx, "", "clone", "--", remote, dest)
	return err
}

func (g gitCLI) head(ctx context.Context, dir string) (string, error) {
	out, err := g.run(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	return normalizeHash(out)
}

func (g gitCLI) checkout(ctx context.Context, dir, hash string) error {
	if _, err := normalizeHash(hash); err != nil {
		return err
	}
	_, err := g.run(ctx, dir, "checkout", "--detach", hash)
	return err
}

func (g gitCLI) checkManaged(ctx context.Context, dir string, rec record) error {
	for _, path := range []string{dir, filepath.Join(dir, ".git")} {
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || pathutil.IsRedirected(info) {
			return fmt.Errorf("refusing to modify %s: expected a managed clone", rec.Name)
		}
	}
	head, err := g.head(ctx, dir)
	if err != nil {
		return err
	}
	origin, err := g.run(ctx, dir, "config", "--get", "remote.origin.url")
	if err != nil {
		return err
	}
	if head != rec.Commit || filepath.ToSlash(origin) != filepath.ToSlash(rec.URL) {
		return fmt.Errorf("refusing to modify %s: HEAD or origin has changed", rec.Name)
	}
	status, err := g.run(ctx, dir, "status", "--porcelain", "--ignored", "--untracked-files=normal")
	if err != nil {
		return err
	}
	if status != "" {
		return fmt.Errorf("refusing to modify %s: local changes found", rec.Name)
	}
	return nil
}

func (g gitCLI) fetch(ctx context.Context, dir string) error {
	_, err := g.run(ctx, dir, "fetch", "origin")
	return err
}

func (g gitCLI) resolveOrFetch(ctx context.Context, dir, ref string) (string, error) {
	commit, err := g.resolveRef(ctx, dir, ref)
	if err == nil {
		return commit, nil
	}
	if _, ferr := g.run(ctx, dir, "fetch", "origin", ref); ferr != nil {
		if ferr = g.fetch(ctx, dir); ferr != nil {
			return "", err
		}
	}
	return g.resolveRef(ctx, dir, ref)
}

func (g gitCLI) resolveRef(ctx context.Context, dir, ref string) (string, error) {
	if err := validateRef(ref); err != nil {
		return "", err
	}
	candidates := []string{ref}
	if branch, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
		// Fetch advances the remote-tracking ref, not the clone's local branch.
		candidates[0] = "refs/remotes/origin/" + branch
	} else if !strings.HasPrefix(ref, "refs/") {
		candidates = []string{"refs/remotes/origin/" + ref, "refs/tags/" + ref, ref}
	}
	var last error
	for _, candidate := range candidates {
		out, err := g.run(ctx, dir, "rev-parse", "--verify", "--quiet", candidate+"^{commit}")
		if err == nil {
			return normalizeHash(out)
		}
		last = err
	}
	return "", fmt.Errorf("cannot resolve ref %q: %v", ref, last)
}

func (g gitCLI) remoteDefault(ctx context.Context, dir string) (string, error) {
	target := "refs/remotes/origin/HEAD"
	sym, err := g.run(ctx, dir, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD")
	if err == nil {
		sym = strings.TrimSpace(sym)
		if strings.HasPrefix(sym, "refs/remotes/origin/") && !strings.Contains(sym, "..") && !unsafeText(sym) {
			target = sym
		}
	}
	out, err := g.run(ctx, dir, "rev-parse", "--verify", target+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("resolve remote default branch: %w", err)
	}
	return normalizeHash(out)
}

func normalizeHash(out string) (string, error) {
	hash := strings.ToLower(strings.TrimSpace(out))
	if !commitHash.MatchString(hash) {
		return "", fmt.Errorf("unexpected git revision %q", hash)
	}
	return hash, nil
}

func validateRef(ref string) error {
	if ref == "" {
		return nil
	}
	if unsafeText(ref) {
		return errors.New("ref contains whitespace or control characters")
	}
	if strings.HasPrefix(ref, "-") || strings.HasPrefix(ref, "/") || strings.HasSuffix(ref, "/") || strings.Contains(ref, "..") || strings.Contains(ref, "//") {
		return fmt.Errorf("ref %q is not allowed", ref)
	}
	if strings.ContainsAny(ref, "^~:\\{}?*[]@") {
		return fmt.Errorf("ref %q is not allowed", ref)
	}
	return nil
}

func validateGitSource(raw string) (gitSource, error) {
	if strings.TrimSpace(raw) == "" {
		return gitSource{}, errors.New("git url is empty")
	}
	remoteURL := strings.Contains(raw, "://") || strings.HasPrefix(raw, "git@")
	if hasControl(raw) || remoteURL && unsafeText(raw) {
		return gitSource{}, errors.New("git url contains whitespace or control characters")
	}
	if strings.HasPrefix(raw, "-") {
		return gitSource{}, errors.New("git url must not start with '-'")
	}
	if remoteURL {
		remote, err := validateRemoteURL(raw)
		if err != nil {
			return gitSource{}, err
		}
		return gitSource{Remote: remote, Stored: remote}, nil
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return gitSource{}, err
	}
	abs = filepath.Clean(abs)
	info, err := os.Stat(abs)
	if err != nil || !info.IsDir() {
		return gitSource{}, errors.New("git source must be an https url, a git@host:path url, or an existing local repository")
	}
	return gitSource{Remote: abs, Stored: abs}, nil
}

func validateRemoteURL(raw string) (string, error) {
	if strings.HasPrefix(raw, "git@") {
		rest := strings.TrimPrefix(raw, "git@")
		host, path, ok := strings.Cut(rest, ":")
		if !ok || host == "" || path == "" || strings.Contains(host, "/") || strings.ContainsAny(host, "\\@") || strings.Contains(path, "\\") {
			return "", errors.New("invalid git@host:path url")
		}
		return raw, nil
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return "", errors.New("invalid git url")
	}
	if parsed.Scheme != "https" {
		if parsed.Scheme == "" {
			return "", errors.New("invalid git url")
		}
		return "", fmt.Errorf("git url scheme %q is not supported", parsed.Scheme)
	}
	if parsed.User != nil {
		return "", errors.New("refusing git url with embedded credentials")
	}
	if parsed.Hostname() == "" || parsed.Path == "" || parsed.Path == "/" {
		return "", errors.New("git url must include a repository path")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", errors.New("git url must not include a query or fragment")
	}
	return raw, nil
}

func unsafeText(value string) bool {
	for _, r := range value {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return true
		}
	}
	return false
}

func hasControl(value string) bool {
	for _, r := range value {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}
