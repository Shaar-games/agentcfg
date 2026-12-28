//go:build windows

package explain

import (
	"os"
	"syscall"
)

// Junctions and other mount-point reparse points do not set ModeSymlink.
// A reparse point that is not a symlink is reported as a junction.
func reparseNotSymlink(info os.FileInfo) bool {
	attributes, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return ok && attributes.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0
}
