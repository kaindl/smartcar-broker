//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIRequestAndSecretHandling(t *testing.T) {
	tests := []struct {
		args      []string
		operation string
		response  string
		want      string
		notWant   string
	}{
		{[]string{"status"}, "status", `{"ok":true,"status":{"connectionState":"active","freshnessThresholdSeconds":300}}`, "active", ""},
		{[]string{"vehicles", "register", "car-1"}, "vehicles.register", `{"ok":true,"vehicles":[{"id":"car-1","registered":true}]}`, "car-1", ""},
		{[]string{"tokens", "create", "--label", "evcc"}, "tokens.create", `{"ok":true,"tokenSecret":"secret-once"}`, "secret-once", ""},
		{[]string{"tokens", "list"}, "tokens.list", `{"ok":true,"tokenSecret":"secret-once","tokens":[{"id":"id","label":"evcc","createdAt":"2026-01-01T00:00:00Z"}]}`, "evcc", "secret-once"},
		{[]string{"settings", "set", "--freshness", "600"}, "settings.set", `{"ok":true,"status":{"connectionState":"active","freshnessThresholdSeconds":600}}`, "600", ""},
	}
	for _, tt := range tests {
		t.Run(tt.operation, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "operator.sock")
			listener, err := net.Listen("unix", path)
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			result := make(chan string, 1)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					result <- err.Error()
					return
				}
				defer conn.Close()
				var request cliRequest
				if err := json.NewDecoder(conn).Decode(&request); err != nil {
					result <- err.Error()
					return
				}
				if _, err := conn.Write([]byte(tt.response)); err != nil {
					result <- err.Error()
					return
				}
				result <- request.Operation
			}()
			var output bytes.Buffer
			if err := runCLI(context.Background(), tt.args, path, nil, &output, &output); err != nil {
				t.Fatal(err)
			}
			if got := <-result; got != tt.operation {
				t.Fatalf("operation = %q, want %q", got, tt.operation)
			}
			if !strings.Contains(output.String(), tt.want) || (tt.notWant != "" && strings.Contains(output.String(), tt.notWant)) {
				t.Fatalf("unexpected output %q", output.String())
			}
		})
	}
}

func TestCLIRejectsInvalidInputsWithoutEcho(t *testing.T) {
	for _, args := range [][]string{
		{"operator", "init", "--password", "do-not-accept"},
		{"settings", "set", "--freshness", "0"},
	} {
		var output bytes.Buffer
		err := runCLI(context.Background(), args, "", nil, &output, &output)
		if err == nil || strings.Contains(err.Error()+output.String(), "do-not-accept") {
			t.Fatalf("invalid input accepted or echoed: %v", err)
		}
	}
	err := runCLI(context.Background(), []string{"connect"}, "", nil, &bytes.Buffer{}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "UI") {
		t.Fatalf("Connect did not direct the operator to the UI: %v", err)
	}
}
