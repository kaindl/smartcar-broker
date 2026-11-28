// Package operator implements shared operator authentication and local-socket
// access boundaries.
package operator

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
	"smartcar-broker/internal/broker"
)

const maxBootstrapRequestBytes = 4096

type bootstrapRequest struct {
	Password     []byte `json:"password"`
	Confirmation []byte `json:"confirmation"`
}

type bootstrapResponse struct {
	OK          bool                    `json:"ok"`
	Error       string                  `json:"error,omitempty"`
	Message     string                  `json:"message,omitempty"`
	Status      *operatorSocketStatus   `json:"status,omitempty"`
	Vehicles    []operatorSocketVehicle `json:"vehicles,omitempty"`
	Tokens      []operatorSocketToken   `json:"tokens,omitempty"`
	TokenSecret string                  `json:"tokenSecret,omitempty"`
}

type operatorSocketRequest struct {
	Operation                 string `json:"operation"`
	VehicleID                 string `json:"vehicleId"`
	TokenID                   string `json:"tokenId"`
	Label                     string `json:"label"`
	FreshnessThresholdSeconds int64  `json:"freshnessThresholdSeconds"`
	Password                  []byte `json:"password"`
	Confirmation              []byte `json:"confirmation"`
}

type operatorSocketStatus struct {
	ConnectionState           string `json:"connectionState"`
	FreshnessThresholdSeconds int64  `json:"freshnessThresholdSeconds"`
	LastFailure               string `json:"lastFailure,omitempty"`
}

type operatorSocketVehicle struct {
	ID             string     `json:"id"`
	Make           string     `json:"make,omitempty"`
	Model          string     `json:"model,omitempty"`
	Year           int        `json:"year,omitempty"`
	PowertrainType string     `json:"powertrainType,omitempty"`
	Registered     bool       `json:"registered"`
	CleanupState   string     `json:"cleanupState,omitempty"`
	CleanupFailure string     `json:"cleanupFailure,omitempty"`
	CleanupAttempt *time.Time `json:"cleanupAttemptedAt,omitempty"`
}

type operatorSocketToken struct {
	ID        string     `json:"id"`
	Label     string     `json:"label"`
	CreatedAt time.Time  `json:"createdAt"`
	RevokedAt *time.Time `json:"revokedAt,omitempty"`
}

// OperatorSocketConfig supplies the shared broker services exposed through
// the authenticated local operator socket.
type OperatorSocketConfig struct {
	DB         *sql.DB
	Path       string
	GroupID    int
	Authorizer ConsoleAuthorizer
	Vehicles   VehicleDiscoverer
	Now        func() time.Time
}

// BootstrapSocket serves authenticated operator commands over a protected
// local Unix socket. The historical type name is retained for bootstrap API
// compatibility.
type BootstrapSocket struct {
	listener   *net.UnixListener
	db         *sql.DB
	authorizer ConsoleAuthorizer
	vehicles   VehicleDiscoverer
	now        func() time.Time
	path       string
	socketInfo os.FileInfo
	serving    atomic.Bool
	closeOnce  sync.Once
}

// ListenBootstrapSocket creates a bootstrap-capable protected socket. It is
// retained for callers that do not need provider vehicle discovery.
func ListenBootstrapSocket(db *sql.DB, path string, groupID int, console ConsoleAuthorizer) (*BootstrapSocket, error) {
	return ListenOperatorSocket(OperatorSocketConfig{
		DB: db, Path: path, GroupID: groupID, Authorizer: console,
	})
}

// ListenOperatorSocket creates a mode-0660 Unix socket in an existing
// protected directory. Existing paths are never unlinked or overwritten.
func ListenOperatorSocket(config OperatorSocketConfig) (*BootstrapSocket, error) {
	if config.DB == nil || config.Authorizer == nil {
		return nil, errors.New("operator socket requires a database and OS peer authorizer")
	}
	if config.GroupID < 0 {
		return nil, errors.New("operator socket group ID must be non-negative")
	}
	absolute, err := filepath.Abs(config.Path)
	if err != nil {
		return nil, errors.New("invalid bootstrap socket path")
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(absolute))
	if err != nil {
		return nil, errors.New("bootstrap socket parent directory must exist")
	}
	absolute = filepath.Join(parent, filepath.Base(absolute))
	if len(absolute) >= 108 {
		return nil, errors.New("bootstrap socket path is too long")
	}
	parentInfo, err := os.Stat(parent)
	if err != nil || !parentInfo.IsDir() || parentInfo.Mode().Perm()&0o022 != 0 {
		return nil, errors.New("bootstrap socket parent directory is not protected")
	}
	if _, err := os.Lstat(absolute); err == nil {
		return nil, errors.New("bootstrap socket path already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("cannot inspect bootstrap socket path")
	}

	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: absolute, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("create bootstrap socket: %w", err)
	}
	listener.SetUnlinkOnClose(false)
	cleanup := func() {
		_ = listener.Close()
		_ = os.Remove(absolute)
	}
	if err := os.Chmod(absolute, 0o660); err != nil {
		cleanup()
		return nil, errors.New("could not secure bootstrap socket permissions")
	}
	if err := os.Chown(absolute, os.Geteuid(), config.GroupID); err != nil {
		cleanup()
		return nil, errors.New("could not secure bootstrap socket ownership")
	}
	info, err := os.Lstat(absolute)
	stat, statOK := func() (*syscall.Stat_t, bool) {
		if err != nil || info == nil || info.Mode()&os.ModeSocket == 0 {
			return nil, false
		}
		value, ok := info.Sys().(*syscall.Stat_t)
		return value, ok
	}()
	if err != nil || info.Mode()&os.ModeSocket == 0 || info.Mode().Perm() != 0o660 ||
		!statOK || stat.Uid != uint32(os.Geteuid()) || stat.Gid != uint32(config.GroupID) {
		cleanup()
		return nil, errors.New("could not verify bootstrap socket")
	}
	now := config.Now
	if now == nil {
		now = time.Now
	}
	return &BootstrapSocket{
		listener:   listener,
		db:         config.DB,
		authorizer: config.Authorizer,
		vehicles:   config.Vehicles,
		now:        now,
		path:       absolute,
		socketInfo: info,
	}, nil
}

// Serve handles bootstrap requests until the context is cancelled or the
// listener fails. Requests are authenticated from kernel-supplied peer
// credentials before their password payload is read.
func (s *BootstrapSocket) Serve(ctx context.Context) error {
	if s == nil || s.listener == nil || ctx == nil {
		return errors.New("bootstrap socket requires a listener and context")
	}
	if !s.serving.CompareAndSwap(false, true) {
		return errors.New("bootstrap socket is already serving")
	}
	defer s.Close()
	stop := context.AfterFunc(ctx, func() { _ = s.listener.Close() })
	defer stop()

	for {
		conn, err := s.listener.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return fmt.Errorf("accept bootstrap socket request: %w", err)
		}
		s.handleConnection(ctx, conn)
	}
}

// Close shuts down the listener and removes only the socket inode created by
// this instance.
func (s *BootstrapSocket) Close() error {
	if s == nil {
		return nil
	}
	var closeErr error
	s.closeOnce.Do(func() {
		if s.listener != nil {
			closeErr = s.listener.Close()
		}
		if info, err := os.Lstat(s.path); err == nil && os.SameFile(info, s.socketInfo) {
			if err := os.Remove(s.path); err != nil && closeErr == nil {
				closeErr = err
			}
		}
	})
	if errors.Is(closeErr, net.ErrClosed) {
		return nil
	}
	return closeErr
}

func (s *BootstrapSocket) handleConnection(ctx context.Context, conn *net.UnixConn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	peer, err := unixPeerCredentials(conn)
	if err != nil || s.authorizer.AuthorizeConsole(ctx, peer) != nil {
		writeBootstrapResponse(conn, bootstrapResponse{
			Error: "operator command requires an authorized OS user or group",
		})
		return
	}
	payload, err := io.ReadAll(io.LimitReader(conn, maxBootstrapRequestBytes+1))
	if err != nil || len(payload) == 0 || len(payload) > maxBootstrapRequestBytes {
		writeBootstrapResponse(conn, bootstrapResponse{Error: "invalid operator request"})
		return
	}
	var request operatorSocketRequest
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		writeBootstrapResponse(conn, bootstrapResponse{Error: "invalid operator request"})
		return
	}
	defer clear(request.Password)
	defer clear(request.Confirmation)
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		writeBootstrapResponse(conn, bootstrapResponse{Error: "invalid operator request"})
		return
	}
	if request.Operation == "" && (len(request.Password) > 0 || len(request.Confirmation) > 0) {
		request.Operation = "operator.init"
	}
	if !validOperatorSocketRequest(request) {
		writeBootstrapResponse(conn, bootstrapResponse{Error: "invalid operator request"})
		return
	}
	writeBootstrapResponse(conn, s.dispatchOperatorRequest(ctx, request))
}

func validOperatorSocketRequest(request operatorSocketRequest) bool {
	hasCredentials := len(request.Password) > 0 || len(request.Confirmation) > 0
	switch request.Operation {
	case "operator.init":
		return request.VehicleID == "" && request.TokenID == "" && request.Label == "" &&
			request.FreshnessThresholdSeconds == 0
	case "status", "vehicles.list", "tokens.list", "connect":
		return request.VehicleID == "" && request.TokenID == "" && request.Label == "" &&
			request.FreshnessThresholdSeconds == 0 && !hasCredentials
	case "vehicles.register", "vehicles.unregister", "vehicles.cleanup":
		return request.VehicleID != "" && request.TokenID == "" && request.Label == "" &&
			request.FreshnessThresholdSeconds == 0 && !hasCredentials
	case "tokens.create":
		return request.VehicleID == "" && request.TokenID == "" && request.Label != "" &&
			request.FreshnessThresholdSeconds == 0 && !hasCredentials
	case "tokens.revoke":
		return request.VehicleID == "" && request.TokenID != "" && request.Label == "" &&
			request.FreshnessThresholdSeconds == 0 && !hasCredentials
	case "settings.set":
		return request.VehicleID == "" && request.TokenID == "" && request.Label == "" &&
			request.FreshnessThresholdSeconds > 0 && !hasCredentials
	default:
		return false
	}
}

func (s *BootstrapSocket) dispatchOperatorRequest(ctx context.Context, request operatorSocketRequest) bootstrapResponse {
	switch request.Operation {
	case "operator.init":
		if len(request.Password) == 0 || len(request.Confirmation) == 0 {
			return operatorSocketFailure("invalid_request")
		}
		if err := initializePasswordAuthorized(ctx, s.db, request.Password, request.Confirmation); err != nil {
			return operatorSocketFailure(publicBootstrapError(err))
		}
		return bootstrapResponse{OK: true, Message: "operator credentials initialized"}

	case "status":
		return s.operatorStatus(ctx)

	case "vehicles.list":
		return s.listOperatorVehicles(ctx)

	case "vehicles.register":
		return s.registerOperatorVehicle(ctx, request.VehicleID)

	case "vehicles.unregister":
		return s.unregisterOperatorVehicle(ctx, request.VehicleID)

	case "vehicles.cleanup":
		return s.cleanupOperatorVehicle(ctx, request.VehicleID)

	case "tokens.list":
		tokens, err := broker.ListAppTokens(ctx, s.db)
		if err != nil {
			return operatorSocketFailure("storage_unavailable")
		}
		result := make([]operatorSocketToken, 0, len(tokens))
		for _, token := range tokens {
			result = append(result, operatorSocketToken{
				ID: token.ID, Label: token.Label, CreatedAt: token.CreatedAt, RevokedAt: token.RevokedAt,
			})
		}
		return bootstrapResponse{OK: true, Tokens: result}

	case "tokens.create":
		label, err := broker.NewAppTokenLabel(request.Label)
		if err != nil {
			return operatorSocketFailure("invalid_request")
		}
		token, secret, err := broker.CreateAppToken(ctx, s.db, label, s.now())
		if err != nil {
			return operatorSocketFailure("storage_unavailable")
		}
		return bootstrapResponse{
			OK: true, Message: "application token created",
			Tokens:      []operatorSocketToken{{ID: token.ID.String(), Label: token.Label.String(), CreatedAt: token.CreatedAt}},
			TokenSecret: secret,
		}

	case "tokens.revoke":
		id, err := broker.ParseAppTokenID(request.TokenID)
		if err != nil {
			return operatorSocketFailure("invalid_request")
		}
		if err := broker.RevokeAppToken(ctx, s.db, id, s.now()); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return operatorSocketFailure("not_found")
			}
			return operatorSocketFailure("storage_unavailable")
		}
		return bootstrapResponse{OK: true, Message: "application token revoked"}

	case "settings.set":
		threshold, err := broker.NewFreshnessThresholdSeconds(request.FreshnessThresholdSeconds)
		if err != nil {
			return operatorSocketFailure("invalid_request")
		}
		if err := broker.SetStartupRefreshThreshold(ctx, s.db, threshold); err != nil {
			return operatorSocketFailure("storage_unavailable")
		}
		return s.operatorStatus(ctx)

	case "connect":
		return operatorSocketFailure("unsupported: Smartcar Connect is available only in the operator UI")

	default:
		return operatorSocketFailure("unsupported operator command")
	}
}

func (s *BootstrapSocket) operatorStatus(ctx context.Context) bootstrapResponse {
	status := operatorSocketStatus{ConnectionState: string(broker.ConnectionIncomplete)}
	connection, err := broker.GetConnection(ctx, s.db)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return operatorSocketFailure("storage_unavailable")
	}
	if err == nil {
		status.ConnectionState = string(connection.State)
		status.LastFailure = string(connection.LastError)
	}
	settings, err := broker.GetStartupRefreshConfiguration(ctx, s.db)
	if err != nil {
		return operatorSocketFailure("storage_unavailable")
	}
	status.FreshnessThresholdSeconds = int64(settings.FreshnessThresholdSeconds)
	if status.LastFailure == "" {
		status.LastFailure = s.latestOperatorFailure(ctx)
	}
	managed, err := broker.ListRegisteredVehicles(ctx, s.db)
	if err != nil {
		return operatorSocketFailure("storage_unavailable")
	}
	vehicles := make([]operatorSocketVehicle, 0, len(managed))
	for _, vehicle := range managed {
		vehicles = append(vehicles, operatorSocketVehicle{
			ID: vehicle.ProviderVehicleID.String(), Registered: true,
		})
	}
	return bootstrapResponse{OK: true, Status: &status, Vehicles: vehicles}
}

func (s *BootstrapSocket) latestOperatorFailure(ctx context.Context) string {
	for _, name := range []string{"startup_initialization", "vehicle_discovery", "vehicle_management"} {
		scope, err := broker.ParseFailureScope(name)
		if err != nil {
			continue
		}
		failure, err := broker.GetFailure(ctx, s.db, scope)
		if err == nil {
			return string(failure.SanitizedCategory)
		}
	}
	return ""
}

func (s *BootstrapSocket) listOperatorVehicles(ctx context.Context) bootstrapResponse {
	connection, err := broker.GetConnection(ctx, s.db)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && connection.State != broker.ConnectionActive) {
		return operatorSocketFailure("connection_inactive")
	}
	if err != nil {
		return operatorSocketFailure("storage_unavailable")
	}
	if s.vehicles == nil {
		return operatorSocketFailure("provider_unavailable")
	}
	vehicles, err := s.vehicles.ListVehicles(ctx, connection.ProviderUserID.String())
	if err != nil {
		s.recordOperatorFailure(ctx, "vehicle_discovery", broker.FailureProviderUnavailable)
		return operatorSocketFailure("provider_unavailable")
	}
	registered, err := broker.ListRegisteredVehicles(ctx, s.db)
	if err != nil {
		return operatorSocketFailure("storage_unavailable")
	}
	registeredIDs := make(map[string]struct{}, len(registered))
	for _, vehicle := range registered {
		registeredIDs[vehicle.ProviderVehicleID.String()] = struct{}{}
	}
	cleanupVehicles, err := broker.ListVehiclesRequiringCleanup(ctx, s.db)
	if err != nil {
		return operatorSocketFailure("storage_unavailable")
	}
	cleanupByID := make(map[string]broker.ManagedVehicle, len(cleanupVehicles))
	for _, vehicle := range cleanupVehicles {
		cleanupByID[vehicle.ProviderVehicleID.String()] = vehicle
	}
	result := make([]operatorSocketVehicle, 0, len(vehicles))
	seen := make(map[string]struct{}, len(vehicles))
	for _, vehicle := range vehicles {
		id := vehicle.ID.String()
		if _, err := broker.ParseVehicleID(id); err != nil || !validDiscoveredVehicle(vehicle) {
			s.recordOperatorFailure(ctx, "vehicle_discovery", broker.FailureProviderInvalidData)
			return operatorSocketFailure("provider_invalid_data")
		}
		if _, exists := seen[id]; exists {
			s.recordOperatorFailure(ctx, "vehicle_discovery", broker.FailureProviderInvalidData)
			return operatorSocketFailure("provider_invalid_data")
		}
		seen[id] = struct{}{}
		_, isRegistered := registeredIDs[id]
		row := operatorSocketVehicle{
			ID: id, Make: vehicle.Make, Model: vehicle.Model, Year: vehicle.Year,
			PowertrainType: vehicle.PowertrainType, Registered: isRegistered,
		}
		if cleanup, ok := cleanupByID[id]; ok {
			row.CleanupState = string(cleanup.CleanupState)
			row.CleanupFailure = string(cleanup.CleanupFailure)
			row.CleanupAttempt = cleanup.CleanupAttemptedAt
			delete(cleanupByID, id)
		}
		result = append(result, row)
	}
	for _, cleanup := range cleanupVehicles {
		if _, present := cleanupByID[cleanup.ProviderVehicleID.String()]; present {
			result = append(result, operatorSocketVehicle{
				ID: cleanup.ProviderVehicleID.String(), Registered: false,
				CleanupState:   string(cleanup.CleanupState),
				CleanupFailure: string(cleanup.CleanupFailure),
				CleanupAttempt: cleanup.CleanupAttemptedAt,
			})
		}
	}
	s.clearOperatorFailure(ctx, "vehicle_discovery")
	return bootstrapResponse{OK: true, Vehicles: result}
}

func (s *BootstrapSocket) registerOperatorVehicle(ctx context.Context, rawID string) bootstrapResponse {
	vehicleID, err := broker.ParseVehicleID(rawID)
	if err != nil {
		return operatorSocketFailure("invalid_request")
	}
	connection, err := broker.GetConnection(ctx, s.db)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && connection.State != broker.ConnectionActive) {
		s.recordOperatorFailure(ctx, "vehicle_management", broker.FailureAuthenticationFailed)
		return operatorSocketFailure("connection_inactive")
	}
	if err != nil {
		return operatorSocketFailure("storage_unavailable")
	}
	if s.vehicles == nil {
		return operatorSocketFailure("provider_unavailable")
	}
	vehicles, err := s.vehicles.ListVehicles(ctx, connection.ProviderUserID.String())
	if err != nil {
		s.recordOperatorFailure(ctx, "vehicle_management", broker.FailureProviderUnavailable)
		return operatorSocketFailure("provider_unavailable")
	}
	connected := false
	for _, vehicle := range vehicles {
		if vehicle.ID == vehicleID && validDiscoveredVehicle(vehicle) {
			connected = true
			break
		}
	}
	if !connected {
		s.recordOperatorFailure(ctx, "vehicle_management", broker.FailureProviderInvalidData)
		return operatorSocketFailure("vehicle_not_connected")
	}
	if _, err := broker.RegisterVehicle(ctx, s.db, connection.ID, vehicleID); err != nil {
		s.recordOperatorFailure(ctx, "vehicle_management", broker.FailureStorageUnavailable)
		return operatorSocketFailure("storage_unavailable")
	}
	s.clearOperatorFailure(ctx, "vehicle_management")
	return bootstrapResponse{
		OK: true, Message: "vehicle registered",
		Vehicles: []operatorSocketVehicle{{ID: vehicleID.String(), Registered: true}},
	}
}

func (s *BootstrapSocket) unregisterOperatorVehicle(ctx context.Context, rawID string) bootstrapResponse {
	vehicleID, err := broker.ParseVehicleID(rawID)
	if err != nil {
		return operatorSocketFailure("invalid_request")
	}
	vehicle, err := broker.UnregisterVehicle(ctx, s.db, vehicleID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return operatorSocketFailure("not_found")
		}
		s.recordOperatorFailure(ctx, "vehicle_management", broker.FailureStorageUnavailable)
		if vehicle.ProviderVehicleID.IsZero() {
			return operatorSocketFailure("storage_unavailable")
		}
		return bootstrapResponse{
			Error: "storage_unavailable",
			Vehicles: []operatorSocketVehicle{{
				ID: vehicleID.String(), Registered: false,
				CleanupState:   string(vehicle.CleanupState),
				CleanupFailure: string(vehicle.CleanupFailure),
				CleanupAttempt: vehicle.CleanupAttemptedAt,
			}},
		}
	}
	s.clearOperatorFailure(ctx, "vehicle_management")
	return bootstrapResponse{
		OK: true, Message: "vehicle unregistered",
		Vehicles: []operatorSocketVehicle{{
			ID: vehicleID.String(), Registered: false,
			CleanupState:   string(vehicle.CleanupState),
			CleanupFailure: string(vehicle.CleanupFailure),
			CleanupAttempt: vehicle.CleanupAttemptedAt,
		}},
	}
}

func (s *BootstrapSocket) cleanupOperatorVehicle(ctx context.Context, rawID string) bootstrapResponse {
	vehicleID, err := broker.ParseVehicleID(rawID)
	if err != nil {
		return operatorSocketFailure("invalid_request")
	}
	vehicle, err := broker.RetryVehicleCleanup(ctx, s.db, vehicleID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return operatorSocketFailure("not_found")
		}
		s.recordOperatorFailure(ctx, "vehicle_cleanup", broker.FailureStorageUnavailable)
		if vehicle.ProviderVehicleID.IsZero() {
			return operatorSocketFailure("storage_unavailable")
		}
		return bootstrapResponse{
			Error: "storage_unavailable",
			Vehicles: []operatorSocketVehicle{{
				ID: vehicleID.String(), Registered: false,
				CleanupState:   string(vehicle.CleanupState),
				CleanupFailure: string(vehicle.CleanupFailure),
				CleanupAttempt: vehicle.CleanupAttemptedAt,
			}},
		}
	}
	s.clearOperatorFailure(ctx, "vehicle_cleanup")
	return bootstrapResponse{
		OK: true, Message: "vehicle cleanup completed",
		Vehicles: []operatorSocketVehicle{{
			ID: vehicleID.String(), Registered: false,
			CleanupState:   string(vehicle.CleanupState),
			CleanupFailure: string(vehicle.CleanupFailure),
			CleanupAttempt: vehicle.CleanupAttemptedAt,
		}},
	}
}

func (s *BootstrapSocket) recordOperatorFailure(ctx context.Context, scopeName string, category broker.FailureCategory) {
	scope, err := broker.ParseFailureScope(scopeName)
	if err != nil {
		return
	}
	_ = broker.RecordFailure(ctx, s.db, broker.FailureState{
		Scope: scope, SanitizedCategory: category, OccurredAt: s.now().UTC(),
	})
}

func (s *BootstrapSocket) clearOperatorFailure(ctx context.Context, scopeName string) {
	scope, err := broker.ParseFailureScope(scopeName)
	if err == nil {
		_ = broker.ClearFailure(ctx, s.db, scope)
	}
}

func operatorSocketFailure(category string) bootstrapResponse {
	return bootstrapResponse{Error: category}
}

func unixPeerCredentials(conn *net.UnixConn) (ConsolePeer, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return ConsolePeer{}, errors.New("cannot inspect Unix-socket peer")
	}
	var credential *syscall.Ucred
	var groups []uint32
	var controlErr error
	if err := raw.Control(func(fd uintptr) {
		credential, controlErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		if controlErr == nil {
			groups, controlErr = unixPeerGroups(int(fd))
		}
	}); err != nil {
		return ConsolePeer{}, errors.New("cannot inspect Unix-socket peer")
	}
	if controlErr != nil || credential == nil || credential.Pid <= 0 {
		return ConsolePeer{}, errors.New("Unix-socket peer credentials are unavailable")
	}
	return ConsolePeer{PID: int(credential.Pid), UID: credential.Uid, GID: credential.Gid, Groups: groups}, nil
}

func unixPeerGroups(fd int) ([]uint32, error) {
	var size uint32
	_, _, errno := syscall.Syscall6(syscall.SYS_GETSOCKOPT, uintptr(fd), syscall.SOL_SOCKET,
		unix.SO_PEERGROUPS, 0, uintptr(unsafe.Pointer(&size)), 0)
	if errno != 0 && errno != syscall.ERANGE {
		return nil, errno
	}
	if size == 0 {
		return nil, nil
	}
	// Linux limits supplementary groups to 65536.
	if size%4 != 0 || size > 65536*4 {
		return nil, errors.New("invalid Unix-socket peer group data")
	}
	groups := make([]uint32, size/4)
	_, _, errno = syscall.Syscall6(syscall.SYS_GETSOCKOPT, uintptr(fd), syscall.SOL_SOCKET,
		unix.SO_PEERGROUPS, uintptr(unsafe.Pointer(&groups[0])), uintptr(unsafe.Pointer(&size)), 0)
	if errno != 0 {
		return nil, errno
	}
	if size%4 != 0 || size > uint32(len(groups))*4 {
		return nil, errors.New("invalid Unix-socket peer group data")
	}
	return groups[:size/4], nil
}

func writeBootstrapResponse(writer io.Writer, response bootstrapResponse) {
	_ = json.NewEncoder(writer).Encode(response)
}

func publicBootstrapError(err error) string {
	if errors.Is(err, ErrAlreadyInitialized) {
		return ErrAlreadyInitialized.Error()
	}
	message := err.Error()
	if strings.Contains(message, "password") || strings.Contains(message, "confirmation") {
		return "operator password or confirmation is invalid"
	}
	return "operator bootstrap failed"
}

// BootstrapClient sends the one-time initialization request over the protected
// local Unix socket. It does not expose credentials in process arguments.
func BootstrapClient(ctx context.Context, path string, password, confirmation []byte) error {
	if ctx == nil {
		return errors.New("operator bootstrap requires a context")
	}
	payload, err := json.Marshal(bootstrapRequest{Password: password, Confirmation: confirmation})
	if err != nil || len(payload) > maxBootstrapRequestBytes {
		return errors.New("operator bootstrap request is too large")
	}
	defer clear(payload)
	dialer := net.Dialer{Timeout: 10 * time.Second}
	rawConn, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		return errors.New("cannot connect to the local operator socket (operator.socket_path)")
	}
	conn, ok := rawConn.(*net.UnixConn)
	if !ok {
		_ = rawConn.Close()
		return errors.New("local operator socket has an invalid transport")
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := conn.Write(payload); err != nil {
		return errors.New("cannot send operator bootstrap request")
	}
	if err := conn.CloseWrite(); err != nil {
		return errors.New("cannot complete operator bootstrap request")
	}
	var response bootstrapResponse
	decoder := json.NewDecoder(io.LimitReader(conn, 1024))
	if err := decoder.Decode(&response); err != nil {
		return errors.New("local operator socket returned an invalid response")
	}
	if !response.OK {
		if response.Error != "" {
			return errors.New(response.Error)
		}
		if response.Message == "" {
			return errors.New("operator bootstrap failed")
		}
		return errors.New(response.Message)
	}
	return nil
}
