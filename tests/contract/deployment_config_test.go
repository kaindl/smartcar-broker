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

func TestDeploymentConfigContract(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "broker")
	build := exec.Command("go", "build", "-o", binary, "../../cmd/smartcar-broker")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build broker: %v: %s", err, output)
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
	t.Run("verbose CLI diagnostics are optional and safe", func(t *testing.T) {
		for _, enabled := range []bool{false, true} {
			content := valid
			if enabled {
				content += "logging: {verbose: true}\n"
			}
			if err := os.WriteFile(configPath, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(binary, "--config", configPath, "status")
			var stderr strings.Builder
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil || !strings.Contains(string(out), "Connection: active") {
				t.Fatalf("status failed: %v: %s", err, stderr.String())
			}
			if strings.Contains(stderr.String(), "debug:") != enabled {
				t.Fatalf("verbose=%t: unexpected diagnostics %q", enabled, stderr.String())
			}
		}
		out, err := run(valid+"logging: {verbose: 'true'}\n", []string{"--config", configPath, "status"})
		if err == nil || !strings.Contains(out, "logging.verbose") {
			t.Fatalf("invalid verbose setting accepted: %v: %s", err, out)
		}
		if err := os.WriteFile(configPath, []byte(valid+"logging: {verbose: true}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(binary, "--config", configPath, "vehicles", "register", "secret-sentinel")
		var stderr strings.Builder
		cmd.Stderr = &stderr
		if _, err := cmd.Output(); err != nil || strings.Contains(stderr.String(), "secret-sentinel") {
			t.Fatalf("CLI diagnostics leaked an argument or failed: %v: %s", err, stderr.String())
		}
	})
	t.Run("help describes commands without loading configuration", func(t *testing.T) {
		missing := filepath.Join(dir, "help-missing.yaml")
		for _, args := range [][]string{{"--help"}, {"--config", missing, "--help"}, {"--config=" + missing, "--help"}} {
			cmd := exec.Command(binary, args...)
			var stderr strings.Builder
			cmd.Stderr = &stderr
			output, err := cmd.Output()
			if err != nil || stderr.Len() != 0 {
				t.Fatalf("help %v failed: %v: %s", args, err, stderr.String())
			}
			for _, text := range []string{
				"Usage:", "--help", "--config", "/etc/smartcar-broker/config.yaml",
				"serve", "status", "operator init", "vehicles list", "vehicles register",
				"vehicles unregister", "vehicles cleanup", "tokens list", "tokens create --label",
				"tokens revoke", "settings set --freshness", "operator UI",
			} {
				if !strings.Contains(string(output), text) {
					t.Errorf("help %v does not describe %q", args, text)
				}
			}
		}
	})
	for _, args := range [][]string{
		{"--config", configPath, "status"},
		{"--config=" + configPath, "status"},
	} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			out, err := run(valid+"provider:\n  credentials_file: /inaccessible/secret\n", args,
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
	t.Run("unreadable selected file is reported", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root can read files regardless of permissions")
		}
		path := filepath.Join(dir, "unreadable.yaml")
		if err := os.WriteFile(path, []byte(valid), 0o000); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(binary, "--config", path, "status")
		cmd.Env = append(os.Environ(), "SMARTCAR_BROKER_SOCKET="+socket)
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), path) || strings.Contains(string(out), "Connection: active") {
			t.Fatalf("unreadable config was not reported safely: %v: %s", err, out)
		}
	})
	t.Run("default config is selected when omitted", func(t *testing.T) {
		const defaultPath = "/etc/smartcar-broker/config.yaml"
		if _, err := os.Stat(defaultPath); err == nil {
			t.Skip("host has a default configuration; do not alter it for this test")
		} else if !os.IsNotExist(err) {
			t.Skipf("cannot safely determine default configuration state: %v", err)
		}
		for _, mode := range []string{"status", "serve"} {
			cmd := exec.Command(binary, mode)
			cmd.Env = append(os.Environ(), "SMARTCAR_BROKER_SOCKET="+socket)
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), defaultPath) || strings.Contains(string(out), "Connection: active") {
				t.Fatalf("default configuration selection for %s failed: %v: %s", mode, err, out)
			}
		}
	})
	t.Run("relative config path uses working directory", func(t *testing.T) {
		if err := os.WriteFile(configPath, []byte(valid), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(binary, "--config=config.yaml", "status")
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "Connection: active") {
			t.Fatalf("relative configuration selection failed: %v: %s", err, out)
		}
	})
	t.Run("structural failures do not fall back or disclose contents", func(t *testing.T) {
		for name, content := range map[string]string{
			"empty":             "",
			"unknown":           "secret-sentinel: secret-sentinel\n",
			"nested unknown":    "operator:\n  secret-sentinel: value\n",
			"duplicate":         "operator:\n  socket_path: one\n  socket_path: two\n",
			"duplicate section": "operator: {}\noperator: {}\n",
			"wrong type":        "operator:\n  socket_path: 123\n",
			"null":              "operator: null\n",
			"merge":             "operator: {<<: {socket_path: test}}\n",
			"alias":             "operator: &x {}\napi: *x\n",
			"multiple":          "{}\n---\n{}\n",
			"explicit tag":      "operator: !!map {}\n",
			"boolean spelling":  "api: {trusted_terminator: TRUE}\n",
			"quoted port":       "api: {port: '8443'}\n",
			"hex port":          "api: {port: 0x123}\n",
			"overflow":          "operator: {group_id: 999999999999999999999999}\n",
			"invalid socket":    "operator: {socket_path: ''}\n",
			"oversized":         strings.Repeat(" ", 1048577),
		} {
			t.Run(name, func(t *testing.T) {
				out, err := run(content, []string{"--config", configPath, "status"}, "SMARTCAR_BROKER_SOCKET="+socket)
				if err == nil || strings.Contains(out, "Connection: active") || strings.Contains(out, "secret-sentinel") {
					t.Fatalf("invalid config did not fail safely: %v: %s", err, out)
				}
			})
		}
	})
	t.Run("CLI ignores service semantics", func(t *testing.T) {
		out, err := run(valid+"api: {port: 99999}\nprovider: {redirect_uri: bad, credentials_file: /inaccessible}\n",
			[]string{"--config", configPath, "status"})
		if err != nil || !strings.Contains(out, "Connection: active") {
			t.Fatalf("CLI rejected typed service-only settings: %v: %s", err, out)
		}
	})
	t.Run("omitted socket does not use legacy environment", func(t *testing.T) {
		if _, err := os.Lstat("/run/smartcar-broker/operator.sock"); err == nil {
			t.Skip("host has a default operator socket; do not contact it in this test")
		} else if !os.IsNotExist(err) {
			t.Skipf("cannot safely determine default socket state: %v", err)
		}
		out, err := run("{}", []string{"--config", configPath, "status"}, "SMARTCAR_BROKER_SOCKET="+socket)
		if err == nil || !strings.Contains(out, "cannot connect to operator socket") || strings.Contains(out, "Connection: active") {
			t.Fatalf("omitted socket used legacy environment: %v: %s", err, out)
		}
	})
	t.Run("size limit is inclusive", func(t *testing.T) {
		content := valid + "#" + strings.Repeat("x", 1048576-len(valid)-1)
		out, err := run(content, []string{"--config", configPath, "status"})
		if err != nil || !strings.Contains(out, "Connection: active") {
			t.Fatalf("maximum-sized config rejected: %v: %s", err, out)
		}
	})
	t.Run("invalid command precedes file access", func(t *testing.T) {
		cmd := exec.Command(binary, "--config", filepath.Join(dir, "missing.yaml"), "not-a-command")
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), "command") || strings.Contains(string(out), "cannot open") {
			t.Fatalf("invalid command consulted config: %v: %s", err, out)
		}
	})
	t.Run("connect does not load selected file", func(t *testing.T) {
		cmd := exec.Command(binary, "--config", filepath.Join(dir, "missing.yaml"), "connect")
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), "operator UI") || strings.Contains(string(out), "cannot open") {
			t.Fatalf("connect did not return UI diagnostic: %v: %s", err, out)
		}
	})
	t.Run("socket failures identify config without exposing socket value", func(t *testing.T) {
		socketPath := filepath.Join(dir, "secret-sentinel.sock")
		out, err := run(fmt.Sprintf("operator: {socket_path: %q}\n", socketPath), []string{"--config", configPath, "status"})
		if err == nil || !strings.Contains(out, configPath) || !strings.Contains(out, "operator.socket_path") || strings.Contains(out, "secret-sentinel") {
			t.Fatalf("socket failure was not safely diagnosed: %v: %s", err, out)
		}
	})
	t.Run("invalid config never connects", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "operator.sock")
		listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		out, err := run(fmt.Sprintf("operator: {socket_path: %q, unknown: value}\n", path), []string{"--config", configPath, "status"})
		if err == nil || !strings.Contains(out, "unknown") {
			t.Fatalf("invalid config accepted: %v: %s", err, out)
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
			t.Fatalf("unexpected accept error: %v", err)
		}
	})
	t.Run("readable config permissions are not enforced", func(t *testing.T) {
		if err := os.WriteFile(configPath, []byte(valid), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(configPath, 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(binary, "--config", configPath, "status")
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "Connection: active") {
			t.Fatalf("readable config rejected because of permissions: %v: %s", err, out)
		}
	})
	t.Run("invalid argument does not connect", func(t *testing.T) {
		for _, args := range [][]string{
			{"--config"}, {"--config="}, {"--config", configPath, "--config", configPath, "status"},
			{"--config", "--help"}, {"--config=" + configPath, "--config=" + configPath, "status"},
			{"status", "--config", configPath}, {"serve", "extra"},
		} {
			if out, err := run(valid, args, "SMARTCAR_BROKER_SOCKET="+socket); err == nil {
				t.Errorf("accepted invalid args %v: %s", args, out)
			}
		}
	})
	t.Run("service rejects missing configuration despite environment", func(t *testing.T) {
		out, err := run("{}", []string{"--config", configPath, "serve"},
			"SMARTCAR_BROKER_WEBHOOK_PORT=8443", "SMARTCAR_BROKER_API_PORT=8444")
		if err == nil || !strings.Contains(out, "api.addresses") || strings.Contains(out, "secret-sentinel") {
			t.Fatalf("invalid service config did not fail safely: %v: %s", err, out)
		}
	})
	t.Run("service semantic errors precede side effects", func(t *testing.T) {
		fixture := t.TempDir()
		db := filepath.Join(fixture, "must-not-exist.db")
		webhook := "webhook: {port: 8443, trusted_terminator: true}\n"
		api := "api: {addresses: [127.0.0.1], port: 8444, trusted_terminator: true}\n"
		database := fmt.Sprintf("database: {path: %q}\n", db)
		provider := "provider: {credentials_file: /a, redirect_uri: 'https://example.test/ui/connect/callback'}\n"
		tests := map[string]struct{ content, field string }{
			"missing webhook port":     {"webhook: {trusted_terminator: true}\n" + api + database + provider, "webhook.port"},
			"port out of range":        {"webhook: {port: 65536, trusted_terminator: true}\n" + api + database + provider, "webhook.port"},
			"invalid listener address": {"webhook: {port: 8443, addresses: [secret-sentinel], trusted_terminator: true}\n" + api + database + provider, "webhook.addresses"},
			"multicast":                {"webhook: {port: 8443, addresses: [224.0.0.1], trusted_terminator: true}\n" + api + database + provider, "webhook.addresses"},
			"duplicate address":        {webhook + "api: {addresses: [127.0.0.1, 127.0.0.1], port: 8444, trusted_terminator: true}\n" + database + provider, "api.addresses"},
			"wildcard API":             {webhook + "api: {addresses: [0.0.0.0], port: 8444, trusted_terminator: true}\n" + database + provider, "api.addresses"},
			"missing API address":      {webhook + "api: {port: 8444, trusted_terminator: true}\n" + database + provider, "api.addresses"},
			"incomplete TLS":           {"webhook: {port: 8443, tls_cert_file: cert}\n" + api + database + provider, "webhook.tls_key_file"},
			"ambiguous TLS":            {"webhook: {port: 8443, tls_cert_file: cert, tls_key_file: key, trusted_terminator: true}\n" + api + database + provider, "webhook.trusted_terminator"},
			"empty TLS key":            {"webhook: {port: 8443, tls_key_file: ''}\n" + api + database + provider, "webhook.tls_key_file"},
			"missing database":         {webhook + api + provider, "database.path"},
			"relative credential":      {webhook + api + database + "provider: {credentials_file: relative, redirect_uri: 'https://example.test/ui/connect/callback'}\n", "provider.credentials_file"},
			"redirect query":           {webhook + api + database + "provider: {credentials_file: /a, redirect_uri: 'https://example.test/ui/connect/callback?secret-sentinel'}\n", "provider.redirect_uri"},
		}
		for name, test := range tests {
			t.Run(name, func(t *testing.T) {
				out, err := run(test.content, []string{"--config", configPath, "serve"})
				if err == nil || !strings.Contains(out, test.field) || strings.Contains(out, "secret-sentinel") {
					t.Fatalf("semantic validation failed unsafely or too late: %v: %s", err, out)
				}
				if _, err := os.Stat(db); !os.IsNotExist(err) {
					t.Fatalf("database created for invalid configuration: %v", err)
				}
			})
		}
	})
	t.Run("legacy environment cannot supplement missing settings", func(t *testing.T) {
		webhook := "webhook: {port: 8443, trusted_terminator: true}\n"
		api := "api: {addresses: [127.0.0.1], port: 8444, trusted_terminator: true}\n"
		database := fmt.Sprintf("database: {path: %q}\n", filepath.Join(dir, "environment-must-not-create.db"))
		provider := "provider: {credentials_file: /a, redirect_uri: 'https://example.test/ui/connect/callback'}\n"
		legacy := []string{
			"SMARTCAR_BROKER_WEBHOOK_PORT=8443", "SMARTCAR_BROKER_WEBHOOK_TRUSTED_TERMINATOR=true",
			"SMARTCAR_BROKER_API_ADDRESSES=127.0.0.1", "SMARTCAR_BROKER_API_PORT=8444", "SMARTCAR_BROKER_API_TRUSTED_TERMINATOR=true",
			"SMARTCAR_BROKER_DATABASE=/tmp/ignored", "SMARTCAR_BROKER_APPLICATION_ID_FILE=/a",
			"SMARTCAR_BROKER_CLIENT_SECRET_FILE=/b", "SMARTCAR_BROKER_MANAGEMENT_TOKEN_FILE=/c",
			"SMARTCAR_BROKER_REDIRECT_URI=https://example.test/ui/connect/callback",
		}
		for name, test := range map[string]struct{ content, field string }{
			"webhook":  {api + database + provider, "webhook.port"},
			"api":      {webhook + database + provider, "api.addresses"},
			"database": {webhook + api + provider, "database.path"},
			"provider": {webhook + api + database, "provider.credentials_file"},
		} {
			t.Run(name, func(t *testing.T) {
				out, err := run(test.content, []string{"--config", configPath, "serve"}, legacy...)
				if err == nil || !strings.Contains(out, test.field) || strings.Contains(out, "cannot open protected secret file") {
					t.Fatalf("missing %s was supplied from environment: %v: %s", name, err, out)
				}
			})
		}
	})
	t.Run("service fails safely when protected credentials are missing", func(t *testing.T) {
		content := fmt.Sprintf("webhook:\n  port: 8443\n  trusted_terminator: true\napi:\n  addresses: [127.0.0.1]\n  port: 8444\n  trusted_terminator: true\ndatabase:\n  path: %q\nprovider:\n  credentials_file: %q\n  redirect_uri: https://example.test/ui/connect/callback\n",
			filepath.Join(dir, "broker.db"), filepath.Join(dir, "missing-credentials"))
		out, err := run(content, []string{"--config", configPath, "serve"})
		if err == nil || !strings.Contains(out, "provider.credentials_file") || strings.Contains(out, "secret-sentinel") {
			t.Fatalf("missing credentials did not fail safely: %v: %s", err, out)
		}
	})
	t.Run("protected credential file is validated before startup", func(t *testing.T) {
		for _, failure := range []string{"missing", "directory", "insecure", "unreadable", "empty", "malformed", "oversized", "symlink"} {
			t.Run(failure, func(t *testing.T) {
				if failure == "unreadable" && os.Geteuid() == 0 {
					t.Skip("root can read files regardless of owner read permission")
				}
				fixture := t.TempDir()
				target := filepath.Join(fixture, "credentials.yaml")
				switch failure {
				case "directory":
					if err := os.Mkdir(target, 0o700); err != nil {
						t.Fatal(err)
					}
				case "insecure":
					if err := os.WriteFile(target, []byte("secret-sentinel"), 0o644); err != nil {
						t.Fatal(err)
					}
				case "unreadable":
					if err := os.WriteFile(target, []byte("secret-sentinel"), 0o000); err != nil {
						t.Fatal(err)
					}
				case "empty", "malformed", "oversized":
					value := ""
					if failure == "malformed" {
						value = "client_secret: [secret-sentinel"
					} else if failure == "oversized" {
						value = "secret-sentinel" + strings.Repeat("x", 32768)
					}
					if err := os.WriteFile(target, []byte(value), 0o600); err != nil {
						t.Fatal(err)
					}
				case "symlink":
					other := filepath.Join(fixture, "other")
					if err := os.WriteFile(other, []byte("application_id: app\nclient_secret: secret\nmanagement_token: token\n"), 0o600); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(other, target); err != nil {
						t.Fatal(err)
					}
				}
				db := filepath.Join(fixture, "must-not-exist.db")
				content := fmt.Sprintf("webhook: {port: 8443, trusted_terminator: true}\n"+
					"api: {addresses: [127.0.0.1], port: 8444, trusted_terminator: true}\n"+
					"database: {path: %q}\nprovider: {credentials_file: %q, redirect_uri: 'https://example.test/ui/connect/callback'}\n",
					db, target)
				out, err := run(content, []string{"--config", configPath, "serve"})
				if err == nil || !strings.Contains(out, "provider.credentials_file") || strings.Contains(out, "secret-sentinel") || strings.Contains(out, target) {
					t.Fatalf("credential failure not safely reported: %v: %s", err, out)
				}
				if _, err := os.Stat(db); !os.IsNotExist(err) {
					t.Fatalf("database created before credential validation: %v", err)
				}
			})
		}
	})
}
