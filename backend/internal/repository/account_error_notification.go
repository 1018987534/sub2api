package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
)

type accountErrorNotificationRepository struct{ db *sql.DB }

func NewAccountErrorNotificationRepository(db *sql.DB) service.AccountErrorNotificationRepository {
	return &accountErrorNotificationRepository{db: db}
}

func (r *accountErrorNotificationRepository) Claim(ctx context.Context) (*service.AccountErrorNotification, error) {
	event := &service.AccountErrorNotification{}
	err := r.db.QueryRowContext(ctx, `WITH candidate AS (
		SELECT id FROM account_error_notifications
		WHERE outcome='pending' AND available_at<=NOW()
		AND (lease_until IS NULL OR lease_until<=NOW())
		ORDER BY available_at, id LIMIT 1 FOR UPDATE SKIP LOCKED
	) UPDATE account_error_notifications n
	SET lease_token=$1, lease_until=NOW()+INTERVAL '2 minutes', attempts=n.attempts+1
	FROM candidate c WHERE n.id=c.id
	RETURNING n.id,n.account_id,n.account_name,n.platform,n.recipient,n.occurred_at,n.attempts,n.lease_token`, uuid.NewString()).Scan(
		&event.ID, &event.AccountID, &event.AccountName, &event.Platform, &event.Recipient, &event.OccurredAt, &event.Attempts, &event.LeaseToken)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return event, nil
}

func (r *accountErrorNotificationRepository) Complete(ctx context.Context, event *service.AccountErrorNotification, outcome string) error {
	if outcome != "sent" && outcome != "cancelled" {
		return fmt.Errorf("invalid account error notification outcome")
	}
	result, err := r.db.ExecContext(ctx, `UPDATE account_error_notifications
		SET outcome=$3,completed_at=NOW(),lease_token=NULL,lease_until=NULL
		WHERE id=$1 AND lease_token=$2 AND outcome='pending'`, event.ID, event.LeaseToken, outcome)
	return accountErrorDeliveryUpdated(result, err)
}

func (r *accountErrorNotificationRepository) Retry(ctx context.Context, event *service.AccountErrorNotification, delay time.Duration) error {
	result, err := r.db.ExecContext(ctx, `UPDATE account_error_notifications
		SET available_at=NOW()+($3*INTERVAL '1 second'),lease_token=NULL,lease_until=NULL
		WHERE id=$1 AND lease_token=$2 AND outcome='pending'`, event.ID, event.LeaseToken, delay.Seconds())
	return accountErrorDeliveryUpdated(result, err)
}

func accountErrorDeliveryUpdated(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count != 1 {
		return fmt.Errorf("account error notification lease changed")
	}
	return err
}

func (r *accountErrorNotificationRepository) PurgeCompleted(ctx context.Context) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM account_error_notifications WHERE id IN (
		SELECT id FROM account_error_notifications WHERE completed_at<NOW()-INTERVAL '30 days' LIMIT 100)`)
	return err
}
