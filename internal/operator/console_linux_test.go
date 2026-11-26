//go:build linux

package operator

import (
	"context"
	"os"
	"testing"
)

func TestLinuxConsoleAuthorizerRejectsMissingPeerProcess(t *testing.T) {
	err := (LinuxConsoleAuthorizer{}).AuthorizeConsole(context.Background(), ConsolePeer{
		PID: 0,
		UID: uint32(os.Getuid()),
		GID: uint32(os.Getgid()),
	})
	if err == nil {
		t.Fatal("peer without a process identity was authorized")
	}
}

func TestProcessTTYNumberParsesCommandWithParentheses(t *testing.T) {
	// Field 2 (comm) may contain spaces and closing parentheses; parsing starts
	// after the final ')' before the remaining fixed-position fields.
	stat := []byte("123 (operator (worker)) S 1 2 3 1025 5 6 7")
	number, err := processTTYNumber(stat)
	if err != nil {
		t.Fatal(err)
	}
	if number != 1025 {
		t.Fatalf("got tty number %d, want 1025", number)
	}
}

func TestVirtualConsoleNameRejectsPseudoTerminalAndControlTTY(t *testing.T) {
	for _, name := range []string{"pts/0", "tty0", "tty", "tty-1", "tty1/.."} {
		if isVirtualConsoleName(name) {
			t.Errorf("accepted non-console name %q", name)
		}
	}
	if !isVirtualConsoleName("tty12") {
		t.Fatal("rejected a valid virtual console name")
	}
}

func TestSSHEnvironmentMarkersAreRejected(t *testing.T) {
	if !hasSSHEnvironment([]byte("HOME=/home/operator\x00SSH_TTY=/dev/pts/2\x00")) {
		t.Fatal("SSH_TTY marker was not detected")
	}
	if hasSSHEnvironment([]byte("HOME=/home/operator\x00TERM=linux\x00")) {
		t.Fatal("ordinary console environment was treated as SSH")
	}
}
