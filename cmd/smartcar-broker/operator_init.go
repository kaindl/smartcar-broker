//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
	"unicode/utf8"
	"unsafe"

	"smartcar-broker/internal/operator"
)

const operatorSocketPath = "/run/smartcar-broker/operator.sock"

func runOperatorInit(ctx context.Context, socketPath string, input *os.File, output, diagnostics io.Writer) error {
	if ctx == nil || input == nil || output == nil || diagnostics == nil || !isTerminal(int(input.Fd())) {
		return errors.New("operator init requires an interactive physical local console")
	}
	peer := operator.ConsolePeer{PID: os.Getpid(), UID: uint32(os.Getuid()), GID: uint32(os.Getgid())}
	if err := (operator.LinuxConsoleAuthorizer{}).AuthorizeConsole(ctx, peer); err != nil {
		return errors.New("operator init requires an interactive physical local console")
	}
	password, err := readPasswordNoEcho(input, diagnostics, "Operator password: ")
	if err != nil {
		return err
	}
	defer clear(password)
	confirmation, err := readPasswordNoEcho(input, diagnostics, "Confirm operator password: ")
	if err != nil {
		return err
	}
	defer clear(confirmation)
	if err := operator.BootstrapClient(ctx, socketPath, password, confirmation); err != nil {
		return err
	}
	_, err = fmt.Fprintln(output, "Operator credentials initialized.")
	return err
}

func isTerminal(fd int) bool {
	var termios syscall.Termios
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.TCGETS, uintptr(unsafe.Pointer(&termios)))
	return errno == 0
}

func readPasswordNoEcho(input *os.File, diagnostics io.Writer, prompt string) ([]byte, error) {
	if input == nil || diagnostics == nil || !isTerminal(int(input.Fd())) {
		return nil, errors.New("operator init requires an interactive physical local console")
	}
	var original syscall.Termios
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, input.Fd(), syscall.TCGETS, uintptr(unsafe.Pointer(&original)))
	if errno != 0 {
		return nil, errors.New("cannot securely read password from the local console")
	}
	hidden := original
	hidden.Lflag &^= syscall.ECHO
	_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, input.Fd(), syscall.TCSETS, uintptr(unsafe.Pointer(&hidden)))
	if errno != 0 {
		return nil, errors.New("cannot disable password echo on the local console")
	}
	defer func() {
		_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, input.Fd(), syscall.TCSETS, uintptr(unsafe.Pointer(&original)))
	}()

	if _, err := io.WriteString(diagnostics, prompt); err != nil {
		return nil, err
	}
	password := make([]byte, 0, 64)
	tooLong := false
	for {
		var character [1]byte
		n, err := input.Read(character[:])
		if err != nil {
			clear(password)
			return nil, errors.New("could not read password from the local console")
		}
		if n != 1 {
			continue
		}
		if character[0] == '\n' || character[0] == '\r' {
			break
		}
		if len(password) < 1025 {
			password = append(password, character[0])
		} else {
			tooLong = true
		}
	}
	if _, err := io.WriteString(diagnostics, "\n"); err != nil {
		clear(password)
		return nil, err
	}
	if tooLong || len(password) > 1024 || !utf8.Valid(password) {
		clear(password)
		return nil, errors.New("operator password must be valid UTF-8 and at most 1024 bytes")
	}
	return password, nil
}
