package server

import (
	"net"
	"strings"
	"testing"

	"smartcar-broker/internal/config"
)

func TestBindListenersNamesConfigurationFieldsWithoutValues(t *testing.T) {
	occupied, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	port := occupied.Addr().(*net.TCPAddr).Port
	valid := config.Listener{Addresses: []string{"127.0.0.1"}, Port: port, TrustedTerminator: true}
	free, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	freePort := free.Addr().(*net.TCPAddr).Port
	if err := free.Close(); err != nil {
		t.Fatal(err)
	}
	freeListener := valid
	freeListener.Port = freePort
	for _, tt := range []struct {
		name       string
		webhook    config.Listener
		api        config.Listener
		wantFields []string
	}{
		{"webhook certificate", config.Listener{Addresses: valid.Addresses, Port: port, TLSCertFile: "/secret-sentinel", TLSKeyFile: "/secret-key"}, valid, []string{"webhook.tls_cert_file", "webhook.tls_key_file"}},
		{"api certificate", valid, config.Listener{Addresses: valid.Addresses, Port: port, TLSCertFile: "/secret-sentinel", TLSKeyFile: "/secret-key"}, []string{"api.tls_cert_file", "api.tls_key_file"}},
		{"webhook bind", valid, valid, []string{"webhook.addresses", "webhook.port"}},
		{"api bind", freeListener, valid, []string{"api.addresses", "api.port"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := BindListeners(config.Listeners{Webhook: tt.webhook, API: tt.api})
			if err == nil {
				t.Fatal("expected listener failure")
			}
			for _, field := range tt.wantFields {
				if !strings.Contains(err.Error(), field) {
					t.Errorf("missing %s in %q", field, err)
				}
			}
			if strings.Contains(err.Error(), "secret-sentinel") || strings.Contains(err.Error(), "127.0.0.1") {
				t.Fatalf("diagnostic disclosed configured values: %v", err)
			}
			if tt.name == "api bind" {
				probe, err := net.Listen("tcp4", free.Addr().String())
				if err != nil {
					t.Fatalf("webhook listener remained open: %v", err)
				}
				probe.Close()
			}
		})
	}
}
