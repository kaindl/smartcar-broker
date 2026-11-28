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
		return Listeners{}, errors.New("private API listener requires explicit addresses")
	}
	if err := validateListener(listeners.Webhook, false); err != nil {
		return Listeners{}, fmt.Errorf("webhook listener: %w", err)
	}
	if err := validateListener(listeners.API, true); err != nil {
		return Listeners{}, fmt.Errorf("private API listener: %w", err)
	}
	return listeners, nil
}

func validateListener(listener Listener, private bool) error {
	if listener.Port < 1 || listener.Port > 65535 {
		return errors.New("port must be between 1 and 65535")
	}
	hasCert, hasKey := listener.TLSCertFile != "", listener.TLSKeyFile != ""
	if hasCert != hasKey {
		return errors.New("both TLS certificate and private key are required")
	}
	if !hasCert && !listener.TrustedTerminator {
		return errors.New("TLS certificate or explicitly trusted TLS terminator is required")
	}
	if hasCert && listener.TrustedTerminator {
		return errors.New("TLS certificate and trusted plaintext terminator cannot both be configured")
	}
	seen := make(map[netip.Addr]bool, len(listener.Addresses))
	for _, value := range listener.Addresses {
		address, err := netip.ParseAddr(value)
		if err != nil || address.IsMulticast() || address.Is4In6() {
			return fmt.Errorf("invalid IP listen address %q", value)
		}
		if private && address.IsUnspecified() {
			return errors.New("private API listener cannot bind an all-interface address")
		}
		if seen[address] {
			return fmt.Errorf("duplicate listen address %q", value)
		}
		seen[address] = true
	}
	return nil
}
