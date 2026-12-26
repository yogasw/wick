//go:build unix

package replication

import (
	"os"
	"syscall"
)

func ownedByOperator(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Uid == uint32(os.Geteuid())
}
