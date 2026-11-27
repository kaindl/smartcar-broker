// Command smartcar-broker is the broker daemon and local operator CLI.
package main

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"smartcar-broker/internal/clientapi"
)

func clientAPIHandler(db *sql.DB, now func() time.Time) http.Handler {
	return clientapi.NewRoutes(db, now)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var err error
	if len(os.Args) == 2 && os.Args[1] == "serve" {
		err = runServer(ctx, os.Getenv)
	} else {
		socketPath := os.Getenv("SMARTCAR_BROKER_SOCKET")
		if socketPath == "" {
			socketPath = operatorSocketPath
		}
		err = runCLI(ctx, os.Args[1:], socketPath, os.Stdin, os.Stdout, os.Stderr)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
