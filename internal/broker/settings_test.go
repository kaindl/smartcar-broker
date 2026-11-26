package broker

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"smartcar-broker/internal/storage"
)

func openSettingsTestDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := storage.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close settings test database: %v", err)
		}
	})
	return db
}

func TestStartupRefreshThresholdDefaultsAndPersists(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "settings.db")
	db := openSettingsTestDB(t, path)

	settings, err := GetStartupRefreshConfiguration(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if settings.FreshnessThresholdSeconds != 300 {
		t.Fatalf("default threshold = %d, want 300", settings.FreshnessThresholdSeconds)
	}
	if err := SetStartupRefreshThreshold(ctx, db, 900); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []FreshnessThresholdSeconds{0, -1} {
		if err := SetStartupRefreshThreshold(ctx, db, invalid); err == nil {
			t.Errorf("invalid threshold %d accepted", invalid)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	reopened := openSettingsTestDB(t, path)
	settings, err = GetStartupRefreshConfiguration(ctx, reopened)
	if err != nil {
		t.Fatal(err)
	}
	if settings.FreshnessThresholdSeconds != 900 {
		t.Fatalf("reopened threshold = %d, want 900", settings.FreshnessThresholdSeconds)
	}
}

func TestFailureStateAcceptsSanitizedCategoriesOnly(t *testing.T) {
	ctx := context.Background()
	db := openSettingsTestDB(t, filepath.Join(t.TempDir(), "failure.db"))
	scope, err := ParseFailureScope("provider")
	if err != nil {
		t.Fatal(err)
	}
	occurredAt := time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)
	retryAt := occurredAt.Add(5 * time.Minute)

	for _, invalid := range []FailureState{
		{
			Scope:             scope,
			SanitizedCategory: FailureCategory("token=secret"),
			OccurredAt:        occurredAt,
		},
		{
			Scope:             scope,
			SanitizedCategory: FailureProviderUnavailable,
			OccurredAt:        occurredAt,
			RetryAt:           ptrTime(occurredAt.Add(-time.Second)),
		},
	} {
		if err := RecordFailure(ctx, db, invalid); err == nil {
			t.Errorf("unsafe failure state accepted: %+v", invalid)
		}
	}

	want := FailureState{
		Scope:             scope,
		SanitizedCategory: FailureProviderUnavailable,
		OccurredAt:        occurredAt,
		RetryAt:           &retryAt,
	}
	if err := RecordFailure(ctx, db, want); err != nil {
		t.Fatal(err)
	}
	got, err := GetFailure(ctx, db, scope)
	if err != nil {
		t.Fatal(err)
	}
	if got.Scope != want.Scope || got.SanitizedCategory != want.SanitizedCategory ||
		!got.OccurredAt.Equal(want.OccurredAt) || got.RetryAt == nil || !got.RetryAt.Equal(retryAt) {
		t.Fatalf("failure round trip = %+v, want %+v", got, want)
	}

	missing, err := ParseFailureScope("missing")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := GetFailure(ctx, db, missing); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing failure lookup error = %v, want sql.ErrNoRows", err)
	}
	if err := ClearFailure(ctx, db, scope); err != nil {
		t.Fatal(err)
	}
	if _, err := GetFailure(ctx, db, scope); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("resolved failure lookup error = %v, want sql.ErrNoRows", err)
	}
}

func ptrTime(value time.Time) *time.Time { return &value }
