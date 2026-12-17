package service

import (
	"context"
	"errors"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestAccountRetryCycleSequences(t *testing.T) {
	for _, tc := range []struct {
		name     string
		ids      []int64
		expected []int64
	}{
		{"single", []int64{1}, []int64{1, 1, 1, 1, 1, 1}},
		{"two", []int64{1, 2}, []int64{1, 2, 1, 2, 1, 2}},
		{"three", []int64{1, 2, 3}, []int64{1, 2, 3, 1, 2, 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cycle := NewAccountRetryCycle(nil, nil)
			var sequence []int64
			for searches := 0; len(sequence) < len(tc.expected) && searches < 50; searches++ {
				var id int64
				for _, n := range tc.ids {
					if _, bad := cycle.Excluded[n]; !bad {
						id = n
						break
					}
				}
				if id == 0 {
					require.True(t, cycle.RetrySelection(context.Background(), nil, ErrNoAvailableAccounts))
					continue
				}
				sequence = append(sequence, id)
				cycle.RecordFailure(id)
			}
			require.Equal(t, tc.expected, sequence)
		})
	}
}
func TestAccountRetryCyclePreservesHardConstraints(t *testing.T) {
	ctx := context.Background()
	c := NewAccountRetryCycle(nil, nil)
	c.RecordFailure(1)
	c.RecordFailure(2)
	c.RejectAccount(2)
	c.RejectAccount(7)
	require.False(t, c.RetrySelection(ctx, nil, errors.New("database offline")))
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	require.False(t, c.RetrySelection(canceled, nil, ErrNoAvailableAccounts))
	require.False(t, c.RetrySelection(ctx, &AccountSelectionResult{Account: &Account{ID: 3}}, nil))
	require.True(t, c.RetrySelection(ctx, nil, ErrNoAvailableAccounts))
	require.NotContains(t, c.Excluded, int64(1))
	require.Contains(t, c.Excluded, int64(2))
	require.Contains(t, c.Excluded, int64(7))
	require.False(t, c.RetrySelection(ctx, nil, ErrNoAvailableAccounts), "unavailable pool cannot spin")
}

func TestAccountRetryCycleNeverRecyclesCredentialOrCompatibilityVeto(t *testing.T) {
	for _, stage := range []GatewayFailureStage{GatewayFailureStageAccountAuth, GatewayFailureStageRequestCompatibility} {
		c := NewAccountRetryCycle(nil, nil)
		c.RecordFailure(1, &UpstreamFailoverError{Stage: stage})
		require.False(t, c.RetrySelection(context.Background(), nil, ErrNoAvailableAccounts))
		require.Contains(t, c.Excluded, int64(1))
	}
}
