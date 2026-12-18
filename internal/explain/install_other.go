//go:build !windows

package explain

import "os"

func reparseNotSymlink(os.FileInfo) bool { return false }
