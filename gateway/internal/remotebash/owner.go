package remotebash

import (
	"os"
	"syscall"
)

func fileOwner(info os.FileInfo) (int, bool) {
	uid, gid, ok := fileOwnerGID(info)
	if !ok {
		return 0, false
	}
	_ = gid
	return uid, true
}

func fileOwnerGID(info os.FileInfo) (int, int, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return 0, 0, false
	}
	return int(st.Uid), int(st.Gid), true
}
