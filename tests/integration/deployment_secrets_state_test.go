//go:build linux

package integration_test

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"smartcar-broker/internal/storage"
)

func TestDeploymentProcessRestartPreservesState(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "broker")
	if out, err := exec.Command("go", "build", "-o", binary, "../../cmd/smartcar-broker").CombinedOutput(); err != nil {
		t.Fatalf("build broker: %v: %s", err, out)
	}
	credentials := filepath.Join(dir, "credentials.yaml")
	if err := os.WriteFile(credentials, []byte("application_id: dummy-application\nclient_secret: dummy-secret\nmanagement_token: dummy-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ports := make([]int, 2)
	leases := make([]net.Listener, len(ports))
	for i := range ports {
		var err error
		leases[i], err = net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		ports[i] = leases[i].Addr().(*net.TCPAddr).Port
	}
	for _, lease := range leases {
		if err := lease.Close(); err != nil {
			t.Fatal(err)
		}
	}
	dbPath := filepath.Join(dir, "broker.db")
	db, err := storage.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE startup_refresh_configuration SET freshness_threshold_seconds=900 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "config.yaml")
	socketDir := filepath.Join(dir, "socket")
	if err := os.Mkdir(socketDir, 0o700); err != nil {
		t.Fatal(err)
	}
	socketPath := filepath.Join(socketDir, "operator.sock")
	config := fmt.Sprintf("webhook: {addresses: [127.0.0.1], port: %d, trusted_terminator: true}\n"+
		"api: {addresses: [127.0.0.1], port: %d, trusted_terminator: true}\n"+
		"database: {path: %q}\noperator: {socket_path: %q}\n"+
		"provider: {credentials_file: %q, redirect_uri: 'https://example.test/ui/connect/callback'}\n",
		ports[0], ports[1], dbPath, socketPath, credentials)
	for _, expected := range []int{900, 1200} {
		verbose := expected == 900
		configContent := config
		if verbose {
			configContent += "logging: {verbose: true}\n"
		}
		if err := os.WriteFile(configPath, []byte(configContent), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(binary, "--config", configPath, "serve")
		var diagnostics bytes.Buffer
		cmd.Stderr = &diagnostics
		cmd.Env = append(os.Environ(), "SMARTCAR_BROKER_SOCKET=/ignored", "SMARTCAR_BROKER_DATABASE=/ignored")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		stopped := false
		t.Cleanup(func() {
			if !stopped {
				_ = cmd.Process.Kill()
				<-done
			}
		})
		deadline := time.Now().Add(5 * time.Second)
		for {
			probe := exec.Command(binary, "--config", configPath, "status")
			out, err := probe.CombinedOutput()
			if err == nil && strings.Contains(string(out), fmt.Sprintf("Freshness: %d seconds", expected)) {
				break
			}
			select {
			case err := <-done:
				stopped = true
				t.Fatalf("daemon stopped before readiness: %v: %s", err, diagnostics.String())
			default:
			}
			if time.Now().After(deadline) {
				t.Fatalf("daemon or authorized CLI not ready: %v: %s", err, out)
			}
			time.Sleep(20 * time.Millisecond)
		}
		if expected == 900 {
			request, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/webhooks/smartcar?secret-sentinel", ports[0]), strings.NewReader("secret-sentinel"))
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Authorization", "secret-sentinel")
			response, err := http.DefaultClient.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			response.Body.Close()
			if response.StatusCode != http.StatusUnauthorized {
				t.Fatalf("unexpected webhook status: %d", response.StatusCode)
			}
			change := exec.Command(binary, "--config", configPath, "settings", "set", "--freshness", "1200")
			if out, err := change.CombinedOutput(); err != nil {
				t.Fatalf("update setting: %v: %s", err, out)
			}
		}
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			stopped = true
			if err != nil {
				t.Fatalf("daemon shutdown: %v: %s", err, diagnostics.String())
			}
		case <-time.After(5 * time.Second):
			t.Fatal("daemon shutdown timed out")
		}
		logs := diagnostics.String()
		if strings.Contains(logs, "debug:") != verbose || strings.Contains(logs, "secret-sentinel") || strings.Contains(logs, "dummy-secret") || strings.Contains(logs, "dummy-token") {
			t.Fatalf("unsafe or unexpected daemon diagnostics: %s", logs)
		}
		if verbose && (!strings.Contains(logs, "listeners ready") || !strings.Contains(logs, "webhook request") || !strings.Contains(logs, "401")) {
			t.Fatalf("missing runtime diagnostics: %s", logs)
		}
	}
}
