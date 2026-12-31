package repository

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
	"strings"
	"testing"
	"testing/fstest"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/group"
)

type candidateGroupQueryMatcher func(expected, actual string) error

func (m candidateGroupQueryMatcher) Match(expected, actual string) error {
	return m(expected, actual)
}

func TestCandidateGroupDefaultQueryOmitsDeferred8KColumn(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(candidateGroupQueryMatcher(func(expected, actual string) error {
		if !strings.Contains(actual, "\"groups\"") {
			return fmt.Errorf("unexpected group query: %s", actual)
		}
		contains8K := strings.Contains(actual, group.FieldImagePrice8k)
		if (expected == "candidate" && contains8K) || (expected == "promoted" && !contains8K) {
			return fmt.Errorf("unexpected deferred 8K projection for %s: %s", expected, actual)
		}
		return nil
	})))
	require.NoError(t, err)
	defer db.Close()

	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	defer client.Close()
	originalProvider := group.QueryColumnsProvider
	defer func() { group.QueryColumnsProvider = originalProvider }()

	for _, tc := range []struct {
		name     string
		provider func() []string
	}{
		{name: "candidate", provider: candidateGroupQueryColumnsWithoutImagePrice8K},
		{name: "promoted", provider: func() []string { return group.Columns }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			group.QueryColumnsProvider = tc.provider
			mock.ExpectQuery(tc.name).WillReturnRows(sqlmock.NewRows(tc.provider()))
			_, err := client.Group.Query().All(context.Background())
			require.NoError(t, err)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestAPIKeyAuthGroupProjectionDefers8KUntilPromotion(t *testing.T) {
	candidate := apiKeyAuthGroupProjection(false)
	promoted := apiKeyAuthGroupProjection(true)
	require.NotContains(t, candidate, group.FieldImagePrice8k)
	require.Contains(t, promoted, group.FieldImagePrice8k)
	require.Equal(t, len(candidate)+1, len(promoted))
}

func TestReleaseCandidateOnlyDefersReviewedMigrations(t *testing.T) {
	for _, tc := range []struct {
		name        string
		missing     bool
		badChecksum bool
		accepted    bool
	}{
		{"253_group_image_price_8k.sql", true, false, true},
		{"253_group_image_price_8k.sql", false, true, false},
		{"254_allow_8k_image_usage.sql", true, false, true},
		{"254_allow_8k_image_usage.sql", false, true, false},
		{"254_allow_8k_image_usage.sql", false, false, true},
		{"254_other_schema.sql", true, false, false},
		{"255_recreate_ops_alert_silences.sql", true, false, true},
		{"255_recreate_ops_alert_silences.sql", false, true, false},
		{"255_recreate_ops_alert_silences.sql", false, false, true},
		{"255_other_schema.sql", true, false, false},
		{"253_feedback_submissions.sql", true, false, false},
		{"266_stateless_live_model_following.sql", true, false, true},
		{"267_new_schema.sql", true, false, false},
		{"270_intelligence_degraded_events.sql", true, false, true},
		{"270_intelligence_degraded_events.sql", false, true, false},
		{"270_intelligence_degraded_events.sql", false, false, true},
		{"270_other.sql", true, false, false},
		{"265_group_auto_rate_notice.sql", true, false, false},
		{"266_stateless_live_model_following.sql", false, true, false},
		{"266_stateless_live_model_following.sql", false, false, true},
	} {
		t.Run(tc.name+fmt.Sprint(tc.missing, tc.badChecksum), func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer db.Close()
			content := "SELECT 1;"
			query := mock.ExpectQuery("SELECT checksum FROM schema_migrations WHERE filename").WithArgs(tc.name)
			if tc.missing {
				query.WillReturnError(sql.ErrNoRows)
			} else {
				sum := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
				if tc.badChecksum {
					sum = "untrusted"
				}
				query.WillReturnRows(sqlmock.NewRows([]string{"checksum"}).AddRow(sum))
			}
			err = validateCandidateMigrations(context.Background(), db, fstest.MapFS{tc.name: &fstest.MapFile{Data: []byte(content)}})
			if tc.accepted {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}
