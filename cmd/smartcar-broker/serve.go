//go:build linux

package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"go.yaml.in/yaml/v3"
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

func debugLog(logger *log.Logger, message string) {
	if logger != nil {
		logger.Print(message)
	}
}

type debugResponse struct {
	http.ResponseWriter
	status int
}

func (w *debugResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *debugResponse) WriteHeader(status int) {
	if status >= 200 && w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *debugResponse) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(p)
}

func debugRequests(handler http.Handler, name string, logger *log.Logger) http.Handler {
	if logger == nil {
		return handler
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response := &debugResponse{ResponseWriter: w}
		handler.ServeHTTP(response, r)
		if response.status == 0 {
			response.status = http.StatusOK
		}
		logger.Printf("%s request completed with status %d", name, response.status)
	})
}

func (fileSecrets) ResolveSecret(ctx context.Context, reference broker.SecretReference) ([]byte, error) {
	if ctx == nil || ctx.Err() != nil {
		return nil, errors.New("secret resolution requires an active context")
	}
	path, yamlFile := strings.CutPrefix(reference.String(), "yaml-file:")
	field := ""
	if yamlFile {
		index := strings.LastIndexByte(path, '#')
		if index < 0 {
			return nil, errors.New("invalid credential reference")
		}
		path, field = path[:index], path[index+1:]
		if field != "application_id" && field != "client_secret" && field != "management_token" {
			return nil, errors.New("invalid credential reference")
		}
	} else {
		var ok bool
		path, ok = strings.CutPrefix(reference.String(), "file:")
		if !ok {
			return nil, errors.New("secret reference must be an absolute file path")
		}
	}
	if !filepath.IsAbs(path) {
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
	limit := int64(4098)
	if yamlFile {
		limit = 32769
	}
	value, err := io.ReadAll(io.LimitReader(file, limit))
	if err != nil {
		return nil, errors.New("cannot read protected secret file")
	}
	if yamlFile {
		defer clear(value)
		return credentialYAML(value, field)
	}
	value = bytes.TrimSuffix(value, []byte("\n"))
	value = bytes.TrimSuffix(value, []byte("\r"))
	if len(value) == 0 || len(value) > 4096 || bytes.ContainsAny(value, "\r\n\x00") {
		clear(value)
		return nil, errors.New("secret file has invalid contents")
	}
	return value, nil
}

func credentialYAML(data []byte, selected string) ([]byte, error) {
	if len(data) > 32768 {
		return nil, errors.New("credential YAML exceeds size limit")
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var document, extra yaml.Node
	if err := decoder.Decode(&document); err != nil || len(document.Content) != 1 {
		return nil, errors.New("invalid credential YAML")
	}
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("credential YAML must contain one document")
	}
	root := document.Content[0]
	if root.Kind != yaml.MappingNode || root.Anchor != "" || root.Style&yaml.TaggedStyle != 0 {
		return nil, errors.New("credential YAML must be a mapping without anchors or tags")
	}
	allowed := map[string]bool{"application_id": true, "client_secret": true, "management_token": true}
	values := make(map[string]string, 3)
	for i := 0; i < len(root.Content); i += 2 {
		key, value := root.Content[i], root.Content[i+1]
		if key.Kind != yaml.ScalarNode || key.Tag != "!!str" || key.Anchor != "" || key.Style&yaml.TaggedStyle != 0 || !allowed[key.Value] {
			return nil, errors.New("credential YAML contains an invalid or unknown field")
		}
		if _, exists := values[key.Value]; exists {
			return nil, fmt.Errorf("credential YAML field %s is duplicated", key.Value)
		}
		if value.Kind != yaml.ScalarNode || value.Tag != "!!str" || value.Anchor != "" || value.Style&yaml.TaggedStyle != 0 ||
			len(value.Value) == 0 || len(value.Value) > 4096 || strings.ContainsAny(value.Value, "\r\n\x00") {
			return nil, fmt.Errorf("credential YAML field %s must be a non-empty single-line string of at most 4096 bytes", key.Value)
		}
		values[key.Value] = value.Value
	}
	for _, field := range []string{"application_id", "client_secret", "management_token"} {
		if _, exists := values[field]; !exists {
			return nil, fmt.Errorf("credential YAML field %s is required", field)
		}
	}
	return []byte(values[selected]), nil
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

func runServer(ctx context.Context, settings config.ServiceConfig, debug *log.Logger) error {
	listeners, databasePath, socketPath, groupID := settings.Listeners, settings.Database, settings.Socket, settings.GroupID
	references, redirect := settings.References, settings.RedirectURI
	resolver := fileSecrets{}
	debugLog(debug, "validating protected provider credentials")
	var managementToken []byte
	for i, reference := range references {
		secret, err := resolver.ResolveSecret(ctx, reference)
		if err != nil {
			return fmt.Errorf("provider.credentials_file: %w", err)
		}
		if i == 2 {
			managementToken = secret
		} else {
			clear(secret)
		}
	}
	defer clear(managementToken)

	debugLog(debug, "opening database")
	db, err := storage.Open(ctx, databasePath)
	if err != nil {
		return errors.New("cannot open database.path")
	}
	defer db.Close()
	providerConfig := smartcar.Config{
		Secrets: resolver, ApplicationIDReference: references[0], ClientSecretReference: references[1],
	}
	if debug != nil {
		providerConfig.DebugLog = func(message string) { debug.Print(message) }
	}
	provider, err := smartcar.NewClient(providerConfig)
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
	debugLog(debug, "binding HTTP listeners")
	bound, err := server.BindListeners(listeners)
	if err != nil {
		return err
	}
	defer bound.Close()
	debugLog(debug, "creating operator socket")
	socket, err := operator.ListenOperatorSocket(operator.OperatorSocketConfig{
		DB: db, Path: socketPath, GroupID: groupID,
		Authorizer: operator.LinuxOperatorAuthorizer{OwnerUID: uint32(os.Geteuid()), GroupID: uint32(groupID)},
		Vehicles:   provider,
	})
	if err != nil {
		return errors.New("cannot create operator socket; check operator.socket_path and operator.group_id")
	}
	defer socket.Close()

	debugLog(debug, "running startup refresh")
	if err := initializeStartup(ctx, db, provider, os.Stderr); err != nil {
		return err
	}
	debugLog(debug, "startup refresh finished; listeners ready")
	webhook, private := newHTTPHandlers(db, string(managementToken), connect, provider)
	webhook = debugRequests(webhook, "webhook", debug)
	private = debugRequests(private, "private API/UI", debug)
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
	debugLog(debug, "service stopped")
	return errors.Join(first, second)
}
