//go:build linux

package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"smartcar-broker/internal/broker"
)

func TestDaemonHTTPRouteSeparation(t *testing.T) {
	webhook, private := newHTTPHandlers(nil, "fixture-management-token", nil, nil)
	for _, tt := range []struct {
		handler http.Handler
		method  string
		path    string
		want    int
	}{
		{webhook, http.MethodGet, "/api/v1/vehicles", http.StatusNotFound},
		{webhook, http.MethodGet, "/ui", http.StatusNotFound},
		{webhook, http.MethodPost, "/webhooks/smartcar", http.StatusUnauthorized},
		{private, http.MethodPost, "/webhooks/smartcar", http.StatusNotFound},
		{private, http.MethodGet, "/api/v1/vehicles", http.StatusUnauthorized},
	} {
		response := httptest.NewRecorder()
		tt.handler.ServeHTTP(response, httptest.NewRequest(tt.method, tt.path, nil))
		if response.Code != tt.want {
			t.Errorf("%s %s: got %d, want %d", tt.method, tt.path, response.Code, tt.want)
		}
	}
}

func TestFileSecretsRequireProtectedRegularFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(path, []byte("example-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	ref, err := broker.ParseSecretReference("file:" + path)
	if err != nil {
		t.Fatal(err)
	}
	secret, err := (fileSecrets{}).ResolveSecret(context.Background(), ref)
	if err != nil || string(secret) != "example-secret" {
		t.Fatalf("cannot read protected secret: %v", err)
	}
	clear(secret)

	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := (fileSecrets{}).ResolveSecret(context.Background(), ref); err == nil {
		t.Fatal("accepted a secret readable by other users")
	}
	link := filepath.Join(t.TempDir(), "secret-link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	linkRef, err := broker.ParseSecretReference("file:" + link)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (fileSecrets{}).ResolveSecret(context.Background(), linkRef); err == nil {
		t.Fatal("accepted a symlink secret")
	}
}

func TestRunServerSeparatesRoutesAndShutsDown(t *testing.T) {
	dir := t.TempDir()
	socketDir := filepath.Join(dir, "socket")
	if err := os.Mkdir(socketDir, 0o700); err != nil {
		t.Fatal(err)
	}
	paths := make([]string, 3)
	for i := range paths {
		paths[i] = filepath.Join(dir, fmt.Sprintf("secret-%d", i))
		if err := os.WriteFile(paths[i], []byte("example-credential"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ports := make([]int, 2)
	leases := make([]net.Listener, 2)
	for i := range ports {
		var err error
		leases[i], err = net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		ports[i] = leases[i].Addr().(*net.TCPAddr).Port
	}
	for _, lease := range leases {
		lease.Close()
	}
	env := map[string]string{
		"SMARTCAR_BROKER_WEBHOOK_ADDRESSES":          "127.0.0.1",
		"SMARTCAR_BROKER_WEBHOOK_PORT":               fmt.Sprint(ports[0]),
		"SMARTCAR_BROKER_WEBHOOK_TRUSTED_TERMINATOR": "true",
		"SMARTCAR_BROKER_API_ADDRESSES":              "127.0.0.1",
		"SMARTCAR_BROKER_API_PORT":                   fmt.Sprint(ports[1]),
		"SMARTCAR_BROKER_API_TRUSTED_TERMINATOR":     "true",
		"SMARTCAR_BROKER_DATABASE":                   filepath.Join(dir, "broker.db"),
		"SMARTCAR_BROKER_SOCKET":                     filepath.Join(socketDir, "operator.sock"),
		"SMARTCAR_BROKER_APPLICATION_ID_FILE":        paths[0],
		"SMARTCAR_BROKER_CLIENT_SECRET_FILE":         paths[1],
		"SMARTCAR_BROKER_MANAGEMENT_TOKEN_FILE":      paths[2],
		"SMARTCAR_BROKER_REDIRECT_URI":               "https://127.0.0.1/ui/connect/callback",
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runServer(ctx, func(key string) string { return env[key] }) }()
	defer cancel()
	client := &http.Client{Timeout: time.Second}
	url := fmt.Sprintf("http://127.0.0.1:%d/api/v1/vehicles", ports[1])
	deadline := time.Now().Add(5 * time.Second)
	for {
		response, err := client.Get(url)
		if err == nil {
			response.Body.Close()
			if response.StatusCode != http.StatusUnauthorized {
				t.Fatalf("private API returned %d, want unauthorized", response.StatusCode)
			}
			break
		}
		select {
		case err := <-done:
			t.Fatalf("daemon stopped before serving: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon did not become ready: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	response, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/api/v1/vehicles", ports[0]))
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("public interface exposed API: %d", response.StatusCode)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("daemon shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("daemon did not shut down")
	}
}
