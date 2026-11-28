//go:build linux

package operator

import (
	"context"
	"testing"
)

func TestLinuxOperatorAuthorizer(t *testing.T) {
	authorizer := LinuxOperatorAuthorizer{OwnerUID: 1001, GroupID: 2001}
	tests := []struct {
		name string
		peer ConsolePeer
		want bool
	}{
		{"owner", ConsolePeer{PID: 1, UID: 1001, GID: 3001}, true},
		{"primary group", ConsolePeer{PID: 1, UID: 1002, GID: 2001}, true},
		{"supplementary group", ConsolePeer{PID: 1, UID: 1002, GID: 3001, Groups: []uint32{3002, 2001}}, true},
		{"unauthorized", ConsolePeer{PID: 1, UID: 1002, GID: 3001, Groups: []uint32{3002}}, false},
		{"missing peer", ConsolePeer{UID: 1001, GID: 2001}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := authorizer.AuthorizeConsole(context.Background(), tt.peer)
			if (err == nil) != tt.want {
				t.Fatalf("authorization error = %v, want authorized = %v", err, tt.want)
			}
		})
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := authorizer.AuthorizeConsole(ctx, ConsolePeer{PID: 1, UID: 1001}); err == nil {
		t.Fatal("authorized a peer with a canceled context")
	}
}
