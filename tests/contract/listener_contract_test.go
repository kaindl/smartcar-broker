package contract_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"smartcar-broker/internal/config"
	"smartcar-broker/internal/server"
)

func TestListenerConfigurationDefaultsAndIndependentSettings(t *testing.T) {
	listeners, err := config.NormalizeListeners(
		config.Listener{Port: 8443, TLSCertFile: "webhook.crt", TLSKeyFile: "webhook.key"},
		config.Listener{Addresses: []string{"127.0.0.1", "::1"}, Port: 9443, TLSCertFile: "api.crt", TLSKeyFile: "api.key"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(listeners.Webhook.Addresses) != 2 || listeners.Webhook.Addresses[0] != "0.0.0.0" || listeners.Webhook.Addresses[1] != "::" {
		t.Fatalf("unexpected all-interface defaults: %#v", listeners.Webhook.Addresses)
	}
	if len(listeners.API.Addresses) != 2 || listeners.API.Port != 9443 || listeners.Webhook.Port != 8443 ||
		listeners.API.TLSCertFile != "api.crt" || listeners.Webhook.TLSCertFile != "webhook.crt" {
		t.Fatalf("listener settings were not independent: %#v", listeners)
	}
}

func TestListenerConfigurationRejectsUnsafeOrIncompleteSettings(t *testing.T) {
	validWebhook := config.Listener{Port: 8443, TLSCertFile: "webhook.crt", TLSKeyFile: "webhook.key"}
	validAPI := config.Listener{Addresses: []string{"127.0.0.1"}, Port: 9443, TLSCertFile: "api.crt", TLSKeyFile: "api.key"}
	tests := []struct {
		name    string
		webhook config.Listener
		api     config.Listener
	}{
		{"missing private address", validWebhook, config.Listener{Port: 9443, TLSCertFile: "api.crt", TLSKeyFile: "api.key"}},
		{"wildcard private address", validWebhook, config.Listener{Addresses: []string{"0.0.0.0"}, Port: 9443, TLSCertFile: "api.crt", TLSKeyFile: "api.key"}},
		{"missing TLS or terminator", config.Listener{Port: 8443}, validAPI},
		{"partial certificate", config.Listener{Port: 8443, TLSCertFile: "webhook.crt"}, validAPI},
		{"invalid address", validWebhook, config.Listener{Addresses: []string{"not-an-ip"}, Port: 9443, TLSCertFile: "api.crt", TLSKeyFile: "api.key"}},
		{"invalid port", validWebhook, config.Listener{Addresses: []string{"127.0.0.1"}, Port: -1, TLSCertFile: "api.crt", TLSKeyFile: "api.key"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := config.NormalizeListeners(tt.webhook, tt.api); err == nil {
				t.Fatal("invalid configuration was accepted")
			}
		})
	}
}

func TestListenerConfigurationAcceptsExplicitTrustedTermination(t *testing.T) {
	_, err := config.NormalizeListeners(
		config.Listener{Addresses: []string{"127.0.0.1"}, Port: 8080, TrustedTerminator: true},
		config.Listener{Addresses: []string{"::1"}, Port: 8081, TrustedTerminator: true},
	)
	if err != nil {
		t.Fatal(err)
	}
}

func TestListenerBindingFailureClosesPreviouslyBoundAddresses(t *testing.T) {
	occupied, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	available, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	webhookPort := available.Addr().(*net.TCPAddr).Port
	if err := available.Close(); err != nil {
		t.Fatal(err)
	}
	listeners, err := config.NormalizeListeners(
		config.Listener{Addresses: []string{"127.0.0.1"}, Port: webhookPort, TrustedTerminator: true},
		config.Listener{Addresses: []string{"127.0.0.1"}, Port: occupied.Addr().(*net.TCPAddr).Port, TrustedTerminator: true},
	)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := server.BindListeners(listeners)
	if err == nil {
		bound.Close()
		t.Fatal("binding succeeded despite an occupied API address")
	}
	rebound, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", webhookPort))
	if err != nil {
		t.Fatalf("failed startup left webhook listener open: %v", err)
	}
	rebound.Close()
}

func TestListenerBindsExplicitIPv4AndIPv6(t *testing.T) {
	probe, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback is unavailable: %v", err)
	}
	probe.Close()
	webPort := listenerFreePort(t)
	apiPort := listenerFreePort(t)
	if webPort == apiPort {
		t.Skip("could not reserve distinct ports")
	}
	listeners, err := config.NormalizeListeners(
		config.Listener{Addresses: []string{"127.0.0.1", "::1"}, Port: webPort, TrustedTerminator: true},
		config.Listener{Addresses: []string{"127.0.0.1", "::1"}, Port: apiPort, TrustedTerminator: true},
	)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := server.BindListeners(listeners)
	if err != nil {
		t.Fatal(err)
	}
	defer bound.Close()
	if len(bound.Webhook) != 2 || len(bound.API) != 2 {
		t.Fatalf("not all addresses were bound: webhook=%d API=%d", len(bound.Webhook), len(bound.API))
	}
	for _, address := range []string{
		fmt.Sprintf("127.0.0.1:%d", webPort), fmt.Sprintf("[::1]:%d", webPort),
		fmt.Sprintf("127.0.0.1:%d", apiPort), fmt.Sprintf("[::1]:%d", apiPort),
	} {
		conn, err := net.DialTimeout("tcp", address, time.Second)
		if err != nil {
			t.Errorf("cannot connect to %s: %v", address, err)
			continue
		}
		conn.Close()
	}
}

func TestListenerGroupsPresentIndependentCertificates(t *testing.T) {
	webCert, webKey, webPEM := listenerTestCertificate(t, "webhook.test")
	apiCert, apiKey, apiPEM := listenerTestCertificate(t, "api.test")
	webPort := listenerFreePort(t)
	apiPort := listenerFreePort(t)
	if webPort == apiPort {
		t.Skip("could not reserve distinct ports")
	}
	listeners, err := config.NormalizeListeners(
		config.Listener{Addresses: []string{"127.0.0.1"}, Port: webPort, TLSCertFile: webCert, TLSKeyFile: webKey},
		config.Listener{Addresses: []string{"127.0.0.1"}, Port: apiPort, TLSCertFile: apiCert, TLSKeyFile: apiKey},
	)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := server.BindListeners(listeners)
	if err != nil {
		t.Fatal(err)
	}
	defer bound.Close()
	for _, listener := range append(bound.Webhook, bound.API...) {
		go func(listener net.Listener) {
			conn, err := listener.Accept()
			if err == nil {
				defer conn.Close()
				if tlsConn, ok := conn.(*tls.Conn); ok {
					_ = tlsConn.Handshake()
				}
			}
		}(listener)
	}
	for _, test := range []struct {
		port int
		name string
		cert []byte
	}{
		{webPort, "webhook.test", webPEM},
		{apiPort, "api.test", apiPEM},
	} {
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(test.cert) {
			t.Fatal("cannot load test certificate")
		}
		conn, err := tls.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", test.port), &tls.Config{
			RootCAs: roots, ServerName: test.name, MinVersion: tls.VersionTLS12,
		})
		if err != nil {
			t.Fatalf("%s listener presented the wrong certificate: %v", test.name, err)
		}
		conn.Close()
	}
}

func listenerFreePort(t *testing.T) int {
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

func listenerTestCertificate(t *testing.T, name string) (string, string, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath, certPEM
}
