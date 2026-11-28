// Package startup performs the broker's one-time startup initialization.
package startup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"smartcar-broker/internal/broker"
	"smartcar-broker/internal/storage"
)

// SignalProvider retrieves supported telemetry for one provider vehicle.
type SignalProvider interface {
	FetchSignals(context.Context, string, string) ([]broker.SignalProjection, error)
}

// Config contains the durable state and provider for one broker start.
type Config struct {
	DB       *sql.DB
	Provider SignalProvider
	Now      func() time.Time
}

// Runner selects and initializes eligible vehicles at most once.
type Runner struct {
	db       *sql.DB
	provider SignalProvider
	now      func() time.Time
	started  atomic.Bool
}

var errSignalsUnavailable = errors.New("startup signals are unavailable")

// ErrRefreshIncomplete indicates provider failures were recorded successfully.
var ErrRefreshIncomplete = errors.New("startup refresh incomplete")

func NewRunner(config Config) (*Runner, error) {
	if config.DB == nil || config.Provider == nil {
		return nil, errors.New("startup runner requires storage and a provider")
	}
	if config.Now == nil {
		config.Now = time.Now
	}
	return &Runner{db: config.DB, provider: config.Provider, now: config.Now}, nil
}

// Run performs one initialization pass, then cannot be invoked again.
func (r *Runner) Run(ctx context.Context) error {
	if r == nil || ctx == nil || r.db == nil || r.provider == nil {
		return errors.New("startup initialization requires a runner and context")
	}
	if !r.started.CompareAndSwap(false, true) {
		return errors.New("startup initialization has already run")
	}
	started := r.now().UTC()
	if started.IsZero() || started.Before(time.Unix(0, 0)) {
		return errors.New("startup initialization has an invalid clock")
	}
	settings, err := broker.GetStartupRefreshConfiguration(ctx, r.db)
	if err != nil {
		return err
	}
	cleanupVehicles, err := broker.ListVehiclesRequiringCleanup(ctx, r.db)
	if err != nil {
		return err
	}
	cleanupFailed := false
	for _, vehicle := range cleanupVehicles {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := broker.RetryVehicleCleanup(ctx, r.db, vehicle.ProviderVehicleID); err != nil {
			cleanupFailed = true
		}
	}
	vehicles, err := broker.ListRegisteredVehicles(ctx, r.db)
	if err != nil {
		return err
	}
	if len(vehicles) == 0 {
		category := broker.FailureStorageUnavailable
		if cleanupFailed {
			if err := r.recordStartupOutcome(ctx, true, category); err != nil {
				return err
			}
		} else if err := r.recordStartupOutcome(ctx, false, category); err != nil {
			return err
		}
		return nil
	}
	connection, err := broker.GetConnection(ctx, r.db)
	if err != nil {
		return err
	}
	if connection.State != broker.ConnectionActive {
		return errors.New("startup initialization requires an active provider connection")
	}

	failed := cleanupFailed
	failureCategory := broker.FailureProviderUnavailable
	if cleanupFailed {
		failureCategory = broker.FailureStorageUnavailable
	}
	for _, vehicle := range vehicles {
		// Eligibility uses ManagedVehicle.registered and latestCachedDataObservationTime
		// with StartupRefreshConfiguration.freshnessThresholdSeconds.
		if !startupEligible(started, vehicle.LatestCachedDataObservationTime, int64(settings.FreshnessThresholdSeconds)) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		projections, fetchErr := r.provider.FetchSignals(ctx, connection.ProviderUserID.String(), vehicle.ProviderVehicleID.String())
		if err := ctx.Err(); err != nil {
			return err
		}
		category := "provider_unavailable"
		if fetchErr == nil {
			category = "provider_invalid_data"
			fetchErr = validateProjections(vehicle.ProviderVehicleID, projections)
			if errors.Is(fetchErr, errSignalsUnavailable) {
				category = "provider_unavailable"
			}
		}
		if fetchErr != nil {
			if err := storage.RecordStartupFailure(ctx, r.db, vehicle.ProviderVehicleID.String(), vehicle.RegistrationGeneration, r.now().UTC(), category); err != nil {
				return fmt.Errorf("record startup failure: %w", err)
			}
			failureCategory = broker.FailureCategory(category)
			failed = true
			continue
		}
		records := make([]storage.SignalProjectionRecord, 0, len(projections))
		var partialFailure broker.FailureCategory
		for _, projection := range projections {
			record := storage.SignalProjectionRecord{
				SignalCode: projection.SignalCode.String(), Unit: projection.Unit,
				ProviderRetrievalTime: projection.ProviderRetrievalTime,
				BrokerObservedTime:    projection.BrokerObservedTime,
				Source:                string(projection.Source), Error: string(projection.Error),
			}
			if projection.ValidatedValue != nil {
				record.ValidatedValue = projection.ValidatedValue.Bytes()
			}
			if projection.Error != "" {
				partialFailure = broker.FailureProviderInvalidData
				if projection.Error == broker.FailureProviderUnavailable {
					partialFailure = broker.FailureProviderUnavailable
				}
			}
			records = append(records, record)
		}
		// Commit rechecks ManagedVehicle.registrationGeneration.
		matched, err := storage.PersistStartupRefresh(ctx, r.db, vehicle.ProviderVehicleID.String(), vehicle.RegistrationGeneration, started, records)
		if err != nil {
			return fmt.Errorf("persist startup refresh: %w", err)
		}
		if matched && partialFailure != "" {
			if err := storage.RecordStartupFailure(ctx, r.db, vehicle.ProviderVehicleID.String(), vehicle.RegistrationGeneration, r.now().UTC(), string(partialFailure)); err != nil {
				return fmt.Errorf("record partial startup failure: %w", err)
			}
			failureCategory = partialFailure
			failed = true
		}
	}
	if err := r.recordStartupOutcome(ctx, failed, failureCategory); err != nil {
		return err
	}
	if failed {
		return ErrRefreshIncomplete
	}
	return nil
}

func (r *Runner) recordStartupOutcome(ctx context.Context, failed bool, category broker.FailureCategory) error {
	scope, err := broker.ParseFailureScope("startup_initialization")
	if err != nil {
		return err
	}
	if failed {
		return broker.RecordFailure(ctx, r.db, broker.FailureState{
			Scope: scope, SanitizedCategory: category, OccurredAt: r.now().UTC(),
		})
	}
	return broker.ClearFailure(ctx, r.db, scope)
}

func startupEligible(now time.Time, observed *time.Time, thresholdSeconds int64) bool {
	if observed == nil {
		return true
	}
	seconds := now.Unix() - observed.Unix()
	return seconds > thresholdSeconds || (seconds == thresholdSeconds && now.Nanosecond() > observed.Nanosecond())
}

func validateProjections(vehicleID broker.VehicleID, projections []broker.SignalProjection) error {
	seen := make(map[string]bool, len(projections))
	validValues := 0
	unavailable := false
	for _, projection := range projections {
		if err := broker.ValidateStartupProjection(vehicleID, projection); err != nil {
			return err
		}
		code := projection.SignalCode.String()
		if seen[code] {
			return errors.New("startup response contains duplicate signals")
		}
		seen[code] = true
		if projection.ValidatedValue != nil {
			validValues++
		} else if projection.Error == broker.FailureProviderUnavailable {
			unavailable = true
		}
	}
	if validValues == 0 {
		if unavailable {
			return errSignalsUnavailable
		}
		return errors.New("startup response contains no valid signals")
	}
	return nil
}
