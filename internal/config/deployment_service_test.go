package config

import (
	"os"
	"strings"
	"testing"
)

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
