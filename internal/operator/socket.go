// Package operator implements shared operator authentication and local-console
// bootstrap boundaries.
package operator

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const maxBootstrapRequestBytes = 4096

type bootstrapRequest struct {
	Password     []byte `json:"password"`
	Confirmation []byte `json:"confirmation"`
}

type bootstrapResponse struct {
	OK      bool   `json:"ok"`
	Message string `json:"message,omitempty"`
}

// BootstrapSocket accepts only the one-time operator credential initialization
// operation. General operator command dispatch is implemented separately.
type BootstrapSocket struct {
	listener   *net.UnixListener
	db         *sql.DB
	console    ConsoleAuthorizer
	path       string
	socketInfo os.FileInfo
	serving    atomic.Bool
	closeOnce  sync.Once
}

// ListenBootstrapSocket creates a mode-0660 Unix socket in an existing
// protected directory. Existing paths are never unlinked or overwritten.
func ListenBootstrapSocket(db *sql.DB, path string, groupID int, console ConsoleAuthorizer) (*BootstrapSocket, error) {
	if db == nil || console == nil {
		return nil, errors.New("bootstrap socket requires a database and console authorizer")
	}
	if groupID < 0 {
		return nil, errors.New("bootstrap socket group ID must be non-negative")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, errors.New("invalid bootstrap socket path")
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(absolute))
	if err != nil {
		return nil, errors.New("bootstrap socket parent directory must exist")
	}
	absolute = filepath.Join(parent, filepath.Base(absolute))
	if len(absolute) >= 108 {
		return nil, errors.New("bootstrap socket path is too long")
	}
	parentInfo, err := os.Stat(parent)
	if err != nil || !parentInfo.IsDir() || parentInfo.Mode().Perm()&0o002 != 0 {
		return nil, errors.New("bootstrap socket parent directory is not protected")
	}
	if _, err := os.Lstat(absolute); err == nil {
		return nil, errors.New("bootstrap socket path already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("cannot inspect bootstrap socket path")
	}

	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: absolute, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("create bootstrap socket: %w", err)
	}
	listener.SetUnlinkOnClose(false)
	cleanup := func() {
		_ = listener.Close()
		_ = os.Remove(absolute)
	}
	if err := os.Chmod(absolute, 0o660); err != nil {
		cleanup()
		return nil, errors.New("could not secure bootstrap socket permissions")
	}
	if err := os.Chown(absolute, os.Geteuid(), groupID); err != nil {
		cleanup()
		return nil, errors.New("could not secure bootstrap socket ownership")
	}
	info, err := os.Lstat(absolute)
	if err != nil || info.Mode()&os.ModeSocket == 0 {
		cleanup()
		return nil, errors.New("could not verify bootstrap socket")
	}
	return &BootstrapSocket{
		listener:   listener,
		db:         db,
		console:    console,
		path:       absolute,
		socketInfo: info,
	}, nil
}

// Serve handles bootstrap requests until the context is cancelled or the
// listener fails. Requests are authenticated from kernel-supplied peer
// credentials before their password payload is read.
func (s *BootstrapSocket) Serve(ctx context.Context) error {
	if s == nil || s.listener == nil || ctx == nil {
		return errors.New("bootstrap socket requires a listener and context")
	}
	if !s.serving.CompareAndSwap(false, true) {
		return errors.New("bootstrap socket is already serving")
	}
	defer s.Close()
	stop := context.AfterFunc(ctx, func() { _ = s.listener.Close() })
	defer stop()

	for {
		conn, err := s.listener.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return fmt.Errorf("accept bootstrap socket request: %w", err)
		}
		s.handleConnection(ctx, conn)
	}
}

// Close shuts down the listener and removes only the socket inode created by
// this instance.
func (s *BootstrapSocket) Close() error {
	if s == nil {
		return nil
	}
	var closeErr error
	s.closeOnce.Do(func() {
		if s.listener != nil {
			closeErr = s.listener.Close()
		}
		if info, err := os.Lstat(s.path); err == nil && os.SameFile(info, s.socketInfo) {
			if err := os.Remove(s.path); err != nil && closeErr == nil {
				closeErr = err
			}
		}
	})
	if errors.Is(closeErr, net.ErrClosed) {
		return nil
	}
	return closeErr
}

func (s *BootstrapSocket) handleConnection(ctx context.Context, conn *net.UnixConn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	peer, err := unixPeerCredentials(conn)
	if err != nil || s.console.AuthorizeConsole(ctx, peer) != nil {
		writeBootstrapResponse(conn, bootstrapResponse{Message: "operator bootstrap requires an authorized local console"})
		return
	}
	payload, err := io.ReadAll(io.LimitReader(conn, maxBootstrapRequestBytes+1))
	if err != nil || len(payload) == 0 || len(payload) > maxBootstrapRequestBytes {
		writeBootstrapResponse(conn, bootstrapResponse{Message: "invalid operator bootstrap request"})
		return
	}
	var request bootstrapRequest
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		writeBootstrapResponse(conn, bootstrapResponse{Message: "invalid operator bootstrap request"})
		return
	}
	defer clear(request.Password)
	defer clear(request.Confirmation)
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		writeBootstrapResponse(conn, bootstrapResponse{Message: "invalid operator bootstrap request"})
		return
	}
	if err := initializePasswordAuthorized(ctx, s.db, request.Password, request.Confirmation); err != nil {
		writeBootstrapResponse(conn, bootstrapResponse{Message: publicBootstrapError(err)})
		return
	}
	writeBootstrapResponse(conn, bootstrapResponse{OK: true})
}

func unixPeerCredentials(conn *net.UnixConn) (ConsolePeer, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return ConsolePeer{}, errors.New("cannot inspect Unix-socket peer")
	}
	var credential *syscall.Ucred
	var controlErr error
	if err := raw.Control(func(fd uintptr) {
		credential, controlErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return ConsolePeer{}, errors.New("cannot inspect Unix-socket peer")
	}
	if controlErr != nil || credential == nil || credential.Pid <= 0 {
		return ConsolePeer{}, errors.New("Unix-socket peer credentials are unavailable")
	}
	return ConsolePeer{PID: int(credential.Pid), UID: credential.Uid, GID: credential.Gid}, nil
}

func writeBootstrapResponse(writer io.Writer, response bootstrapResponse) {
	_ = json.NewEncoder(writer).Encode(response)
}

func publicBootstrapError(err error) string {
	if errors.Is(err, ErrAlreadyInitialized) {
		return ErrAlreadyInitialized.Error()
	}
	message := err.Error()
	if strings.Contains(message, "password") || strings.Contains(message, "confirmation") {
		return "operator password or confirmation is invalid"
	}
	return "operator bootstrap failed"
}

// BootstrapClient sends the one-time initialization request over the protected
// local Unix socket. It does not expose credentials in process arguments.
func BootstrapClient(ctx context.Context, path string, password, confirmation []byte) error {
	if ctx == nil {
		return errors.New("operator bootstrap requires a context")
	}
	payload, err := json.Marshal(bootstrapRequest{Password: password, Confirmation: confirmation})
	if err != nil || len(payload) > maxBootstrapRequestBytes {
		return errors.New("operator bootstrap request is too large")
	}
	defer clear(payload)
	dialer := net.Dialer{Timeout: 10 * time.Second}
	rawConn, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		return errors.New("cannot connect to the local operator socket")
	}
	conn, ok := rawConn.(*net.UnixConn)
	if !ok {
		_ = rawConn.Close()
		return errors.New("local operator socket has an invalid transport")
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := conn.Write(payload); err != nil {
		return errors.New("cannot send operator bootstrap request")
	}
	if err := conn.CloseWrite(); err != nil {
		return errors.New("cannot complete operator bootstrap request")
	}
	var response bootstrapResponse
	decoder := json.NewDecoder(io.LimitReader(conn, 1024))
	if err := decoder.Decode(&response); err != nil {
		return errors.New("local operator socket returned an invalid response")
	}
	if !response.OK {
		if response.Message == "" {
			return errors.New("operator bootstrap failed")
		}
		return errors.New(response.Message)
	}
	return nil
}
