//go:build !unix

package freehand

import "os"

// ownedByMe has no owner to compare on this platform; the mode check in
// openPrivate is what remains.
func ownedByMe(os.FileInfo) bool { return true }
