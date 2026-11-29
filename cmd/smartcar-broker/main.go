// Command smartcar-broker is the broker daemon and local operator CLI.
package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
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

const usage = `Usage: smartcar-broker [--config PATH | --config=PATH] COMMAND
       smartcar-broker [--config PATH | --config=PATH] --help

Options:
  --config PATH  Select the deployment configuration file.
                 Default: /etc/smartcar-broker/config.yaml
  --help         Show this help without loading configuration.

Commands:
  serve                          Start the broker service.
  status                         Show connection and freshness status.
  operator init                  Initialize the operator account.
  vehicles list                  List vehicles.
  vehicles register ID           Register a vehicle.
  vehicles unregister ID         Unregister a vehicle.
  vehicles cleanup ID            Retry vehicle cleanup.
  tokens list                    List application tokens.
  tokens create --label LABEL    Create an application token.
  tokens revoke ID               Revoke an application token.
  settings set --freshness SECONDS  Set the freshness threshold.

Smartcar Connect is available in the operator UI.
`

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
	if len(args) == 1 && args[0] == "--help" {
		_, err := fmt.Fprint(os.Stdout, usage)
		return err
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
	var debug *log.Logger
	if deployment.Logging.Verbose {
		debug = log.New(os.Stderr, "debug: ", log.LstdFlags)
		debug.Print("configuration loaded")
	}
	if service {
		debugLog(debug, "validating service configuration")
		settings, err := deployment.ValidateService()
		if err != nil {
			return fmt.Errorf("configuration %s: %w", strconv.QuoteToASCII(path), err)
		}
		if err := runServer(ctx, settings, debug); err != nil {
			return fmt.Errorf("configuration %s: %w", strconv.QuoteToASCII(path), err)
		}
		return nil
	}
	socket, err := deployment.SocketPath()
	if err != nil {
		return fmt.Errorf("configuration %s: %w", strconv.QuoteToASCII(path), err)
	}
	debugLog(debug, "connecting to operator socket")
	if err := runCLI(ctx, args, socket, os.Stdin, os.Stdout, os.Stderr); err != nil {
		return fmt.Errorf("configuration %s: %w", strconv.QuoteToASCII(path), err)
	}
	debugLog(debug, "operator command completed")
	return nil
}
