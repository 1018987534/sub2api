package repository

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
	"testing"
	"testing/fstest"
)

func TestReleaseCandidateOnlyDefersReviewedDataCleanup(t *testing.T) {
	for _, tc := range []struct {
		name        string
		missing     bool
		badChecksum bool
		accepted    bool
	}{
		{"266_stateless_live_model_following.sql", true, false, true},
		{"267_new_schema.sql", true, false, false},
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
