package remotebash

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// RunHostWorker is the unprivileged post-setuid handshake process spawned by
// the privileged helper. It verifies its actual host-kernel real/effective
// UID/GID (and that no supplementary groups survived), signals readiness on
// fd 3, waits for the parent's /proc ownership check acknowledgement on fd 4,
// then execs the nested bubblewrap sandbox as the same host identity.
func RunHostWorker(args []string) int {
	fail := func(format string, a ...interface{}) int {
		msg := fmt.Sprintf(format, a...)
		if f := os.NewFile(3, "helper-ready"); f != nil {
			_, _ = f.WriteString("ERR:" + msg + "\n")
			_ = f.Close()
		}
		fmt.Fprintln(os.Stderr, "remote-bash worker:", msg)
		return 1
	}
	if len(args) < 3 {
		return fail("usage: _remote-bash-worker <uid> <gid> <isolator> [args...]")
	}
	uid, err1 := strconv.Atoi(args[0])
	gid, err2 := strconv.Atoi(args[1])
	if err1 != nil || err2 != nil || uid <= 0 || gid <= 0 {
		return fail("invalid expected host uid/gid")
	}
	if os.Getuid() != uid || os.Geteuid() != uid || os.Getgid() != gid || os.Getegid() != gid {
		return fail("host real/effective uid/gid %d:%d/%d:%d do not match dedicated %d:%d",
			os.Getuid(), os.Geteuid(), os.Getgid(), os.Getegid(), uid, gid)
	}
	if groups, err := os.Getgroups(); err != nil || len(groups) != 0 {
		return fail("restricted worker retained supplementary groups: %v", groups)
	}
	if _, _, err := verifyProcIdentity(os.Getpid(), uid, gid); err != nil {
		return fail("%v", err)
	}
	bwrapPath := args[2]
	if !filepath.IsAbs(bwrapPath) {
		return fail("isolator path must be absolute")
	}
	ready := os.NewFile(3, "helper-ready")
	ack := os.NewFile(4, "helper-ack")
	if ready == nil || ack == nil {
		return fail("helper handshake descriptors unavailable")
	}
	if _, err := ready.WriteString("OK\n"); err != nil {
		_ = ready.Close()
		return fail("write helper readiness: %v", err)
	}
	_ = ready.Close()
	var b [1]byte
	if _, err := ack.Read(b[:]); err != nil || b[0] != 'G' {
		_ = ack.Close()
		return fail("helper acknowledgement missing")
	}
	_ = ack.Close()

	argv := append([]string{}, args[2:]...)
	if err := syscall.Exec(bwrapPath, argv, []string{}); err != nil {
		msg := strings.TrimSpace(err.Error())
		fmt.Fprintln(os.Stderr, "remote-bash worker: exec isolator failed:", msg)
		return 127
	}
	return 0
}
