// Command smartcar-broker is the broker daemon and local operator CLI.
package main

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"smartcar-broker/internal/clientapi"
	"smartcar-broker/internal/config"
)

func clientAPIHandler(db *sql.DB, now func() time.Time) http.Handler {
	return clientapi.NewRoutes(db, now)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := runCommand(ctx, os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func runCommand(ctx context.Context, args []string) error {
	path := config.DefaultConfigPath
	if len(args) > 0 && args[0] == "--config" {
		if len(args) < 2 || args[1] == "" || strings.HasPrefix(args[1], "-") {
			return fmt.Errorf("invalid --config option")
		}
		path, args = args[1], args[2:]
	} else if len(args) > 0 && strings.HasPrefix(args[0], "--config=") {
		path, args = strings.TrimPrefix(args[0], "--config="), args[1:]
		if path == "" {
			return fmt.Errorf("invalid --config option")
		}
	}
	for _, arg := range args {
		if arg == "--config" || strings.HasPrefix(arg, "--config=") {
			return fmt.Errorf("invalid or misplaced --config option")
		}
	}
	if len(args) == 1 && args[0] == "connect" {
		return runCLI(ctx, args, "", os.Stdin, os.Stdout, os.Stderr)
	}
	service := len(args) == 1 && args[0] == "serve"
	init := len(args) == 2 && args[0] == "operator" && args[1] == "init"
	if !service && !init {
		if _, err := parseCLIRequest(args); err != nil {
			return err
		}
	}
	deployment, err := config.LoadDeployment(path)
	if err != nil {
		return err
	}
	if service {
		settings, err := deployment.ValidateService()
		if err != nil {
			return fmt.Errorf("configuration %s: %w", strconv.QuoteToASCII(path), err)
		}
		if err := runServer(ctx, settings); err != nil {
			return fmt.Errorf("configuration %s: %w", strconv.QuoteToASCII(path), err)
		}
		return nil
	}
	socket, err := deployment.SocketPath()
	if err != nil {
		return fmt.Errorf("configuration %s: %w", strconv.QuoteToASCII(path), err)
	}
	if err := runCLI(ctx, args, socket, os.Stdin, os.Stdout, os.Stderr); err != nil {
		return fmt.Errorf("configuration %s: %w", strconv.QuoteToASCII(path), err)
	}
	return nil
}
