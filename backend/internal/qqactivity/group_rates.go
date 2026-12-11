package qqactivity

import (
	"context"
	"database/sql"
	"time"
)

// PublicGroupRate contains only the multiplier advertised for a public group.
type PublicGroupRate struct {
	ID             int64                 `json:"id"`
	Name           string                `json:"name"`
	RateMultiplier float64               `json:"rate_multiplier"`
	AutoRateChange *PublicAutoRateChange `json:"auto_rate_change,omitempty"`
}

// Only advertised prices and timing are public; account costs stay private.
type PublicAutoRateChange struct {
	PreviousMultiplier float64    `json:"previous_multiplier"`
	Multiplier         float64    `json:"multiplier"`
	EffectiveAt        time.Time  `json:"effective_at"`
	AppliedAt          *time.Time `json:"applied_at,omitempty"`
	Immediate          bool       `json:"immediate"`
}

func (s *Store) PublicGroupRates(ctx context.Context) ([]PublicGroupRate, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT g.id,g.name,g.rate_multiplier,
 c.previous_multiplier,c.multiplier,c.effective_at,c.applied_at,c.immediate
 FROM groups g LEFT JOIN group_auto_rate_changes c ON c.group_id=g.id AND (
 (c.applied_at IS NULL AND g.auto_rate_enabled AND c.previous_multiplier=g.rate_multiplier)
 OR (c.applied_at IS NOT NULL AND c.multiplier=g.rate_multiplier))
 WHERE g.deleted_at IS NULL AND g.status='active' AND g.is_exclusive=FALSE
 AND g.subscription_type='standard' ORDER BY g.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]PublicGroupRate, 0)
	for rows.Next() {
		var item PublicGroupRate
		var previous, next sql.NullFloat64
		var effective, applied sql.NullTime
		var immediate sql.NullBool
		if err := rows.Scan(&item.ID, &item.Name, &item.RateMultiplier, &previous, &next, &effective, &applied, &immediate); err != nil {
			return nil, err
		}
		if effective.Valid {
			item.AutoRateChange = &PublicAutoRateChange{PreviousMultiplier: previous.Float64, Multiplier: next.Float64, EffectiveAt: effective.Time, Immediate: immediate.Bool}
			if applied.Valid {
				item.AutoRateChange.AppliedAt = &applied.Time
			}
		}
		items = append(items, item)
	}
	return items, rows.Err()
}
