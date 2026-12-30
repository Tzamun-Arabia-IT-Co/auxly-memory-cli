//go:build !windows

package statusline

import (
	"io"
	"os"
	"syscall"
	"testing"
	"time"
)

// Regression for Bug 3: a wrapper script's process substitution (`2> >(cat >/dev/null)`)
// hands this process extra pipe fds WITHOUT close-on-exec. Go only sets CLOEXEC on
// fds it opened itself, so spawnDetachedRefresh leaked them into the detached child;
// the pipe reader then saw no EOF until the ~2s child exited, and the user's
// statusline went blank every 20s. The fix sweeps fds 3..min(RLIMIT_NOFILE, 4096)
// with CloseOnExec right before Start.
func TestSpawnDetachedRefreshClosesInheritedFDs(t *testing.T) {
	var p [2]int
	if err := syscall.Pipe(p[:]); err != nil { // raw pipe(): no CLOEXEC on either end
		t.Fatalf("pipe: %v", err)
	}
	wClosed := false
	t.Cleanup(func() {
		syscall.Close(p[0])
		if !wClosed {
			syscall.Close(p[1])
		}
	})

	// Point the detached spawn at a sleeping fake executable (never the network).
	orig := refreshChildSpec
	refreshChildSpec = func() (string, []string) { return "/bin/sleep", []string{"30"} }
	t.Cleanup(func() { refreshChildSpec = orig })

	spawnDetachedRefresh() // must CLOEXEC p[1] before Start; returns while child sleeps.

	// Close our write end. EOF is prompt unless the child inherited it — the leak.
	wClosed = true
	if err := syscall.Close(p[1]); err != nil && err != syscall.EBADF {
		t.Fatalf("close write end: %v", err)
	}

	f := os.NewFile(uintptr(p[0]), "inherited-pipe-reader")
	defer f.Close()
	errc := make(chan error, 1)
	go func() {
		buf := make([]byte, 1)
		_, err := f.Read(buf)
		errc <- err
	}()
	select {
	case err := <-errc:
		if err != io.EOF {
			t.Fatalf("want prompt EOF, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pipe reader still blocked 5s after spawn: the child inherited our pipe fd")
	}
}
