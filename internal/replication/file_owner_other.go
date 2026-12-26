//go:build !unix

package replication

import "os"

// This local provisioning implementation has not been reviewed on non-Unix
// filesystems. Fail closed, rather than falling back to a weaker check.
func ownedByOperator(os.FileInfo) bool { return false }
