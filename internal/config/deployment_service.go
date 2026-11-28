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
	listener := func(section string, value DeploymentListener) (Listener, error) {
		result := Listener{Addresses: value.Addresses, Port: value.Port, TrustedTerminator: value.TrustedTerminator}
		if value.TLSCertFile != nil {
			if *value.TLSCertFile == "" {
				return Listener{}, fmt.Errorf("%s.tls_cert_file must not be empty", section)
			}
			result.TLSCertFile = *value.TLSCertFile
		}
		if value.TLSKeyFile != nil {
			if *value.TLSKeyFile == "" {
				return Listener{}, fmt.Errorf("%s.tls_key_file must not be empty", section)
			}
			result.TLSKeyFile = *value.TLSKeyFile
		}
		return result, nil
	}
	webhook, err := listener("webhook", d.Webhook)
	if err != nil {
		return ServiceConfig{}, err
	}
	api, err := listener("api", d.API)
	if err != nil {
		return ServiceConfig{}, err
	}
	listeners, err := NormalizeListeners(webhook, api)
	if err != nil {
		return ServiceConfig{}, err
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
	if !filepath.IsAbs(d.Provider.CredentialsFile) {
		return ServiceConfig{}, errors.New("provider.credentials_file must be an absolute path")
	}
	for i, field := range []string{"application_id", "client_secret", "management_token"} {
		reference, err := broker.ParseSecretReference("yaml-file:" + d.Provider.CredentialsFile + "#" + field)
		if err != nil {
			return ServiceConfig{}, errors.New("provider.credentials_file is invalid")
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
