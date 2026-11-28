package contract_test

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

type fakeCLISocket struct {
	listener *net.UnixListener
}

func newFakeCLISocket(t *testing.T, response map[string]any) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "operator.sock")
	address := &net.UnixAddr{Name: path, Net: "unix"}
	listener, err := net.ListenUnix("unix", address)
	if err != nil {
		t.Fatal(err)
	}
	server := fakeCLISocket{listener: listener}
	go server.serve(response)
	t.Cleanup(func() { _ = listener.Close() })
	return path
}

func (s fakeCLISocket) serve(response map[string]any) {
	for {
		connection, err := s.listener.AcceptUnix()
		if err != nil {
			return
		}
		go func(connection *net.UnixConn) {
			defer connection.Close()
			var request map[string]any
			if err := json.NewDecoder(bufio.NewReader(connection)).Decode(&request); err != nil {
				return
			}
			reply := make(map[string]any, len(response))
			for key, value := range response {
				reply[key] = value
			}
			if response["ok"] == true {
				switch request["operation"] {
				case "vehicles.unregister":
					reply["vehicles"] = []map[string]any{{"id": request["vehicleId"], "registered": false}}
				case "vehicles.cleanup":
					reply["message"] = "vehicle cleanup completed"
					reply["vehicles"] = []map[string]any{{"id": request["vehicleId"], "registered": false}}
				case "tokens.revoke":
					reply["message"] = "application token revoked"
				case "settings.set":
					reply["status"] = map[string]any{
						"connectionState": "active", "freshnessThresholdSeconds": request["freshnessThresholdSeconds"],
					}
				}
			}
			_ = json.NewEncoder(connection).Encode(reply)
		}(connection)
	}
}

func runCLIContract(t *testing.T, socketPath string, args ...string) (string, string, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("operator:\n  socket_path: "+strconv.Quote(socketPath)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	command := exec.Command("go", append([]string{"run", "../../cmd/smartcar-broker", "--config", path}, args...)...)
	stdout, stderr := new(strings.Builder), new(strings.Builder)
	command.Stdout = stdout
	command.Stderr = stderr
	err := command.Run()
	return stdout.String(), stderr.String(), err
}

func TestCLIStatusVehicleTokenAndSettingsCommands(t *testing.T) {
	socket := newFakeCLISocket(t, map[string]any{
		"ok": true,
		"status": map[string]any{
			"connectionState": "active", "freshnessThresholdSeconds": 300,
			"lastFailure": "provider_unavailable",
		},
		"vehicles":    []map[string]any{{"id": "vehicle-1", "registered": true}},
		"tokens":      []map[string]any{{"id": "token-1", "label": "evcc", "revoked": false}},
		"tokenSecret": "scb_contract_secret_once",
		"message":     "operation complete",
	})
	commands := []struct {
		args []string
		want []string
	}{
		{args: []string{"status"}, want: []string{"active", "300", "provider_unavailable"}},
		{args: []string{"vehicles", "list"}, want: []string{"vehicle-1"}},
		{args: []string{"vehicles", "register", "vehicle-1"}, want: []string{"vehicle-1", "registered"}},
		{args: []string{"vehicles", "unregister", "vehicle-1"}, want: []string{"vehicle-1", "unregistered"}},
		{args: []string{"tokens", "list"}, want: []string{"token-1", "evcc"}},
		{args: []string{"tokens", "create", "--label", "new-client"}, want: []string{"scb_contract_secret_once"}},
		{args: []string{"tokens", "revoke", "token-1"}, want: []string{"revoked"}},
		{args: []string{"settings", "set", "--freshness", "600"}, want: []string{"600"}},
	}
	for _, test := range commands {
		t.Run(strings.Join(test.args, "-"), func(t *testing.T) {
			stdout, stderr, err := runCLIContract(t, socket, test.args...)
			if err != nil {
				t.Fatalf("CLI %v failed: %v; stderr=%q", test.args, err, stderr)
			}
			for _, expected := range test.want {
				if !strings.Contains(stdout, expected) && !strings.Contains(stderr, expected) {
					t.Errorf("CLI %v omitted %q from its result: stdout=%q stderr=%q", test.args, expected, stdout, stderr)
				}
			}
			if strings.Contains(strings.Join(test.args, " "), "tokens list") &&
				strings.Contains(stdout+stderr, "scb_contract_secret_once") {
				t.Error("token listing revealed a one-time application-token secret")
			}
		})
	}
}

func TestCLIVehicleCleanupRetryCommand(t *testing.T) {
	socket := newFakeCLISocket(t, map[string]any{"ok": true})
	stdout, stderr, err := runCLIContract(t, socket, "vehicles", "cleanup", "vehicle-1")
	if err != nil {
		t.Fatalf("CLI cleanup retry failed: %v; stderr=%q", err, stderr)
	}
	if !strings.Contains(strings.ToLower(stdout+stderr), "cleanup") {
		t.Fatalf("CLI cleanup retry omitted its outcome: stdout=%q stderr=%q", stdout, stderr)
	}
}

func TestCLIReportsReadableSocketFailuresAndRejectsUnsupportedConnect(t *testing.T) {
	socket := newFakeCLISocket(t, map[string]any{
		"ok": false, "error": "provider_unavailable",
	})
	_, stderr, err := runCLIContract(t, socket, "status")
	if err == nil || !strings.Contains(stderr, "provider_unavailable") {
		t.Fatalf("CLI failure was not nonzero and readable: err=%v stderr=%q", err, stderr)
	}

	stdout, stderr, err := runCLIContract(t, socket, "connect")
	if err == nil || !strings.Contains(strings.ToLower(stdout+stderr), "ui") {
		t.Fatalf("unsupported CLI Connect did not direct the operator to the UI: err=%v stdout=%q stderr=%q", err, stdout, stderr)
	}
}

func TestCLIRejectsCredentialsAsCommandLineArguments(t *testing.T) {
	socket := newFakeCLISocket(t, map[string]any{"ok": true})
	stdout, stderr, err := runCLIContract(t, socket, "operator", "init", "--password", "do-not-accept")
	if err == nil || strings.Contains(stdout+stderr, "do-not-accept") {
		t.Fatalf("CLI accepted or echoed a command-line password: err=%v stdout=%q stderr=%q", err, stdout, stderr)
	}
}
