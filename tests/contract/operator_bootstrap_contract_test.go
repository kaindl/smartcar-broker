package contract_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"smartcar-broker/internal/operator"
)

func startBootstrapSocket(t *testing.T, db *sql.DB, authorizer contractConsoleAuthorizer) string {
	t.Helper()
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(parent, "operator.sock")
	socket, err := operator.ListenBootstrapSocket(db, path, os.Getgid(), authorizer)
	if err != nil {
		t.Fatalf("listen on protected bootstrap socket: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- socket.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := socket.Close(); err != nil {
			t.Errorf("close bootstrap socket: %v", err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("serve bootstrap socket: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Error("bootstrap socket did not stop after cancellation")
		}
	})
	return path
}

func TestBootstrapSocketRequiresOSAuthorizationAndProtectsSocket(t *testing.T) {
	ctx := context.Background()
	db := openOperatorContractStore(t, filepath.Join(t.TempDir(), "operator-bootstrap.db"))
	deniedPath := startBootstrapSocket(t, db, contractConsoleAuthorizer{
		err: errors.New("caller is not an authorized OS identity"),
	})

	if err := operator.BootstrapClient(ctx, deniedPath, []byte("correct horse battery staple"), []byte("correct horse battery staple")); err == nil {
		t.Fatal("bootstrap succeeded for an unauthorized peer")
	}

	var credentials int
	if err := db.QueryRow(`SELECT count(*) FROM operator_credentials`).Scan(&credentials); err != nil {
		t.Fatal(err)
	}
	if credentials != 0 {
		t.Fatal("unauthorized socket peer initialized operator credentials")
	}

	allowedPath := startBootstrapSocket(t, db, contractConsoleAuthorizer{})
	info, err := os.Stat(allowedPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o660 || info.Mode()&os.ModeSocket == 0 {
		t.Fatalf("bootstrap socket must be a mode-0660 Unix socket; got %v", info.Mode())
	}
	if err := operator.BootstrapClient(ctx, allowedPath, []byte("correct horse battery staple"), []byte("correct horse battery staple")); err != nil {
		t.Fatalf("authorized bootstrap: %v", err)
	}
	if err := operator.BootstrapClient(ctx, allowedPath, []byte("correct horse battery staple"), []byte("correct horse battery staple")); err == nil {
		t.Fatal("already initialized operator accepted another bootstrap")
	}
}

func TestBootstrapSocketRejectsUnprotectedParentAndExistingPath(t *testing.T) {
	db := openOperatorContractStore(t, filepath.Join(t.TempDir(), "operator-path-check.db"))
	parent := t.TempDir()
	path := filepath.Join(parent, "operator.sock")
	if err := os.Chmod(parent, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := operator.ListenBootstrapSocket(db, path, os.Getgid(), contractConsoleAuthorizer{}); err == nil {
		t.Fatal("socket was created in a world-writable parent directory")
	}

	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("not a socket"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := operator.ListenBootstrapSocket(db, path, os.Getgid(), contractConsoleAuthorizer{}); err == nil {
		t.Fatal("existing socket path was overwritten")
	}
}
