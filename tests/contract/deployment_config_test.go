//go:build linux

package contract_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeploymentConfigContract(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "broker")
	build := exec.Command("go", "build", "-o", binary, "../../cmd/smartcar-broker")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build unchanged broker: %v: %s", err, output)
	}
	socket := newFakeCLISocket(t, map[string]any{
		"ok": true, "status": map[string]any{"connectionState": "active", "freshnessThresholdSeconds": 300},
	})
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	run := func(content string, args []string, env ...string) (string, error) {
		t.Helper()
		if err := os.WriteFile(configPath, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(binary, args...)
		cmd.Env = append(os.Environ(), env...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	valid := fmt.Sprintf("operator:\n  socket_path: %q\n", socket)
	for _, args := range [][]string{
		{"--config", configPath, "status"},
		{"--config=" + configPath, "status"},
	} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			out, err := run(valid+"provider:\n  client_secret_file: /inaccessible/secret\n", args,
				"SMARTCAR_BROKER_SOCKET=/invalid/legacy.sock")
			if err != nil || !strings.Contains(out, "Connection: active") {
				t.Fatalf("selected YAML socket not used: %v: %s", err, out)
			}
		})
	}
	t.Run("selected missing file is reported", func(t *testing.T) {
		missing := filepath.Join(dir, "missing.yaml")
		cmd := exec.Command(binary, "--config", missing, "status")
		cmd.Env = append(os.Environ(), "SMARTCAR_BROKER_SOCKET="+socket)
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), missing) || strings.Contains(string(out), "Connection: active") {
			t.Fatalf("missing config was not reported safely: %v: %s", err, out)
		}
	})
	t.Run("structural failures do not fall back or disclose contents", func(t *testing.T) {
		for name, content := range map[string]string{
			"empty":        "",
			"unknown":      "secret-sentinel: secret-sentinel\n",
			"duplicate":    "operator:\n  socket_path: one\n  socket_path: two\n",
			"wrong type":   "operator:\n  socket_path: 123\n",
			"null":         "operator: null\n",
			"alias":        "operator: &x {}\napi: *x\n",
			"multiple":     "{}\n---\n{}\n",
			"explicit tag": "operator: !!map {}\n",
			"oversized":    strings.Repeat(" ", 1048577),
		} {
			t.Run(name, func(t *testing.T) {
				out, err := run(content, []string{"--config", configPath, "status"}, "SMARTCAR_BROKER_SOCKET="+socket)
				if err == nil || strings.Contains(out, "Connection: active") || strings.Contains(out, "secret-sentinel") {
					t.Fatalf("invalid config did not fail safely: %v: %s", err, out)
				}
			})
		}
	})
	t.Run("invalid argument does not connect", func(t *testing.T) {
		for _, args := range [][]string{
			{"--config"}, {"--config="}, {"--config", configPath, "--config", configPath, "status"},
			{"status", "--config", configPath},
		} {
			if out, err := run(valid, args, "SMARTCAR_BROKER_SOCKET="+socket); err == nil {
				t.Errorf("accepted invalid args %v: %s", args, out)
			}
		}
	})
	t.Run("service rejects missing configuration despite environment", func(t *testing.T) {
		out, err := run("{}", []string{"--config", configPath, "serve"},
			"SMARTCAR_BROKER_WEBHOOK_PORT=8443", "SMARTCAR_BROKER_API_PORT=8444")
		if err == nil || strings.Contains(out, "secret-sentinel") {
			t.Fatalf("invalid service config did not fail safely: %v: %s", err, out)
		}
	})
	t.Run("service fails safely when protected credentials are missing", func(t *testing.T) {
		content := fmt.Sprintf("webhook:\n  port: 8443\n  trusted_terminator: true\napi:\n  addresses: [127.0.0.1]\n  port: 8444\n  trusted_terminator: true\ndatabase:\n  path: %q\nprovider:\n  application_id_file: %q\n  client_secret_file: %q\n  management_token_file: %q\n  redirect_uri: https://example.test/ui/connect/callback\n",
			filepath.Join(dir, "broker.db"), filepath.Join(dir, "missing-app"), filepath.Join(dir, "missing-secret"), filepath.Join(dir, "missing-token"))
		out, err := run(content, []string{"--config", configPath, "serve"})
		if err == nil || strings.Contains(out, "secret-sentinel") {
			t.Fatalf("missing credentials did not fail safely: %v: %s", err, out)
		}
	})
}
