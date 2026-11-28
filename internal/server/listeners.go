// Package server binds and serves the broker's separate HTTP interfaces.
package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"syscall"
	"time"

	"smartcar-broker/internal/config"
)

// BoundListeners owns all successfully bound webhook and private listeners.
type BoundListeners struct {
	Webhook []net.Listener
	API     []net.Listener
}

// BindListeners binds every configured address before returning any listener.
// On failure all listeners already opened by this call are closed.
func BindListeners(settings config.Listeners) (*BoundListeners, error) {
	validated, err := config.NormalizeListeners(settings.Webhook, settings.API)
	if err != nil {
		return nil, err
	}
	defaultAll := settings.DefaultWebhookAllInterfaces &&
		len(validated.Webhook.Addresses) == 2 &&
		validated.Webhook.Addresses[0] == "0.0.0.0" && validated.Webhook.Addresses[1] == "::"
	webhookTLS, err := listenerTLS(validated.Webhook)
	if err != nil {
		return nil, errors.New("cannot load webhook.tls_cert_file and webhook.tls_key_file")
	}
	apiTLS, err := listenerTLS(validated.API)
	if err != nil {
		return nil, errors.New("cannot load api.tls_cert_file and api.tls_key_file")
	}
	bound := &BoundListeners{}
	bound.Webhook, err = bindGroup(validated.Webhook, webhookTLS, defaultAll)
	if err != nil {
		return nil, errors.New("cannot bind listener for webhook.addresses and webhook.port")
	}
	bound.API, err = bindGroup(validated.API, apiTLS, false)
	if err != nil {
		closeErr := bound.Close()
		if closeErr != nil {
			return nil, errors.Join(errors.New("cannot bind listener for api.addresses and api.port"), errors.New("cannot close webhook listener"))
		}
		return nil, errors.New("cannot bind listener for api.addresses and api.port")
	}
	return bound, nil
}

func listenerTLS(settings config.Listener) (*tls.Config, error) {
	if settings.TLSCertFile == "" {
		return nil, nil
	}
	certificate, err := tls.LoadX509KeyPair(settings.TLSCertFile, settings.TLSKeyFile)
	if err != nil {
		return nil, fmt.Errorf("load TLS certificate and key: %w", err)
	}
	return &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}, nil
}

func bindGroup(settings config.Listener, tlsConfig *tls.Config, defaultAll bool) ([]net.Listener, error) {
	var listeners []net.Listener
	for _, rawAddress := range settings.Addresses {
		address, err := netip.ParseAddr(rawAddress)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("parse address: %w", err), closeListeners(listeners))
		}
		network := "tcp6"
		if address.Is4() {
			network = "tcp4"
		}
		listener, err := net.Listen(network, net.JoinHostPort(rawAddress, strconv.Itoa(settings.Port)))
		if err != nil {
			if defaultAll && familyUnavailable(err) {
				continue
			}
			return nil, errors.Join(fmt.Errorf("%s: %w", rawAddress, err), closeListeners(listeners))
		}
		if tlsConfig != nil {
			listener = tls.NewListener(listener, tlsConfig)
		}
		listeners = append(listeners, listener)
	}
	if len(listeners) == 0 {
		return nil, errors.New("no address family is available")
	}
	return listeners, nil
}

func familyUnavailable(err error) bool {
	return errors.Is(err, syscall.EAFNOSUPPORT) ||
		errors.Is(err, syscall.EPROTONOSUPPORT) ||
		errors.Is(err, syscall.EADDRNOTAVAIL)
}

func closeListeners(listeners []net.Listener) error {
	var result error
	for _, listener := range listeners {
		if err := listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			result = errors.Join(result, err)
		}
	}
	return result
}

// Close releases all bound listeners.
func (b *BoundListeners) Close() error {
	if b == nil {
		return nil
	}
	return errors.Join(closeListeners(b.Webhook), closeListeners(b.API))
}

// Serve runs the two separate handlers until cancellation or a listener fails.
func Serve(ctx context.Context, listeners *BoundListeners, webhook, api http.Handler) error {
	if ctx == nil || listeners == nil || len(listeners.Webhook) == 0 || len(listeners.API) == 0 || webhook == nil || api == nil {
		return errors.New("server requires both listener groups, handlers, and a context")
	}
	webServer := &http.Server{Handler: webhook, ReadHeaderTimeout: 10 * time.Second}
	apiServer := &http.Server{Handler: api, ReadHeaderTimeout: 10 * time.Second}
	count := len(listeners.Webhook) + len(listeners.API)
	results := make(chan error, count)
	var started sync.WaitGroup
	serve := func(s *http.Server, listener net.Listener) {
		started.Done()
		err := s.Serve(listener)
		if errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
			err = nil
		}
		results <- err
	}
	started.Add(count)
	for _, listener := range listeners.Webhook {
		go serve(webServer, listener)
	}
	for _, listener := range listeners.API {
		go serve(apiServer, listener)
	}
	started.Wait()
	var result error
	select {
	case <-ctx.Done():
	case result = <-results:
		if result == nil {
			result = errors.New("HTTP listener stopped unexpectedly")
		}
		count--
	}
	shutdownContext, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result = errors.Join(result, webServer.Shutdown(shutdownContext), apiServer.Shutdown(shutdownContext), listeners.Close())
	for i := 0; i < count; i++ {
		result = errors.Join(result, <-results)
	}
	return result
}
