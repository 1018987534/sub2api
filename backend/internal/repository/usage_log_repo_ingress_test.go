package repository

import (
	"context"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/stretchr/testify/require"
)

func TestUsageLogRepositoryIngressReadPaths(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &usageLogRepository{sql: db}
	ctx := context.Background()
	start := time.Date(2026, 11, 29, 16, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 1)
	const ingress = "vmiss-us-02"

	mock.ExpectQuery(`SELECT DISTINCT ingress_node_id FROM usage_logs WHERE ingress_node_id IS NOT NULL AND TRIM\(ingress_node_id\) <> '' AND created_at >= \$1 AND created_at < \$2`).
		WithArgs(start, end).
		WillReturnRows(sqlmock.NewRows([]string{"ingress_node_id"}).AddRow("dmit-us-01").AddRow(ingress))
	ids, err := repo.ListIngressNodeIDs(ctx, &start, &end)
	require.NoError(t, err)
	require.Equal(t, []string{"dmit-us-01", ingress}, ids)

	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM usage_logs WHERE instance_id = \$1 AND ingress_node_id = \$2`).
		WithArgs("ovh-us-01", ingress).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
	mock.ExpectQuery(`FROM usage_logs WHERE instance_id = \$1 AND ingress_node_id = \$2 ORDER BY id DESC LIMIT \$3 OFFSET \$4`).
		WithArgs("ovh-us-01", ingress, 20, 0).
		WillReturnRows(sqlmock.NewRows([]string{"id"}))
	_, page, err := repo.ListWithFilters(ctx, pagination.PaginationParams{Page: 1, PageSize: 20}, usagestats.UsageLogFilters{
		InstanceID: "ovh-us-01", IngressNodeID: ingress, ExactTotal: true,
	})
	require.NoError(t, err)
	require.Zero(t, page.Total)

	filters := usagestats.UsageLogFilters{IngressNodeID: ingress, StartTime: &start, EndTime: &end}
	mock.ExpectQuery(`(?s)FROM usage_logs WHERE ingress_node_id = \$1 AND created_at >= \$2 AND created_at < \$3.*GROUP BY GROUPING SETS`).
		WithArgs(ingress, start, end).
		WillReturnRows(sqlmock.NewRows([]string{"requests"}))
	_, err = repo.GetStatsWithFilters(ctx, filters)
	require.NoError(t, err)

	mock.ExpectQuery(`FROM usage_logs WHERE created_at >= \$1 AND created_at < \$2 AND ingress_node_id = \$3 GROUP BY date`).
		WithArgs(start, end, ingress).
		WillReturnRows(sqlmock.NewRows([]string{"date"}))
	_, err = repo.GetUsageTrendWithUsageFilters(ctx, start, end, "day", filters)
	require.NoError(t, err)

	mock.ExpectQuery(`FROM usage_logs WHERE created_at >= \$1 AND created_at < \$2 AND ingress_node_id = \$3 GROUP BY`).
		WithArgs(start, end, ingress).
		WillReturnRows(sqlmock.NewRows([]string{"model"}))
	_, err = repo.GetModelStatsWithUsageFiltersBySource(ctx, start, end, filters, usagestats.ModelSourceRequested)
	require.NoError(t, err)

	mock.ExpectQuery(`(?s)FROM usage_logs ul LEFT JOIN groups g .* AND ul.ingress_node_id = \$3 GROUP BY`).
		WithArgs(start, end, ingress).
		WillReturnRows(sqlmock.NewRows([]string{"group_id"}))
	_, err = repo.GetGroupStatsWithUsageFilters(ctx, start, end, filters)
	require.NoError(t, err)

	mock.ExpectQuery(`(?s)FROM usage_logs ul LEFT JOIN users u .* AND ul.ingress_node_id = \$3 GROUP BY`).
		WithArgs(start, end, ingress).
		WillReturnRows(sqlmock.NewRows([]string{"user_id"}))
	_, err = repo.GetUserBreakdownStats(ctx, start, end, usagestats.UserBreakdownDimension{IngressNodeID: ingress}, 50)
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}
