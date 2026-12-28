package duplicates

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"agentcfg/internal/fsstate"
)

func sharedSource(a, b string) (string, bool) {
	if samePath(a, b) {
		return "", false
	}
	resolvedA, errA := filepath.EvalSymlinks(a)
	resolvedB, errB := filepath.EvalSymlinks(b)
	if errA != nil || errB != nil {
		return "", false
	}
	same := samePath(resolvedA, resolvedB)
	if !same {
		infoA, statA := os.Stat(resolvedA)
		infoB, statB := os.Stat(resolvedB)
		same = statA == nil && statB == nil && os.SameFile(infoA, infoB)
	}
	if !same {
		return "", false
	}
	if !linkInvolved(a, resolvedA) && !linkInvolved(b, resolvedB) {
		return "", false
	}
	return resolvedA, true
}

func linkInvolved(original, resolved string) bool {
	info, err := os.Lstat(original)
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		return true
	}
	return !samePath(original, resolved)
}

func samePath(a, b string) bool {
	left, right := a, b
	if abs, err := filepath.Abs(a); err == nil {
		left = abs
	}
	if abs, err := filepath.Abs(b); err == nil {
		right = abs
	}
	left = filepath.Clean(left)
	right = filepath.Clean(right)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(left, right)
	}
	return left == right
}

func under(root, relative, path string) bool {
	base := filepath.Join(root, relative)
	rel, err := filepath.Rel(filepath.Clean(base), filepath.Clean(path))
	if err != nil || rel == "." {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

func readPluginName(dir string) string {
	data, err := fsstate.ReadFile(filepath.Join(dir, "plugin.json"), "", 1<<20)
	if err != nil {
		return filepath.Base(dir)
	}
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	var document struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(data, &document) != nil || strings.TrimSpace(document.Name) == "" {
		return filepath.Base(dir)
	}
	return document.Name
}
