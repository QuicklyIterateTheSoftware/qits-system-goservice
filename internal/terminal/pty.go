// Package terminal provides Linux PTY-backed Glances and docker-exec terminal
// sessions and the /system/api/terminals/{id} WebSocket transport.
package terminal

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// PTY wraps a Linux pseudo-terminal master fd and slave path.
type PTY struct {
	master    *os.File
	slavePath string
}

// OpenPTY allocates a new Linux PTY pair via /dev/ptmx and sets initial window size.
func OpenPTY(cols, rows int) (*PTY, error) {
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open /dev/ptmx: %w", err)
	}
	fd := int(master.Fd())
	var unlock int32
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), unix.TIOCSPTLCK, uintptr(unsafe.Pointer(&unlock))); errno != 0 {
		_ = master.Close()
		return nil, fmt.Errorf("unlockpt: %w", errno)
	}
	var ptn uint32
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), unix.TIOCGPTN, uintptr(unsafe.Pointer(&ptn))); errno != 0 {
		_ = master.Close()
		return nil, fmt.Errorf("ptsname: %w", errno)
	}
	p := &PTY{
		master:    master,
		slavePath: fmt.Sprintf("/dev/pts/%d", ptn),
	}
	if err := p.Resize(cols, rows); err != nil {
		_ = master.Close()
		return nil, err
	}
	return p, nil
}

// Resize updates the PTY window dimensions via TIOCSWINSZ.
func (p *PTY) Resize(cols, rows int) error {
	if cols <= 0 {
		cols = 80
	}
	if rows <= 0 {
		rows = 24
	}
	ws := &unix.Winsize{
		Row: uint16(rows),
		Col: uint16(cols),
	}
	return unix.IoctlSetWinsize(int(p.master.Fd()), unix.TIOCSWINSZ, ws)
}

func (p *PTY) Read(b []byte) (int, error)  { return p.master.Read(b) }
func (p *PTY) Write(b []byte) (int, error) { return p.master.Write(b) }
func (p *PTY) Close() error                { return p.master.Close() }
func (p *PTY) SlavePath() string           { return p.slavePath }

// StartCommand launches argv attached to p's slave TTY as its controlling terminal
// in a new session (matching TerminalProcesses.java).
func (p *PTY) StartCommand(argv []string, env []string) (*exec.Cmd, error) {
	slave, err := os.OpenFile(p.slavePath, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, fmt.Errorf("open slave %s: %w", p.slavePath, err)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = env
	cmd.Stdin = slave
	cmd.Stdout = slave
	cmd.Stderr = slave
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setsid:  true,
		Setctty: true,
		Ctty:    0,
	}
	err = cmd.Start()
	_ = slave.Close()
	if err != nil {
		return nil, err
	}
	return cmd, nil
}
