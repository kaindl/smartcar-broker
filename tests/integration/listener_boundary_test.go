package integration_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"testing"
	"time"

	"smartcar-broker/internal/config"
	"smartcar-broker/internal/server"
)

func TestListenerGroupsKeepWebhookAndPrivateHandlersSeparate(t *testing.T) {
	webPort := availableListenerPort(t)
	apiPort := availableListenerPort(t)
	if webPort == apiPort {
		t.Skip("could not select distinct ports")
	}
	listeners, err := config.NormalizeListeners(
		config.Listener{Addresses: []string{"127.0.0.1"}, Port: webPort, TrustedTerminator: true},
		config.Listener{Addresses: []string{"127.0.0.1"}, Port: apiPort, TrustedTerminator: true},
	)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := server.BindListeners(listeners)
	if err != nil {
		t.Fatal(err)
	}
	webhook := http.NewServeMux()
	webhook.HandleFunc("POST /webhooks/smartcar", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	})
	private := http.NewServeMux()
	private.HandleFunc("GET /api/v1/vehicles", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	private.HandleFunc("GET /ui", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx, bound, webhook, private) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("shutdown listeners: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("listener shutdown timed out")
		}
	}()
	client := &http.Client{Timeout: 2 * time.Second}
	for _, tt := range []struct {
		port   int
		method string
		path   string
		want   int
	}{
		{webPort, http.MethodPost, "/webhooks/smartcar", http.StatusAccepted},
		{webPort, http.MethodGet, "/api/v1/vehicles", http.StatusNotFound},
		{webPort, http.MethodGet, "/ui", http.StatusNotFound},
		{apiPort, http.MethodPost, "/webhooks/smartcar", http.StatusNotFound},
		{apiPort, http.MethodGet, "/api/v1/vehicles", http.StatusUnauthorized},
		{apiPort, http.MethodGet, "/ui", http.StatusUnauthorized},
	} {
		url := fmt.Sprintf("http://127.0.0.1:%d%s", tt.port, tt.path)
		request, err := http.NewRequest(tt.method, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatalf("%s %s: %v", tt.method, url, err)
		}
		io.Copy(io.Discard, response.Body)
		response.Body.Close()
		if response.StatusCode != tt.want {
			t.Errorf("%s %s: got %d, want %d", tt.method, url, response.StatusCode, tt.want)
		}
	}
	target, err := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", apiPort))
	if err != nil {
		t.Fatal(err)
	}
	terminator := httptest.NewTLSServer(httputil.NewSingleHostReverseProxy(target))
	defer terminator.Close()
	response, err := terminator.Client().Get(terminator.URL + "/ui")
	if err != nil {
		t.Fatalf("private UI was not reachable through the trusted TLS terminator: %v", err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("private UI through terminator returned %d, want unauthorized", response.StatusCode)
	}
}

func TestListenerGroupsRejectPlaintextWithoutTrustedTerminator(t *testing.T) {
	_, err := config.NormalizeListeners(
		config.Listener{Addresses: []string{"127.0.0.1"}, Port: 8080},
		config.Listener{Addresses: []string{"127.0.0.1"}, Port: 8081, TrustedTerminator: true},
	)
	if err == nil {
		t.Fatal("plaintext webhook listener accepted without an explicitly configured trusted terminator")
	}
}

func TestListenerStartupFailureDoesNotServePartialGroup(t *testing.T) {
	occupied, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	webPort := availableListenerPort(t)
	listeners, err := config.NormalizeListeners(
		config.Listener{Addresses: []string{"127.0.0.1"}, Port: webPort, TrustedTerminator: true},
		config.Listener{Addresses: []string{"127.0.0.1"}, Port: occupied.Addr().(*net.TCPAddr).Port, TrustedTerminator: true},
	)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := server.BindListeners(listeners)
	if err == nil {
		bound.Close()
		t.Fatal("startup succeeded after an API bind failure")
	}
	conn, err := net.DialTimeout("tcp4", fmt.Sprintf("127.0.0.1:%d", webPort), time.Second)
	if err == nil {
		conn.Close()
		t.Fatal("webhook remained reachable after failed startup")
	}
	var opErr *net.OpError
	if !errors.As(err, &opErr) {
		t.Fatalf("unexpected connection failure: %v", err)
	}
}

func availableListenerPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}
