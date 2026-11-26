//go:build linux

package operator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// LinuxConsoleAuthorizer verifies that a socket peer's controlling terminal is
// the active local virtual console. It rejects SSH pseudo-terminals and fails
// closed when the kernel or active-console sysfs evidence is unavailable.
type LinuxConsoleAuthorizer struct{}

func (LinuxConsoleAuthorizer) AuthorizeConsole(ctx context.Context, peer ConsolePeer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if peer.PID <= 0 {
		return errors.New("missing Unix-socket peer process identity")
	}

	proc := filepath.Join("/proc", strconv.Itoa(peer.PID))
	processInfo, err := os.Stat(proc)
	if err != nil {
		return errors.New("cannot verify Unix-socket peer process")
	}
	processStat, ok := processInfo.Sys().(*syscall.Stat_t)
	if !ok || processStat.Uid != peer.UID {
		return errors.New("Unix-socket peer identity does not match process owner")
	}

	fd0, err := os.Readlink(filepath.Join(proc, "fd", "0"))
	if err != nil {
		return errors.New("cannot verify peer's console input")
	}
	ttyName := filepath.Base(fd0)
	if fd0 != filepath.Join("/dev", ttyName) || !isVirtualConsoleName(ttyName) {
		return errors.New("peer is not attached to a physical local console")
	}

	statContents, err := os.ReadFile(filepath.Join(proc, "stat"))
	if err != nil {
		return errors.New("cannot verify peer's controlling terminal")
	}
	ttyNumber, err := processTTYNumber(statContents)
	if err != nil {
		return err
	}
	ttyInfo, err := os.Stat(fd0)
	if err != nil {
		return errors.New("cannot verify local console device")
	}
	ttyStat, ok := ttyInfo.Sys().(*syscall.Stat_t)
	if !ok || ttyInfo.Mode()&os.ModeCharDevice == 0 || linuxDeviceNumber(uint64(ttyStat.Rdev)) != ttyNumber {
		return errors.New("peer's controlling terminal does not match its console input")
	}

	active, err := os.ReadFile("/sys/class/tty/tty0/active")
	if err != nil || strings.TrimSpace(string(active)) != ttyName {
		return errors.New("peer is not on the active local console")
	}

	// A conventional SSH login always has a /dev/pts controlling terminal,
	// which is rejected above. Also reject explicit SSH markers when procfs
	// makes the peer environment readable.
	if environ, err := os.ReadFile(filepath.Join(proc, "environ")); err == nil && hasSSHEnvironment(environ) {
		return errors.New("SSH sessions cannot initialize operator credentials")
	}
	return nil
}

func isVirtualConsoleName(value string) bool {
	if !strings.HasPrefix(value, "tty") || len(value) == 3 || value == "tty0" {
		return false
	}
	for _, digit := range value[3:] {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	return true
}

func processTTYNumber(stat []byte) (uint64, error) {
	closeParen := strings.LastIndexByte(string(stat), ')')
	if closeParen < 0 || closeParen+1 >= len(stat) {
		return 0, errors.New("cannot parse peer process status")
	}
	fields := strings.Fields(string(stat[closeParen+1:]))
	// /proc/PID/stat field 7 (tty_nr); the first post-comm field is field 3.
	if len(fields) <= 4 {
		return 0, errors.New("peer process status lacks controlling-terminal data")
	}
	value, err := strconv.ParseInt(fields[4], 10, 64)
	if err != nil || value <= 0 {
		return 0, errors.New("peer has no verifiable controlling terminal")
	}
	return uint64(value), nil
}

func linuxDeviceNumber(device uint64) uint64 {
	major := (device >> 8) & 0xfff
	major |= (device >> 32) & 0xfffff000
	minor := device & 0xff
	minor |= (device >> 12) & 0xffffff00
	return (minor & 0xff) | ((major & 0xfff) << 8) | ((minor & 0xffffff00) << 12) | ((major & 0xfffff000) << 32)
}

func hasSSHEnvironment(environ []byte) bool {
	for _, entry := range strings.Split(string(environ), "\x00") {
		if strings.HasPrefix(entry, "SSH_CONNECTION=") ||
			strings.HasPrefix(entry, "SSH_CLIENT=") ||
			strings.HasPrefix(entry, "SSH_TTY=") {
			return true
		}
	}
	return false
}

var _ ConsoleAuthorizer = LinuxConsoleAuthorizer{}
