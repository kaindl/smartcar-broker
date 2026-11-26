// Command smartcar-broker is the broker daemon and local operator CLI.
package main

import (
	"database/sql"
	"net/http"
	"time"

	"smartcar-broker/internal/clientapi"
)

func clientAPIHandler(db *sql.DB, now func() time.Time) http.Handler {
	return clientapi.NewRoutes(db, now)
}

func main() {}
