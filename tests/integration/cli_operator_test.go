//go:build linux

package integration_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"smartcar-broker/internal/operator"
)

type integrationPeerRecorder struct {
	peer chan operator.ConsolePeer
	deny error
}

func (a integrationPeerRecorder) AuthorizeConsole(_ context.Context, peer operator.ConsolePeer) error {
	a.peer <- peer
	return a.deny
}

func startOperatorIntegrationSocket(t *testing.T, db *sql.DB, authorizer operator.ConsoleAuthorizer) string {
	t.Helper()
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(parent, "operator.sock")
	socket, err := operator.ListenBootstrapSocket(db, path, os.Getgid(), authorizer)
	if err != nil {
		t.Fatalf("listen on operator socket: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- socket.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("serve operator socket: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Error("operator socket did not stop after cancellation")
		}
	})
	return path
}

func sendOperatorSocketRequest(t *testing.T, path string, request map[string]any) map[string]any {
	t.Helper()
	connection, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		t.Fatalf("connect directly to operator socket: %v", err)
	}
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(2 * time.Second))
	if err := json.NewEncoder(connection).Encode(request); err != nil {
		t.Fatalf("send direct operator request: %v", err)
	}
	if unix, ok := connection.(*net.UnixConn); ok {
		if err := unix.CloseWrite(); err != nil {
			t.Fatalf("finish direct operator request: %v", err)
		}
	}
	var response map[string]any
	if err := json.NewDecoder(connection).Decode(&response); err != nil {
		t.Fatalf("read direct operator response: %v", err)
	}
	return response
}

func TestDirectSocketStatusMatchesAuthenticatedUI(t *testing.T) {
	db := openWebhookIntegrationDB(t, filepath.Join(t.TempDir(), "socket-ui-parity.db"))
	initializeRegisteredIntegrationVehicle(t, db)
	ctx := context.Background()
	password := []byte("integration operator password")
	authorizer := integrationConsoleAuthorizer{}
	if err := operator.InitializePassword(ctx, db, password, password, operator.ConsolePeer{}, authorizer); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 26, 0, 10, 0, 0, time.UTC)
	session, err := operator.Login(ctx, db, password, now)
	if err != nil {
		t.Fatal(err)
	}
	ui := operator.NewUIRoutes(operator.UIConfig{DB: db, Now: func() time.Time { return now }})
	uiRequest := httptest.NewRequest(http.MethodGet, "/ui", nil)
	uiRequest.AddCookie(&http.Cookie{Name: "broker_session", Value: session.SessionID})
	uiResponse := httptest.NewRecorder()
	ui.ServeHTTP(uiResponse, uiRequest)
	if uiResponse.Code != http.StatusOK ||
		!strings.Contains(uiResponse.Body.String(), "Connection state: active") ||
		!strings.Contains(uiResponse.Body.String(), "vehicle-integration") {
		t.Fatalf("authenticated UI state is incomplete: status=%d body=%s", uiResponse.Code, uiResponse.Body.String())
	}

	socketPath := startOperatorIntegrationSocket(t, db, authorizer)
	info, err := os.Stat(socketPath)
	if err != nil || info.Mode().Perm() != 0o660 || info.Mode()&os.ModeSocket == 0 {
		t.Fatalf("operator socket is not a protected mode-0660 Unix socket: info=%v err=%v", info, err)
	}
	response := sendOperatorSocketRequest(t, socketPath, map[string]any{"operation": "status"})
	status, ok := response["status"].(map[string]any)
	if response["ok"] != true || !ok {
		t.Fatalf("direct socket status request failed: %#v", response)
	}
	if status["connectionState"] != "active" || status["freshnessThresholdSeconds"] != float64(300) {
		t.Fatalf("socket status does not match UI connection/settings: %#v", status)
	}
	vehicles, ok := response["vehicles"].([]any)
	if !ok || len(vehicles) != 1 {
		t.Fatalf("socket status omitted UI-managed vehicles: %#v", response["vehicles"])
	}
	vehicle, ok := vehicles[0].(map[string]any)
	if !ok || vehicle["id"] != "vehicle-integration" || vehicle["registered"] != true {
		t.Fatalf("socket vehicle state does not match UI: %#v", vehicles[0])
	}
}

func TestSocketAuthorizesKernelPeerBeforeDispatch(t *testing.T) {
	db := openWebhookIntegrationDB(t, filepath.Join(t.TempDir(), "socket-peer.db"))
	denied := errors.New("physical local console required")
	recorder := integrationPeerRecorder{peer: make(chan operator.ConsolePeer, 1), deny: denied}
	path := startOperatorIntegrationSocket(t, db, recorder)
	response := sendOperatorSocketRequest(t, path, map[string]any{"operation": "status"})
	if response["ok"] == true {
		t.Fatalf("socket dispatched an unauthorised request: %#v", response)
	}
	select {
	case peer := <-recorder.peer:
		if peer.PID != os.Getpid() || peer.UID != uint32(os.Getuid()) || peer.GID != uint32(os.Getgid()) {
			t.Fatalf("socket authorizer received peer %+v, want current process credentials", peer)
		}
	case <-time.After(time.Second):
		t.Fatal("socket did not consult the console authorizer using kernel peer credentials")
	}
}

func TestLinuxConsoleSocketRejectsNoninteractiveSSHProcess(t *testing.T) {
	const helperVariable = "SMARTCAR_BROKER_CONSOLE_AUTH_HELPER"
	if os.Getenv(helperVariable) == "1" {
		err := (operator.LinuxConsoleAuthorizer{}).AuthorizeConsole(context.Background(), operator.ConsolePeer{
			PID: os.Getpid(), UID: uint32(os.Getuid()), GID: uint32(os.Getgid()),
		})
		if err == nil {
			os.Exit(1)
		}
		os.Exit(0)
	}

	command := exec.Command(os.Args[0], "-test.run=^TestLinuxConsoleSocketRejectsNoninteractiveSSHProcess$")
	command.Env = append(os.Environ(), helperVariable+"=1", "SSH_TTY=/dev/pts/99")
	nullInput, err := os.Open("/dev/null")
	if err != nil {
		t.Fatal(err)
	}
	defer nullInput.Close()
	command.Stdin = nullInput
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("noninteractive SSH helper was not rejected by the console authorizer: %v; output=%s", err, output)
	}
}
