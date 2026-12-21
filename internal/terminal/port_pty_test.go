package terminal

import (
	"bufio"
	"os"
	"strings"
	"testing"
	"time"
)

// ForeignPtyTest, against the Go PTY.

func openPTY(t *testing.T, cols, rows int) *PTY {
	t.Helper()
	p, err := OpenPTY(cols, rows)
	if err != nil {
		t.Fatalf("OpenPTY: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p
}

// firstLine runs script on a fresh PTY and returns its first output line.
func firstLine(t *testing.T, cols, rows int, script string) string {
	t.Helper()
	p := openPTY(t, cols, rows)
	cmd, err := p.StartCommand([]string{"sh", "-c", script}, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() }()
	type res struct {
		line string
		err  error
	}
	ch := make(chan res, 1)
	go func() {
		line, err := bufio.NewReader(p).ReadString('\n')
		ch <- res{strings.TrimRight(line, "\r\n"), err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("read: %v", r.err)
		}
		return r.line
	case <-time.After(await):
		t.Fatal("no output from the child")
		return ""
	}
}

func TestAllocatesASlaveDeviceUnderDevPts(t *testing.T) {
	p := openPTY(t, 80, 24)
	if !strings.HasPrefix(p.SlavePath(), "/dev/pts/") {
		t.Fatalf("slave %q", p.SlavePath())
	}
	if _, err := os.Stat(p.SlavePath()); err != nil {
		t.Fatalf("slave device: %v", err)
	}
}

func TestTheChildSeesATerminalOfTheSizeWeSet(t *testing.T) {
	if got := firstLine(t, 100, 40, "stty size"); got != "40 100" {
		t.Fatalf("stty size = %q", got)
	}
	// Zero or negative dimensions fall back to 80x24.
	if got := firstLine(t, 0, -1, "stty size"); got != "24 80" {
		t.Fatalf("default size = %q", got)
	}
}

func TestChildOutputComesBackAndItIsATty(t *testing.T) {
	if got := firstLine(t, 80, 24, "echo hello-from-the-pty"); got != "hello-from-the-pty" {
		t.Fatalf("%q", got)
	}
	if got := firstLine(t, 80, 24, `[ -t 0 ] && [ -t 1 ] && echo tty || echo not-a-tty`); got != "tty" {
		t.Fatalf("%q", got)
	}
}

func TestResizeIsVisibleToARunningChild(t *testing.T) {
	p := openPTY(t, 80, 24)
	// The child announces itself, then prints its size each time SIGWINCH lands.
	cmd, err := p.StartCommand([]string{"sh", "-c", `trap 'stty size' WINCH; echo ready; while :; do sleep 0.05; done`}, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() }()
	out := &capture{}
	go func() {
		buf := make([]byte, 1024)
		for {
			n, err := p.Read(buf)
			out.Write(string(buf[:n]))
			if err != nil {
				return
			}
		}
	}()
	out.await(t, "ready")
	if err := p.Resize(132, 50); err != nil {
		t.Fatal(err)
	}
	out.await(t, "50 132")
}

func TestReadEndsOnceTheChildIsGone(t *testing.T) {
	p := openPTY(t, 80, 24)
	cmd, err := p.StartCommand([]string{"sh", "-c", "echo bye"}, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		buf := make([]byte, 64)
		for {
			if _, err := p.Read(buf); err != nil {
				done <- err
				return
			}
		}
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("no error at end of stream")
		}
	case <-time.After(await):
		t.Fatal("read never ended")
	}
}

func TestClosingTheMasterHangsUpTheChild(t *testing.T) {
	p, err := OpenPTY(80, 24)
	if err != nil {
		t.Fatal(err)
	}
	cmd, err := p.StartCommand([]string{"sh", "-c", `echo up; while :; do sleep 0.05; done`}, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := p.Read(make([]byte, 64)); n <= 0 {
		t.Fatal("the child should have announced itself")
	}
	_ = p.Close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a hung-up process exits non-zero")
		}
	case <-time.After(await):
		_ = cmd.Process.Kill()
		t.Fatal("closing the master did not hang up the child")
	}
}

// TerminalCttyTest: the child is a session leader that owns the terminal as its controlling tty.
func TestTheChildIsASessionLeaderOnItsOwnTerminal(t *testing.T) {
	// `ps -o sid= -p $$` equals $$ for a session leader; `tty` names the controlling terminal.
	line := firstLine(t, 80, 24, `sid=$(cut -d' ' -f6 /proc/$$/stat); echo "$sid $$ $(tty)"`)
	parts := strings.Fields(line)
	if len(parts) != 3 || parts[0] != parts[1] || !strings.HasPrefix(parts[2], "/dev/pts/") {
		t.Fatalf("not a session leader on a pts: %q", line)
	}
}

func TestStartCommandFailures(t *testing.T) {
	p := openPTY(t, 80, 24)
	if _, err := p.StartCommand([]string{"/definitely/not/here"}, nil); err == nil {
		t.Fatal("a missing binary started")
	}
	gone := &PTY{master: p.master, slavePath: "/dev/pts/does-not-exist"}
	if _, err := gone.StartCommand([]string{"sh"}, nil); err == nil || !strings.Contains(err.Error(), "open slave") {
		t.Fatalf("got %v", err)
	}
}
