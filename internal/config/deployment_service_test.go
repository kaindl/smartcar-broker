package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeploymentLoadsServiceFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	data := `webhook:
  addresses: ["127.0.0.1", "::1"]
  port: 8443
  tls_cert_file: /tls/webhook.crt
  tls_key_file: /tls/webhook.key
api:
  addresses: ["::1"]
  port: 8444
  trusted_terminator: true
database: {path: /data/broker.db}
operator: {socket_path: /run/example.sock, group_id: 1234}
provider:
  application_id_file: /secrets/app
  client_secret_file: /secrets/client
  management_token_file: /secrets/management
  redirect_uri: https://example.test/ui/connect/callback
`
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	deployment, err := LoadDeployment(path)
	if err != nil {
		t.Fatal(err)
	}
	settings, err := deployment.ValidateService()
	if err != nil {
		t.Fatal(err)
	}
	if settings.Listeners.DefaultWebhookAllInterfaces || len(settings.Listeners.Webhook.Addresses) != 2 ||
		settings.Listeners.Webhook.Addresses[1] != "::1" || settings.Listeners.Webhook.Port != 8443 ||
		settings.Listeners.Webhook.TLSCertFile != "/tls/webhook.crt" || settings.Listeners.Webhook.TLSKeyFile != "/tls/webhook.key" ||
		len(settings.Listeners.API.Addresses) != 1 || settings.Listeners.API.Addresses[0] != "::1" ||
		settings.Listeners.API.Port != 8444 || !settings.Listeners.API.TrustedTerminator ||
		settings.Database != "/data/broker.db" || settings.Socket != "/run/example.sock" || settings.GroupID != 1234 ||
		settings.References[0].String() != "file:/secrets/app" || settings.References[1].String() != "file:/secrets/client" ||
		settings.References[2].String() != "file:/secrets/management" || settings.RedirectURI.String() != "https://example.test/ui/connect/callback" {
		t.Fatalf("deployment field mapping failed: %+v", settings)
	}
}

func TestDeploymentServiceValidation(t *testing.T) {
	d := Deployment{
		Webhook: DeploymentListener{Port: 8443, TrustedTerminator: true},
		API:     DeploymentListener{Addresses: []string{"127.0.0.1"}, Port: 8444, TrustedTerminator: true},
	}
	d.Database.Path = "/tmp/broker.db"
	d.Provider.ApplicationIDFile = "/tmp/app"
	d.Provider.ClientSecretFile = "/tmp/secret"
	d.Provider.ManagementTokenFile = "/tmp/token"
	d.Provider.RedirectURI = "https://example.test/ui/connect/callback"
	result, err := d.ValidateService()
	if err != nil || result.GroupID != os.Getgid() || result.Socket != DefaultSocketPath || !result.Listeners.DefaultWebhookAllInterfaces {
		t.Fatalf("valid service defaults: %+v %v", result, err)
	}
	for _, invalid := range []func(*Deployment){
		func(d *Deployment) { d.Webhook.Port = 0 },
		func(d *Deployment) { d.API.Addresses = []string{"secret-sentinel"} },
		func(d *Deployment) { d.Database.Path = "" },
		func(d *Deployment) { d.Provider.ClientSecretFile = "relative" },
		func(d *Deployment) { d.Provider.RedirectURI = "https://example.test/ui/connect/callback?" },
	} {
		copy := d
		invalid(&copy)
		_, err := copy.ValidateService()
		if err == nil || strings.Contains(err.Error(), "secret-sentinel") {
			t.Fatalf("invalid or unsafe service result: %v", err)
		}
	}
}

func TestDeploymentSocketValidation(t *testing.T) {
	var d Deployment
	path, err := d.SocketPath()
	if err != nil || path != DefaultSocketPath {
		t.Fatalf("default socket: %q, %v", path, err)
	}
	for _, path := range []string{"", "a\x00b", "/" + strings.Repeat("x", 108)} {
		d.Operator.SocketPath = &path
		if _, err := d.SocketPath(); err == nil {
			t.Fatalf("accepted invalid socket path")
		}
	}
}
