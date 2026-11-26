package ingress

import (
	"context"
	"database/sql"
	"errors"

	"smartcar-broker/internal/broker"
	"smartcar-broker/internal/storage"
)

// SQLiteNotificationStore joins webhook signal validation to the durable
// transaction so accepted events update raw and projected caches together.
type SQLiteNotificationStore struct {
	DB *sql.DB
}

func (s SQLiteNotificationStore) PersistNotification(ctx context.Context, notification broker.Notification) error {
	if s.DB == nil {
		return errors.New("notification storage is unavailable")
	}
	record := storage.NotificationRecord{
		EventID:         notification.EventID.String(),
		VehicleID:       notification.VehicleID.String(),
		Sequence:        notification.Sequence,
		ReceivedAt:      notification.ReceivedAt,
		JSONBytes:       notification.JSONBytes.Bytes(),
		ProcessingState: string(notification.ProcessingState),
	}
	if notification.ProcessingState == broker.NotificationAccepted {
		projections, err := broker.ProjectWebhookSignals(notification)
		if err != nil {
			return err
		}
		record.Projections = make([]storage.SignalProjectionRecord, 0, len(projections))
		for _, projection := range projections {
			if projection.ValidatedValue == nil && projection.Error == "" {
				continue
			}
			projectionRecord := storage.SignalProjectionRecord{
				SignalCode:            projection.SignalCode.String(),
				Unit:                  projection.Unit,
				ProviderRetrievalTime: projection.ProviderRetrievalTime,
				BrokerObservedTime:    projection.BrokerObservedTime,
				Source:                string(projection.Source),
				Error:                 string(projection.Error),
			}
			if projection.ValidatedValue != nil {
				projectionRecord.ValidatedValue = projection.ValidatedValue.Bytes()
			}
			record.Projections = append(record.Projections, projectionRecord)
		}
	}
	return storage.PersistNotification(ctx, s.DB, record)
}
