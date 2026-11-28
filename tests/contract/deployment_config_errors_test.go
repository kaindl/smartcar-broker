//go:build linux

package contract_test

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDeploymentInvalidConfigurationPreventsAction(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "broker")
	if out, err := exec.Command("go", "build", "-o", binary, "../../cmd/smartcar-broker").CombinedOutput(); err != nil {
		t.Fatalf("build broker: %v: %s", err, out)
	}
	socket := filepath.Join(dir, "operator.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	database := filepath.Join(dir, "must-not-exist.db")
	config := filepath.Join(dir, "config.yaml")
	data := fmt.Sprintf("operator: {socket_path: %q, secret-sentinel: sensitive}\ndatabase: {path: %q}\n", socket, database)
	if err := os.WriteFile(config, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"status", "serve"} {
		t.Run(mode, func(t *testing.T) {
			cmd := exec.Command(binary, "--config", config, mode)
			cmd.Env = append(os.Environ(), "SMARTCAR_BROKER_SOCKET="+socket, "SMARTCAR_BROKER_DATABASE="+database)
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), config) || !strings.Contains(string(out), "unknown") ||
				strings.Contains(string(out), "secret-sentinel") || strings.Contains(string(out), "sensitive") {
				t.Fatalf("unsafe configuration failure: %v: %s", err, out)
			}
		})
	}
	if _, err := os.Stat(database); !os.IsNotExist(err) {
		t.Fatalf("invalid configuration opened the database: %v", err)
	}
	if err := listener.SetDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	conn, err := listener.AcceptUnix()
	if err == nil {
		conn.Close()
		t.Fatal("invalid configuration connected to the socket")
	}
	var netErr net.Error
	if !errors.As(err, &netErr) || !netErr.Timeout() {
		t.Fatalf("unexpected socket accept error: %v", err)
	}
}
