package intelligence

import (
	"context"
	"fmt"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

func TestDubiasFixedAccountBehaviorProbe(t *testing.T) {
	db := recoveryTestDB(t)
	ctx := context.Background()
	_, err := db.Exec("DROP TABLE intelligence_check_runs; CREATE TABLE intelligence_check_configs(group_id BIGINT PRIMARY KEY,lease_token TEXT,lease_until TIMESTAMPTZ); CREATE TABLE intelligence_check_runs(id BIGSERIAL PRIMARY KEY,group_id BIGINT,checked_at TIMESTAMPTZ,duration_ms BIGINT,status TEXT,answer TEXT,error TEXT,config_snapshot JSONB,account_id BIGINT,request_id TEXT,paused BOOLEAN,protection_eligible BOOLEAN,probe_id BIGINT NOT NULL DEFAULT 0); INSERT INTO intelligence_check_configs VALUES(79,'owned',NULL)")
	require.NoError(t, err)
	var protected []int64
	store := &SQLStore{DB: db, ProtectionEligible: func(context.Context, Config) (bool, error) { return true, nil }, Protect: func(_ context.Context, _ Config, id int64) (bool, error) {
		protected = append(protected, id)
		return true, nil
	}}
	require.NoError(t, store.Finish(ctx, &Claim{Config: DefaultConfig(79), Token: "owned"}, Record{GroupID: 79, AccountID: 1, Status: "degraded", CheckedAt: time.Now()}))
	var account int64
	var paused bool
	require.NoError(t, db.QueryRow("SELECT COALESCE(account_id,0),paused FROM intelligence_check_runs").Scan(&account, &paused))
	fmt.Printf("fixed_samples=[1 1 1] status=degraded protected=%v stored_account=%d paused=%v\n", protected, account, paused)
}
