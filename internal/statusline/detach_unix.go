//go:build !windows

package statusline

import "syscall"

// detachSysProcAttr puts the refresh child in its own process group so it fully
// detaches from the statusline process and the controlling terminal, surviving
// the parent's exit.
func detachSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

// closeInheritedFDs marks every descriptor >= 3 close-on-exec right before the
// child is started. Go only sets CLOEXEC on descriptors it opened itself, so a
// caller that handed this process extra pipe fds WITHOUT the flag (e.g. a shell
// wrapper's `2> >(cat >/dev/null)` process substitution) would otherwise leak
// them into the detached child: the reader of that pipe then sees no EOF until
// the child exits, blanking the statusline for the whole refresh (~2s). The fd
// table is sparse, so EBADF on holes is expected and ignored (CloseOnExec does
// not report it). Bounded by the soft RLIMIT_NOFILE, capped at 4096.
func closeInheritedFDs() {
	var lim syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil {
		return
	}
	maxFD := int(min(uint64(lim.Cur), 4096))
	for fd := 3; fd < maxFD; fd++ {
		syscall.CloseOnExec(fd) // EBADF on unused slots is intentionally ignored.
	}
}
