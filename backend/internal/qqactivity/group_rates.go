package qqactivity

import "context"

// PublicGroupRate contains only the multiplier advertised for a public group.
type PublicGroupRate struct {
	ID             int64   `json:"id"`
	Name           string  `json:"name"`
	RateMultiplier float64 `json:"rate_multiplier"`
}

func (s *Store) PublicGroupRates(ctx context.Context) ([]PublicGroupRate, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,name,rate_multiplier FROM groups WHERE deleted_at IS NULL AND status='active' AND is_exclusive=FALSE AND subscription_type='standard' ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]PublicGroupRate, 0)
	for rows.Next() {
		var item PublicGroupRate
		if err := rows.Scan(&item.ID, &item.Name, &item.RateMultiplier); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}
