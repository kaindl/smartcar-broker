//go:build linux

package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"smartcar-broker/internal/operator"
	"smartcar-broker/internal/storage"
)

func TestOperatorInitRejectsNoninteractiveInput(t *testing.T) {
	input, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	defer writer.Close()

	err = runOperatorInit(context.Background(), "/not-used/operator.sock", input, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "interactive terminal") {
		t.Fatalf("noninteractive operator init returned %v", err)
	}
}

func TestOperatorInitFromPseudoTerminal(t *testing.T) {
	t.Setenv("SSH_TTY", "/dev/pts/test")
	masterFD, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	master := os.NewFile(uintptr(masterFD), "ptmx")
	defer master.Close()
	if err := unix.IoctlSetPointerInt(masterFD, unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	number, err := unix.IoctlGetInt(masterFD, unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", number), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer slave.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "operator.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(parent, "operator.sock")
	socket, err := operator.ListenBootstrapSocket(db, path, os.Getgid(), operator.LinuxOperatorAuthorizer{
		OwnerUID: uint32(os.Geteuid()), GroupID: uint32(os.Getgid()),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	go func() { _ = socket.Serve(ctx) }()

	diagnostics, diagnosticWriter := io.Pipe()
	defer diagnostics.Close()
	result := make(chan error, 1)
	go func() {
		result <- runOperatorInit(ctx, path, slave, io.Discard, diagnosticWriter)
		_ = diagnosticWriter.Close()
	}()
	reader := bufio.NewReader(diagnostics)
	for range 2 {
		if _, err := reader.ReadString(':'); err != nil {
			t.Fatalf("read password prompt: %v", err)
		}
		if _, err := reader.ReadByte(); err != nil {
			t.Fatal(err)
		}
		termios, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
		if err != nil || termios.Lflag&unix.ECHO != 0 {
			t.Fatalf("password input is not protected from echo: termios=%v err=%v", termios, err)
		}
		if _, err := master.Write([]byte("test operator password\n")); err != nil {
			t.Fatal(err)
		}
	}
	go func() { _, _ = io.Copy(io.Discard, reader) }()
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("operator initialization from pseudo-terminal: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("operator initialization did not finish")
	}
	termios, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
	if err != nil || termios.Lflag&unix.ECHO == 0 {
		t.Fatalf("terminal echo was not restored: termios=%v err=%v", termios, err)
	}
	if _, err := operator.Login(ctx, db, []byte("test operator password"), time.Now()); err != nil {
		t.Fatalf("initialized password does not authorize login: %v", err)
	}
}
