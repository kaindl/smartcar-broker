// Package config validates broker deployment configuration.
package config

import (
	"errors"
	"fmt"
	"net/netip"
)

// Listener describes one independently configured HTTP interface.
type Listener struct {
	Addresses         []string
	Port              int
	TLSCertFile       string
	TLSKeyFile        string
	TrustedTerminator bool
}

// Listeners contains validated public and private listener configuration.
type Listeners struct {
	Webhook                     Listener
	API                         Listener
	DefaultWebhookAllInterfaces bool
}

// NormalizeListeners applies the webhook default and rejects unsafe or
// incomplete listener configuration before any addresses are bound.
func NormalizeListeners(webhook, api Listener) (Listeners, error) {
	listeners := Listeners{Webhook: webhook, API: api}
	if len(webhook.Addresses) == 0 {
		listeners.Webhook.Addresses = []string{"0.0.0.0", "::"}
		listeners.DefaultWebhookAllInterfaces = true
	} else {
		listeners.Webhook.Addresses = append([]string(nil), webhook.Addresses...)
	}
	listeners.API.Addresses = append([]string(nil), api.Addresses...)
	if len(listeners.API.Addresses) == 0 {
		return Listeners{}, errors.New("api.addresses requires at least one explicit address")
	}
	if err := validateListener("webhook", listeners.Webhook, false); err != nil {
		return Listeners{}, err
	}
	if err := validateListener("api", listeners.API, true); err != nil {
		return Listeners{}, err
	}
	return listeners, nil
}

func validateListener(section string, listener Listener, private bool) error {
	if listener.Port < 1 || listener.Port > 65535 {
		return fmt.Errorf("%s.port must be between 1 and 65535", section)
	}
	hasCert, hasKey := listener.TLSCertFile != "", listener.TLSKeyFile != ""
	if hasCert != hasKey {
		return fmt.Errorf("%s.tls_cert_file and %s.tls_key_file are required together", section, section)
	}
	if !hasCert && !listener.TrustedTerminator {
		return fmt.Errorf("%s.tls_cert_file and %s.tls_key_file or %s.trusted_terminator are required", section, section, section)
	}
	if hasCert && listener.TrustedTerminator {
		return fmt.Errorf("%s.tls_cert_file and %s.tls_key_file cannot be combined with %s.trusted_terminator", section, section, section)
	}
	seen := make(map[netip.Addr]bool, len(listener.Addresses))
	for _, value := range listener.Addresses {
		address, err := netip.ParseAddr(value)
		if err != nil || address.IsMulticast() || address.Is4In6() {
			return fmt.Errorf("%s.addresses contains an invalid IP address", section)
		}
		if private && address.IsUnspecified() {
			return errors.New("api.addresses cannot contain an all-interface address")
		}
		if seen[address] {
			return fmt.Errorf("%s.addresses contains a duplicate IP address", section)
		}
		seen[address] = true
	}
	return nil
}
