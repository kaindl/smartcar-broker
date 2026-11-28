//go:build linux

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"time"
)

type cliRequest struct {
	Operation                 string `json:"operation"`
	VehicleID                 string `json:"vehicleId,omitempty"`
	TokenID                   string `json:"tokenId,omitempty"`
	Label                     string `json:"label,omitempty"`
	FreshnessThresholdSeconds int64  `json:"freshnessThresholdSeconds,omitempty"`
}

type cliResponse struct {
	OK          bool   `json:"ok"`
	Error       string `json:"error"`
	Message     string `json:"message"`
	TokenSecret string `json:"tokenSecret"`
	Status      *struct {
		ConnectionState           string `json:"connectionState"`
		FreshnessThresholdSeconds int64  `json:"freshnessThresholdSeconds"`
		LastFailure               string `json:"lastFailure"`
	} `json:"status"`
	Vehicles []struct {
		ID             string `json:"id"`
		Make           string `json:"make"`
		Model          string `json:"model"`
		Year           int    `json:"year"`
		Registered     bool   `json:"registered"`
		CleanupState   string `json:"cleanupState"`
		CleanupFailure string `json:"cleanupFailure"`
	} `json:"vehicles"`
	Tokens []struct {
		ID        string     `json:"id"`
		Label     string     `json:"label"`
		CreatedAt time.Time  `json:"createdAt"`
		RevokedAt *time.Time `json:"revokedAt"`
	} `json:"tokens"`
}

func runCLI(ctx context.Context, args []string, socketPath string, input *os.File, output, diagnostics io.Writer) error {
	if len(args) == 1 && args[0] == "connect" {
		return errors.New("Smartcar Connect is available only in the operator UI")
	}
	if len(args) == 2 && args[0] == "operator" && args[1] == "init" {
		return runOperatorInit(ctx, socketPath, input, output, diagnostics)
	}
	request, err := parseCLIRequest(args)
	if err != nil {
		return err
	}
	response, err := sendCLIRequest(ctx, socketPath, request)
	if err != nil {
		return err
	}
	if !response.OK {
		if response.Error == "" {
			return errors.New("operator request failed without an error message")
		}
		return fmt.Errorf("operator request failed: %s", response.Error)
	}
	return printCLIResponse(output, request, response)
}

func parseCLIRequest(args []string) (cliRequest, error) {
	request := cliRequest{}
	switch {
	case len(args) == 1 && args[0] == "status":
		request.Operation = "status"
	case len(args) == 2 && args[0] == "vehicles" && args[1] == "list":
		request.Operation = "vehicles.list"
	case len(args) == 3 && args[0] == "vehicles" && (args[1] == "register" || args[1] == "unregister") && args[2] != "":
		request.Operation = "vehicles." + args[1]
		request.VehicleID = args[2]
	case len(args) == 3 && args[0] == "vehicles" && args[1] == "cleanup" && args[2] != "":
		request.Operation = "vehicles.cleanup"
		request.VehicleID = args[2]
	case len(args) == 2 && args[0] == "tokens" && args[1] == "list":
		request.Operation = "tokens.list"
	case len(args) == 4 && args[0] == "tokens" && args[1] == "create" && args[2] == "--label" && args[3] != "":
		request.Operation = "tokens.create"
		request.Label = args[3]
	case len(args) == 3 && args[0] == "tokens" && args[1] == "revoke" && args[2] != "":
		request.Operation = "tokens.revoke"
		request.TokenID = args[2]
	case len(args) == 4 && args[0] == "settings" && args[1] == "set" && args[2] == "--freshness":
		seconds, err := strconv.ParseInt(args[3], 10, 64)
		if err != nil || seconds <= 0 {
			return cliRequest{}, errors.New("freshness must be a positive number of seconds")
		}
		request.Operation = "settings.set"
		request.FreshnessThresholdSeconds = seconds
	default:
		return cliRequest{}, errors.New("invalid or unsupported operator command")
	}
	return request, nil
}

func sendCLIRequest(ctx context.Context, socketPath string, request cliRequest) (cliResponse, error) {
	var response cliResponse
	conn, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "unix", socketPath)
	if err != nil {
		return response, errors.New("cannot connect to operator socket (operator.socket_path)")
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return response, fmt.Errorf("set operator socket deadline: %w", err)
	}
	if err := json.NewEncoder(conn).Encode(request); err != nil {
		return response, fmt.Errorf("send operator request: %w", err)
	}
	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		return response, errors.New("operator socket is not a Unix socket")
	}
	if err := unixConn.CloseWrite(); err != nil {
		return response, fmt.Errorf("finish operator request: %w", err)
	}
	if err := json.NewDecoder(io.LimitReader(conn, 1<<20)).Decode(&response); err != nil {
		return response, fmt.Errorf("read operator response: %w", err)
	}
	return response, nil
}

func printCLIResponse(output io.Writer, request cliRequest, response cliResponse) error {
	if response.Message != "" {
		if _, err := fmt.Fprintln(output, response.Message); err != nil {
			return err
		}
	}
	if response.Status != nil {
		if _, err := fmt.Fprintf(output, "Connection: %s\nFreshness: %d seconds\n", response.Status.ConnectionState, response.Status.FreshnessThresholdSeconds); err != nil {
			return err
		}
		if response.Status.LastFailure != "" {
			if _, err := fmt.Fprintf(output, "Last failure: %s\n", response.Status.LastFailure); err != nil {
				return err
			}
		}
	}
	for _, vehicle := range response.Vehicles {
		state := "unregistered"
		if vehicle.Registered {
			state = "registered"
		}
		if vehicle.CleanupState != "" && vehicle.CleanupState != "none" {
			state = "cleanup-" + vehicle.CleanupState
		}
		if _, err := fmt.Fprintf(output, "%s %s %s %d %s\n", vehicle.ID, vehicle.Make, vehicle.Model, vehicle.Year, state); err != nil {
			return err
		}
		if vehicle.CleanupFailure != "" {
			if _, err := fmt.Fprintf(output, "%s cleanup failure: %s\n", vehicle.ID, vehicle.CleanupFailure); err != nil {
				return err
			}
		}
	}
	for _, token := range response.Tokens {
		state := "active"
		if token.RevokedAt != nil {
			state = "revoked"
		}
		if _, err := fmt.Fprintf(output, "%s %s %s %s\n", token.ID, token.Label, token.CreatedAt.Format(time.RFC3339), state); err != nil {
			return err
		}
	}
	if request.Operation == "tokens.create" {
		if response.TokenSecret == "" {
			return errors.New("token creation response omitted the secret")
		}
		_, err := fmt.Fprintf(output, "Save this token now; it will not be shown again:\n%s\n", response.TokenSecret)
		return err
	}
	return nil
}
