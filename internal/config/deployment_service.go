package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"smartcar-broker/internal/broker"
)

type ServiceConfig struct {
	Listeners   Listeners
	Database    string
	Socket      string
	GroupID     int
	References  [3]broker.SecretReference
	RedirectURI broker.RedirectURI
}

func (d Deployment) ValidateService() (ServiceConfig, error) {
	listener := func(value DeploymentListener) (Listener, error) {
		result := Listener{Addresses: value.Addresses, Port: value.Port, TrustedTerminator: value.TrustedTerminator}
		if value.TLSCertFile != nil {
			if *value.TLSCertFile == "" {
				return Listener{}, errors.New("empty TLS certificate path")
			}
			result.TLSCertFile = *value.TLSCertFile
		}
		if value.TLSKeyFile != nil {
			if *value.TLSKeyFile == "" {
				return Listener{}, errors.New("empty TLS key path")
			}
			result.TLSKeyFile = *value.TLSKeyFile
		}
		return result, nil
	}
	webhook, err := listener(d.Webhook)
	if err != nil {
		return ServiceConfig{}, errors.New("webhook TLS configuration is invalid")
	}
	api, err := listener(d.API)
	if err != nil {
		return ServiceConfig{}, errors.New("api TLS configuration is invalid")
	}
	listeners, err := NormalizeListeners(webhook, api)
	if err != nil {
		// Listener validation may include an untrusted address.
		return ServiceConfig{}, errors.New("webhook or api listener configuration is invalid")
	}
	if d.Database.Path == "" || strings.ContainsRune(d.Database.Path, '\x00') {
		return ServiceConfig{}, errors.New("database.path is required and must be valid")
	}
	socket, err := d.SocketPath()
	if err != nil {
		return ServiceConfig{}, err
	}
	result := ServiceConfig{Listeners: listeners, Database: d.Database.Path, Socket: socket, GroupID: os.Getgid()}
	if d.Operator.GroupID != nil {
		result.GroupID = *d.Operator.GroupID
	}
	for i, entry := range []struct{ field, path string }{
		{"provider.application_id_file", d.Provider.ApplicationIDFile},
		{"provider.client_secret_file", d.Provider.ClientSecretFile},
		{"provider.management_token_file", d.Provider.ManagementTokenFile},
	} {
		if !filepath.IsAbs(entry.path) {
			return ServiceConfig{}, fmt.Errorf("%s must be an absolute path", entry.field)
		}
		reference, err := broker.ParseSecretReference("file:" + entry.path)
		if err != nil {
			return ServiceConfig{}, fmt.Errorf("%s is invalid", entry.field)
		}
		result.References[i] = reference
	}
	redirect, err := broker.ParseRedirectURI(d.Provider.RedirectURI)
	if err != nil {
		return ServiceConfig{}, errors.New("provider.redirect_uri is invalid")
	}
	parsed, err := url.Parse(redirect.String())
	if err != nil || parsed.Path != "/ui/connect/callback" || parsed.RawQuery != "" || parsed.ForceQuery {
		return ServiceConfig{}, errors.New("provider.redirect_uri is invalid")
	}
	result.RedirectURI = redirect
	return result, nil
}
