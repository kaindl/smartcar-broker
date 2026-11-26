// Package clientapi implements private app-token-authenticated read endpoints.
package clientapi

import (
	"database/sql"
	"net/http"
	"strings"

	"smartcar-broker/internal/broker"
)

// AppTokenAuth returns HTTP middleware that accepts only active application
// bearer tokens. Operator sessions, query parameters, and other schemes are
// deliberately not authentication sources for the client API.
func AppTokenAuth(db *sql.DB) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			values := r.Header.Values("Authorization")
			if len(values) != 1 {
				writeUnauthorized(w)
				return
			}
			fields := strings.Fields(values[0])
			if len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") {
				writeUnauthorized(w)
				return
			}
			if db == nil {
				http.Error(w, "service unavailable", http.StatusServiceUnavailable)
				return
			}
			valid, err := broker.VerifyAppToken(r.Context(), db, fields[1])
			if err != nil {
				http.Error(w, "service unavailable", http.StatusServiceUnavailable)
				return
			}
			if !valid {
				writeUnauthorized(w)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func writeUnauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="smartcar-broker"`)
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}
