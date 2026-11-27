package operator

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"

	"smartcar-broker/internal/broker"
)

func (u *uiRoutes) authorizedForm(w http.ResponseWriter, r *http.Request) bool {
	if _, ok := u.authenticate(w, r); !ok {
		return false
	}
	if err := parseOperatorForm(w, r); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return false
	}
	if !u.validFormCSRF(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return false
	}
	return true
}

func (u *uiRoutes) createToken(w http.ResponseWriter, r *http.Request) {
	if !u.authorizedForm(w, r) {
		return
	}
	labels := r.PostForm["label"]
	if len(labels) != 1 {
		http.Error(w, "invalid token label", http.StatusBadRequest)
		return
	}
	label, err := broker.NewAppTokenLabel(labels[0])
	if err != nil {
		http.Error(w, "invalid token label", http.StatusBadRequest)
		return
	}
	_, secret, err := broker.CreateAppToken(r.Context(), u.db, label, u.now())
	if err != nil {
		writeOperatorUnavailable(w)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if err := u.tmpl.ExecuteTemplate(w, "token-created", struct {
		Label  string
		Secret string
	}{Label: label.String(), Secret: secret}); err != nil {
		writeOperatorUnavailable(w)
	}
}

func (u *uiRoutes) revokeToken(w http.ResponseWriter, r *http.Request) {
	if !u.authorizedForm(w, r) {
		return
	}
	ids := r.PostForm["tokenId"]
	if len(ids) != 1 {
		http.Error(w, "invalid token ID", http.StatusBadRequest)
		return
	}
	id, err := broker.ParseAppTokenID(ids[0])
	if err != nil {
		http.Error(w, "invalid token ID", http.StatusBadRequest)
		return
	}
	if err := broker.RevokeAppToken(r.Context(), u.db, id, u.now()); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "token not found", http.StatusNotFound)
		} else {
			writeOperatorUnavailable(w)
		}
		return
	}
	http.Redirect(w, r, "/ui", http.StatusSeeOther)
}

func (u *uiRoutes) updateSettings(w http.ResponseWriter, r *http.Request) {
	if !u.authorizedForm(w, r) {
		return
	}
	values := r.PostForm["freshnessSeconds"]
	if len(values) != 1 {
		http.Error(w, "invalid freshness threshold", http.StatusBadRequest)
		return
	}
	seconds, err := strconv.ParseInt(values[0], 10, 64)
	if err != nil {
		http.Error(w, "invalid freshness threshold", http.StatusBadRequest)
		return
	}
	threshold, err := broker.NewFreshnessThresholdSeconds(seconds)
	if err != nil {
		http.Error(w, "invalid freshness threshold", http.StatusBadRequest)
		return
	}
	if err := broker.SetStartupRefreshThreshold(r.Context(), u.db, threshold); err != nil {
		writeOperatorUnavailable(w)
		return
	}
	http.Redirect(w, r, "/ui", http.StatusSeeOther)
}
