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
	"strconv"
	"strings"
	"testing"
	"time"

	"smartcar-broker/internal/broker"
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

func readOperatorSocketRejection(t *testing.T, path string) map[string]any {
	t.Helper()
	connection, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	if err := connection.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var response map[string]any
	if err := json.NewDecoder(connection).Decode(&response); err != nil {
		t.Fatalf("read early authorization rejection: %v", err)
	}
	if response["ok"] == true || response["error"] != "operator command requires an authorized OS user or group" {
		t.Fatalf("expected authorization rejection before any request: %#v", response)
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

func TestSocketCleanupRetryReportsFailedAndSuccessfulOutcomes(t *testing.T) {
	ctx := context.Background()
	db := openWebhookIntegrationDB(t, filepath.Join(t.TempDir(), "socket-cleanup-retry.db"))
	initializeRegisteredIntegrationVehicle(t, db)
	vehicleID, _ := broker.ParseVehicleID("vehicle-integration")
	if _, err := db.ExecContext(ctx, `
		INSERT INTO signal_projections (
			vehicle_id, signal_code, validated_value, unit, broker_observed_time, source
		) VALUES (?, 'test-signal', '1', 'unit', 1, 'webhook')
	`, vehicleID.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `
		CREATE TRIGGER reject_cleanup_projection
		BEFORE DELETE ON signal_projections
		BEGIN SELECT RAISE(ABORT, 'injected cleanup failure'); END
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := broker.UnregisterVehicle(ctx, db, vehicleID); err == nil {
		t.Fatal("expected injected cleanup failure")
	}
	path := startOperatorIntegrationSocket(t, db, operator.LinuxOperatorAuthorizer{
		OwnerUID: uint32(os.Geteuid()), GroupID: uint32(os.Getgid()),
	})
	failed := sendOperatorSocketRequest(t, path, map[string]any{
		"operation": "vehicles.cleanup", "vehicleId": vehicleID.String(),
	})
	if failed["ok"] != false || failed["error"] != "storage_unavailable" {
		t.Fatalf("socket did not report sanitized cleanup failure: %#v", failed)
	}
	if _, err := db.ExecContext(ctx, `DROP TRIGGER reject_cleanup_projection`); err != nil {
		t.Fatal(err)
	}
	succeeded := sendOperatorSocketRequest(t, path, map[string]any{
		"operation": "vehicles.cleanup", "vehicleId": vehicleID.String(),
	})
	if succeeded["ok"] != true || succeeded["message"] != "vehicle cleanup completed" {
		t.Fatalf("socket did not report successful cleanup: %#v", succeeded)
	}
	vehicles, ok := succeeded["vehicles"].([]any)
	if !ok || len(vehicles) != 1 {
		t.Fatalf("socket cleanup response omitted vehicle status: %#v", succeeded["vehicles"])
	}
	cleaned, ok := vehicles[0].(map[string]any)
	if !ok || cleaned["registered"] != false || cleaned["cleanupState"] != "none" {
		t.Fatalf("socket cleanup response is not a cleared, unregistered state: %#v", vehicles[0])
	}
	var registered int
	var state string
	if err := db.QueryRowContext(ctx, `
		SELECT registered, cleanup_state FROM managed_vehicles WHERE provider_vehicle_id = ?
	`, vehicleID.String()).Scan(&registered, &state); err != nil {
		t.Fatal(err)
	}
	if registered != 0 || state != "none" {
		t.Fatalf("socket cleanup re-registered or left state: registered %d, cleanup %q", registered, state)
	}
}

func TestSocketAuthorizesKernelPeerBeforeDispatch(t *testing.T) {
	db := openWebhookIntegrationDB(t, filepath.Join(t.TempDir(), "socket-peer.db"))
	denied := errors.New("operator identity not authorized")
	recorder := integrationPeerRecorder{peer: make(chan operator.ConsolePeer, 1), deny: denied}
	path := startOperatorIntegrationSocket(t, db, recorder)
	response := readOperatorSocketRejection(t, path)
	if response["ok"] == true {
		t.Fatalf("socket dispatched an unauthorised request: %#v", response)
	}
	select {
	case peer := <-recorder.peer:
		if peer.PID != os.Getpid() || peer.UID != uint32(os.Getuid()) || peer.GID != uint32(os.Getgid()) {
			t.Fatalf("socket authorizer received peer %+v, want current process credentials", peer)
		}
		groups, err := os.Getgroups()
		if err != nil {
			t.Fatal(err)
		}
		if len(peer.Groups) != len(groups) {
			t.Fatalf("socket peer groups = %v, want %v", peer.Groups, groups)
		}
		for i, group := range groups {
			if peer.Groups[i] != uint32(group) {
				t.Fatalf("socket peer groups = %v, want %v", peer.Groups, groups)
			}
		}
	case <-time.After(time.Second):
		t.Fatal("socket did not consult the console authorizer using kernel peer credentials")
	}
}

func TestLinuxOperatorAuthorizerAllowsSSHEnvironment(t *testing.T) {
	const helperVariable = "SMARTCAR_BROKER_CONSOLE_AUTH_HELPER"
	if os.Getenv(helperVariable) == "1" {
		err := (operator.LinuxOperatorAuthorizer{OwnerUID: uint32(os.Geteuid()), GroupID: uint32(os.Getgid())}).AuthorizeConsole(context.Background(), operator.ConsolePeer{
			PID: os.Getpid(), UID: uint32(os.Getuid()), GID: uint32(os.Getgid()),
		})
		if err != nil {
			_, _ = os.Stderr.WriteString(err.Error())
			os.Exit(1)
		}
		os.Exit(0)
	}

	command := exec.Command(os.Args[0], "-test.run=^TestLinuxOperatorAuthorizerAllowsSSHEnvironment$")
	command.Env = append(os.Environ(), helperVariable+"=1", "SSH_TTY=/dev/pts/99")
	nullInput, err := os.Open("/dev/null")
	if err != nil {
		t.Fatal(err)
	}
	defer nullInput.Close()
	command.Stdin = nullInput
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("authorized process with SSH environment was rejected: %v; output=%s", err, output)
	}
}

func TestLinuxOperatorSocketAllowsDirectClient(t *testing.T) {
	db := openWebhookIntegrationDB(t, filepath.Join(t.TempDir(), "socket-os-authorization.db"))
	path := startOperatorIntegrationSocket(t, db, operator.LinuxOperatorAuthorizer{OwnerUID: uint32(os.Geteuid()), GroupID: uint32(os.Getgid())})
	response := sendOperatorSocketRequest(t, path, map[string]any{"operation": "status"})
	if response["ok"] != true {
		t.Fatalf("authorized direct socket client was rejected: %#v", response)
	}
}

func TestLinuxOperatorSocketAllowsBootstrap(t *testing.T) {
	db := openWebhookIntegrationDB(t, filepath.Join(t.TempDir(), "socket-bootstrap-authorization.db"))
	path := startOperatorIntegrationSocket(t, db, operator.LinuxOperatorAuthorizer{OwnerUID: uint32(os.Geteuid()), GroupID: uint32(os.Getgid())})
	password := []byte("integration operator password")
	if err := operator.BootstrapClient(context.Background(), path, password, password); err != nil {
		t.Fatalf("authorized socket bootstrap was rejected: %v", err)
	}
}

func TestBootstrapSocketFailureNamesConfigurationField(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret-sentinel.sock")
	err := operator.BootstrapClient(context.Background(), path, []byte("password"), []byte("password"))
	if err == nil || !strings.Contains(err.Error(), "operator.socket_path") || strings.Contains(err.Error(), "secret-sentinel") {
		t.Fatalf("socket failure did not identify the configuration safely: %v", err)
	}
}

func TestLinuxOperatorSocketDeniesUnauthorizedPeer(t *testing.T) {
	db := openWebhookIntegrationDB(t, filepath.Join(t.TempDir(), "socket-unauthorized.db"))
	path := startOperatorIntegrationSocket(t, db, operator.LinuxOperatorAuthorizer{OwnerUID: ^uint32(0), GroupID: ^uint32(0)})
	response := readOperatorSocketRejection(t, path)
	if response["ok"] == true {
		t.Fatal("unauthorized peer was allowed to run an operator command")
	}
	password := []byte("integration operator password")
	if err := operator.BootstrapClient(context.Background(), path, password, password); err == nil {
		t.Fatal("unauthorized peer was allowed to initialize operator credentials")
	}
}

func TestLinuxOperatorSocketAllowsSupplementaryGroup(t *testing.T) {
	groups, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	for _, group := range groups {
		if group == os.Getgid() {
			continue
		}
		db := openWebhookIntegrationDB(t, filepath.Join(t.TempDir(), "socket-supplementary-group.db"))
		path := startOperatorIntegrationSocket(t, db, operator.LinuxOperatorAuthorizer{OwnerUID: ^uint32(0), GroupID: uint32(group)})
		response := sendOperatorSocketRequest(t, path, map[string]any{"operation": "status"})
		if response["ok"] != true {
			t.Fatalf("authorized supplementary group was rejected: %#v", response)
		}
		return
	}
	t.Skip("current process has no supplementary group different from its primary group")
}

func TestLinuxOperatorSocketAllowsCLIWithSSHEnvironment(t *testing.T) {
	db := openWebhookIntegrationDB(t, filepath.Join(t.TempDir(), "socket-ssh-cli.db"))
	path := startOperatorIntegrationSocket(t, db, operator.LinuxOperatorAuthorizer{OwnerUID: uint32(os.Geteuid()), GroupID: uint32(os.Getgid())})
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(configPath, []byte("operator:\n  socket_path: "+strconv.Quote(path)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	command := exec.Command("go", "run", "../../cmd/smartcar-broker", "--config", configPath, "status")
	command.Env = append(os.Environ(), "SMARTCAR_BROKER_SOCKET=/ignored", "SSH_TTY=/dev/pts/99")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("authorized CLI with SSH environment was rejected: %v; output=%s", err, output)
	}
}
