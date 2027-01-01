package repository

import (
	"context"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestCapabilityHistoryIsExcludedFromNormalSettingsRefresh(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })
	mock.ExpectQuery("SELECT .*FROM .*settings.*WHERE NOT .*key.*LIKE").
		WithArgs(strings.ReplaceAll(service.CapabilityScoreSettingPrefix, "_", `\_`) + "%").
		WillReturnRows(sqlmock.NewRows([]string{"id", "key", "value", "updated_at"}).AddRow(1, "site_name", "Site", time.Now()))
	rows, err := NewSettingRepository(client).GetAll(context.Background())
	require.NoError(t, err)
	require.Equal(t, map[string]string{"site_name": "Site"}, rows)
	require.NoError(t, mock.ExpectationsWereMet())
}
