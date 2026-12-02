package admin

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type supplierPGAdmin struct {
	service.AdminService
	db *sql.DB
}

func (s *supplierPGAdmin) CreateAccount(ctx context.Context, input *service.CreateAccountInput) (*service.Account, error) {
	credentials, err := json.Marshal(input.Credentials)
	if err != nil {
		return nil, err
	}
	extra, err := json.Marshal(input.Extra)
	if err != nil {
		return nil, err
	}
	var id int64
	err = s.db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,credentials,extra) VALUES($1,$2,$3,$4::jsonb,$5::jsonb) RETURNING id`, input.Name, input.Platform, input.Type, string(credentials), string(extra)).Scan(&id)
	if err != nil {
		return nil, err
	}
	return s.GetAccount(ctx, id)
}

func (s *supplierPGAdmin) GetAccount(ctx context.Context, id int64) (*service.Account, error) {
	a := &service.Account{ID: id}
	var credentials, extra []byte
	err := s.db.QueryRowContext(ctx, `SELECT name,platform,type,credentials,extra FROM accounts WHERE id=$1 AND deleted_at IS NULL`, id).Scan(&a.Name, &a.Platform, &a.Type, &credentials, &extra)
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(credentials, &a.Credentials); err != nil {
		return nil, err
	}
	err = json.Unmarshal(extra, &a.Extra)
	return a, err
}
func (s *supplierPGAdmin) GetAccountsByIDs(ctx context.Context, ids []int64) ([]*service.Account, error) {
	result := []*service.Account{}
	for _, id := range ids {
		a, err := s.GetAccount(ctx, id)
		if err != nil {
			return nil, err
		}
		result = append(result, a)
	}
	return result, nil
}

func TestManualSupplierPostgres(t *testing.T) {
	dsn := os.Getenv("SUB2API_MODEL_SYNC_TEST_DSN")
	if dsn == "" {
		t.Skip("requires disposable local PostgreSQL")
	}
	ctx := context.Background()
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	var name string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT current_database()").Scan(&name))
	require.True(t, strings.HasPrefix(name, "sub2api_model_sync_test"))
	require.NoError(t, repository.ApplyMigrations(ctx, db))
	handler := NewUpstreamSupplierHandler(db, &AccountHandler{adminService: &supplierPGAdmin{db: db}})
	router := gin.New()
	router.GET("/suppliers", handler.List)
	router.POST("/suppliers", handler.Save)
	router.PUT("/suppliers/:supplierID", handler.Save)
	router.POST("/suppliers/:supplierID/merge", handler.Merge)
	router.GET("/suppliers/:supplierID/accounts", handler.Accounts)
	router.POST("/suppliers/:supplierID/associations", handler.Associate)
	router.POST("/suppliers/:supplierID/accounts", handler.CreateAccount)
	request := func(method, path string, body any) (int, map[string]any) {
		encoded, err := json.Marshal(body)
		require.NoError(t, err)
		r := httptest.NewRequest(method, path, bytes.NewReader(encoded))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		var result map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
		return w.Code, result
	}
	supplier := func(name, base string) int64 {
		var id int64
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO manual_upstream_suppliers(name,base_url) VALUES($1,$2) RETURNING id`, name, base).Scan(&id))
		return id
	}
	account := func(supplierID int64, base string) int64 {
		extra := map[string]any{"quota_used": 91, "upstream_model_sync_enabled": false}
		if supplierID > 0 {
			extra["manual_supplier_id"] = strconv.FormatInt(supplierID, 10)
		}
		credentials, _ := json.Marshal(map[string]any{"api_key": "fixture", "base_url": base, "model_mapping": map[string]string{"old": "old"}})
		metadata, _ := json.Marshal(extra)
		var id int64
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,credentials,extra,concurrency,priority,rate_multiplier,status,schedulable) VALUES('merge fixture','deepseek','apikey',$1::jsonb,$2::jsonb,3,2,0.06,'active',false) RETURNING id`, string(credentials), string(metadata)).Scan(&id))
		return id
	}
	snapshot := func(id int64) string {
		var value string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT jsonb_build_object('credentials',credentials,'extra',extra-'manual_supplier_id','concurrency',concurrency,'priority',priority,'rate_multiplier',rate_multiplier,'status',status,'schedulable',schedulable,'groups',(SELECT jsonb_agg(group_id ORDER BY group_id) FROM account_groups WHERE account_id=accounts.id))::text FROM accounts WHERE id=$1`, id).Scan(&value))
		return value
	}
	source := supplier("HT fixture", "https://ai.fixture.invalid")
	target := supplier("Huangtao fixture", "https://zl.fixture.invalid")
	ids := []int64{account(source, "https://ai.fixture.invalid"), account(source, "https://ai.fixture.invalid/v1"), account(target, "https://zl.fixture.invalid")}
	before := map[int64]string{}
	for _, id := range ids {
		before[id] = snapshot(id)
	}

	t.Run("atomic merge preserves accounts gateways metadata and replays", func(t *testing.T) {
		code, body := request("POST", fmt.Sprintf("/suppliers/%d/merge", source), map[string]any{"target_supplier_id": target})
		require.Equal(t, 200, code, body)
		require.Equal(t, float64(2), body["data"].(map[string]any)["moved_accounts"])
		var merged sql.NullInt64
		require.NoError(t, db.QueryRowContext(ctx, `SELECT merged_into_id FROM manual_upstream_suppliers WHERE id=$1`, source).Scan(&merged))
		require.Equal(t, target, merged.Int64)
		for _, id := range ids {
			require.Equal(t, before[id], snapshot(id))
			var current string
			require.NoError(t, db.QueryRowContext(ctx, `SELECT extra->>'manual_supplier_id' FROM accounts WHERE id=$1`, id).Scan(&current))
			require.Equal(t, strconv.FormatInt(target, 10), current)
		}
		code, body = request("GET", "/suppliers", nil)
		require.Equal(t, 200, code)
		active := body["data"].([]any)
		for _, item := range active {
			value := item.(map[string]any)
			require.NotEqual(t, float64(source), value["id"])
			if value["id"] == float64(target) {
				require.Equal(t, float64(3), value["account_count"])
				require.Equal(t, []any{"https://ai.fixture.invalid"}, value["gateway_urls"])
			}
		}
		code, body = request("POST", fmt.Sprintf("/suppliers/%d/merge", source), map[string]any{"target_supplier_id": target})
		require.Equal(t, 200, code)
		require.Equal(t, true, body["data"].(map[string]any)["replayed"])
		code, _ = request("POST", fmt.Sprintf("/suppliers/%d/merge", target), map[string]any{"target_supplier_id": source})
		require.Equal(t, 409, code)
		code, _ = request("POST", fmt.Sprintf("/suppliers/%d/merge", target), map[string]any{"target_supplier_id": target})
		require.Equal(t, 400, code)
	})

	t.Run("aliases accept root and versioned keys but exclude other hosts", func(t *testing.T) {
		eligible := account(0, "https://ai.fixture.invalid/v1/")
		wrong := account(0, "https://other.fixture.invalid")
		code, body := request("GET", fmt.Sprintf("/suppliers/%d/accounts?candidates=true", target), nil)
		require.Equal(t, 200, code, body)
		candidates := body["data"].([]any)
		found := false
		for _, item := range candidates {
			id := item.(map[string]any)["id"]
			require.NotEqual(t, float64(wrong), id)
			found = found || id == float64(eligible)
		}
		require.True(t, found)
		code, body = request("POST", fmt.Sprintf("/suppliers/%d/associations", target), map[string]any{"account_id": eligible})
		require.Equal(t, 200, code, body)
		code, _ = request("POST", fmt.Sprintf("/suppliers/%d/associations", target), map[string]any{"account_id": wrong})
		require.Equal(t, 400, code)
		code, _ = request("GET", fmt.Sprintf("/suppliers/%d/accounts", source), nil)
		require.Equal(t, 404, code)
	})

	t.Run("new keys use the selected configured gateway", func(t *testing.T) {
		body := map[string]any{"name": "selected alias fixture", "platform": "deepseek", "type": "apikey", "concurrency": 1, "credentials": map[string]any{"api_key": "fixture-new", "base_url": "https://ai.fixture.invalid/v1"}}
		code, result := request("POST", fmt.Sprintf("/suppliers/%d/accounts", target), body)
		require.Equal(t, 200, code, result)
		saved := result["data"].(map[string]any)
		require.Equal(t, "https://ai.fixture.invalid/v1", saved["credentials"].(map[string]any)["base_url"])
		require.Equal(t, strconv.FormatInt(target, 10), saved["extra"].(map[string]any)["manual_supplier_id"])
		body["credentials"] = map[string]any{"api_key": "fixture-new", "base_url": "https://unconfigured.fixture.invalid"}
		code, _ = request("POST", fmt.Sprintf("/suppliers/%d/accounts", target), body)
		require.Equal(t, 400, code)
	})
	t.Run("transaction failure keeps both suppliers and account association", func(t *testing.T) {
		other := supplier("rollback fixture", "https://rollback.fixture.invalid")
		id := account(other, "https://rollback.fixture.invalid")
		saved := snapshot(id)
		constraint := fmt.Sprintf(`ALTER TABLE accounts ADD CONSTRAINT supplier_merge_reject CHECK (id<>%d OR extra->>'manual_supplier_id'<>'%d')`, id, target)
		_, err := db.ExecContext(ctx, constraint)
		require.NoError(t, err)
		defer func() { _, _ = db.ExecContext(ctx, `ALTER TABLE accounts DROP CONSTRAINT supplier_merge_reject`) }()
		code, _ := request("POST", fmt.Sprintf("/suppliers/%d/merge", other), map[string]any{"target_supplier_id": target})
		require.Equal(t, 500, code)
		require.Equal(t, saved, snapshot(id))
		var association string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT extra->>'manual_supplier_id' FROM accounts WHERE id=$1`, id).Scan(&association))
		require.Equal(t, strconv.FormatInt(other, 10), association)
		var archived sql.NullInt64
		require.NoError(t, db.QueryRowContext(ctx, `SELECT merged_into_id FROM manual_upstream_suppliers WHERE id=$1`, other).Scan(&archived))
		require.False(t, archived.Valid)
		var raw []byte
		require.NoError(t, db.QueryRowContext(ctx, `SELECT gateway_urls FROM manual_upstream_suppliers WHERE id=$1`, target).Scan(&raw))
		require.NotContains(t, string(raw), "rollback.fixture.invalid")
	})
}
