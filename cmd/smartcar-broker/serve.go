//go:build linux

package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"smartcar-broker/internal/broker"
	"smartcar-broker/internal/config"
	"smartcar-broker/internal/ingress"
	"smartcar-broker/internal/operator"
	"smartcar-broker/internal/server"
	"smartcar-broker/internal/smartcar"
	"smartcar-broker/internal/startup"
	"smartcar-broker/internal/storage"
)

type fileSecrets struct{}

func (fileSecrets) ResolveSecret(ctx context.Context, reference broker.SecretReference) ([]byte, error) {
	if ctx == nil || ctx.Err() != nil {
		return nil, errors.New("secret resolution requires an active context")
	}
	path, ok := strings.CutPrefix(reference.String(), "file:")
	if !ok || !filepath.IsAbs(path) {
		return nil, errors.New("secret reference must be an absolute file path")
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errors.New("cannot open protected secret file")
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("secret file must be regular and owner-only")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) {
		return nil, errors.New("secret file must be owned by the broker user")
	}
	value, err := io.ReadAll(io.LimitReader(file, 4098))
	if err != nil {
		return nil, errors.New("cannot read protected secret file")
	}
	value = bytes.TrimSuffix(value, []byte("\n"))
	value = bytes.TrimSuffix(value, []byte("\r"))
	if len(value) == 0 || len(value) > 4096 || bytes.ContainsAny(value, "\r\n\x00") {
		clear(value)
		return nil, errors.New("secret file has invalid contents")
	}
	return value, nil
}

func newHTTPHandlers(db *sql.DB, managementToken string, connect *broker.ConnectService, vehicles operator.VehicleDiscoverer) (http.Handler, http.Handler) {
	webhook := http.NewServeMux()
	webhook.Handle("/webhooks/smartcar", ingress.NewWebhookHandler(ingress.WebhookConfig{
		ManagementToken: managementToken,
		Store:           ingress.SQLiteNotificationStore{DB: db},
	}))
	private := http.NewServeMux()
	private.Handle("/api/", clientAPIHandler(db, nil))
	ui := operator.NewUIRoutes(operator.UIConfig{DB: db, Connect: connect, Vehicles: vehicles})
	private.Handle("/ui", ui)
	private.Handle("/ui/", ui)
	return webhook, private
}

func initializeStartup(ctx context.Context, db *sql.DB, provider startup.SignalProvider, report io.Writer) error {
	runner, err := startup.NewRunner(startup.Config{DB: db, Provider: provider})
	if err != nil {
		return err
	}
	err = runner.Run(ctx)
	if errors.Is(err, startup.ErrRefreshIncomplete) {
		_, err = fmt.Fprintln(report, "startup refresh incomplete; see operator failure status")
		return err
	}
	if err != nil {
		return fmt.Errorf("startup initialization: %w", err)
	}
	return nil
}

func runServer(ctx context.Context, getenv func(string) string) error {
	listeners, err := config.LoadListeners(getenv)
	if err != nil {
		return fmt.Errorf("listener configuration: %w", err)
	}
	databasePath := getenv("SMARTCAR_BROKER_DATABASE")
	if databasePath == "" {
		return errors.New("SMARTCAR_BROKER_DATABASE is required")
	}
	socketPath := getenv("SMARTCAR_BROKER_SOCKET")
	if socketPath == "" {
		socketPath = operatorSocketPath
	}
	groupID := os.Getgid()
	if raw := getenv("SMARTCAR_BROKER_OPERATOR_GROUP_ID"); raw != "" {
		groupID, err = strconv.Atoi(raw)
		if err != nil || groupID < 0 {
			return errors.New("SMARTCAR_BROKER_OPERATOR_GROUP_ID must be a non-negative group ID")
		}
	}
	references := make([]broker.SecretReference, 3)
	for i, name := range []string{
		"SMARTCAR_BROKER_APPLICATION_ID_FILE",
		"SMARTCAR_BROKER_CLIENT_SECRET_FILE",
		"SMARTCAR_BROKER_MANAGEMENT_TOKEN_FILE",
	} {
		path := getenv(name)
		if !filepath.IsAbs(path) {
			return fmt.Errorf("%s must be an absolute path", name)
		}
		references[i], err = broker.ParseSecretReference("file:" + path)
		if err != nil {
			return fmt.Errorf("%s is invalid: %w", name, err)
		}
	}
	redirect, err := broker.ParseRedirectURI(getenv("SMARTCAR_BROKER_REDIRECT_URI"))
	if err != nil {
		return fmt.Errorf("SMARTCAR_BROKER_REDIRECT_URI: %w", err)
	}
	parsedRedirect, err := url.Parse(redirect.String())
	if err != nil || parsedRedirect.Path != "/ui/connect/callback" || parsedRedirect.RawQuery != "" {
		return errors.New("SMARTCAR_BROKER_REDIRECT_URI must end with /ui/connect/callback and have no query")
	}
	resolver := fileSecrets{}
	var managementToken []byte
	for i, reference := range references {
		secret, err := resolver.ResolveSecret(ctx, reference)
		if err != nil {
			return fmt.Errorf("provider credential %d: %w", i+1, err)
		}
		if i == 2 {
			managementToken = secret
		} else {
			clear(secret)
		}
	}
	defer clear(managementToken)

	db, err := storage.Open(ctx, databasePath)
	if err != nil {
		return err
	}
	defer db.Close()
	provider, err := smartcar.NewClient(smartcar.Config{
		Secrets: resolver, ApplicationIDReference: references[0], ClientSecretReference: references[1],
	})
	if err != nil {
		return err
	}
	connect, err := broker.NewConnectService(broker.ConnectConfig{
		DB: db, Provider: provider, ApplicationIDReference: references[0], ClientSecretReference: references[1],
		ManagementTokenReference: references[2], RedirectURI: redirect,
	})
	if err != nil {
		return err
	}
	bound, err := server.BindListeners(listeners)
	if err != nil {
		return err
	}
	defer bound.Close()
	socket, err := operator.ListenOperatorSocket(operator.OperatorSocketConfig{
		DB: db, Path: socketPath, GroupID: groupID,
		Authorizer: operator.LinuxOperatorAuthorizer{OwnerUID: uint32(os.Geteuid()), GroupID: uint32(groupID)},
		Vehicles:   provider,
	})
	if err != nil {
		return err
	}
	defer socket.Close()

	if err := initializeStartup(ctx, db, provider, os.Stderr); err != nil {
		return err
	}
	webhook, private := newHTTPHandlers(db, string(managementToken), connect, provider)
	runContext, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan error, 2)
	go func() { results <- server.Serve(runContext, bound, webhook, private) }()
	go func() { results <- socket.Serve(runContext) }()
	first := <-results
	if first == nil && ctx.Err() == nil {
		first = errors.New("broker service stopped unexpectedly")
	}
	cancel()
	second := <-results
	return errors.Join(first, second)
}
