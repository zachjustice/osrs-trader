//go:build !unix

package journal

import "os"

// Refuse identity evidence where we cannot establish a unique WAL path.
func singleLink(os.FileInfo) bool { return false }
