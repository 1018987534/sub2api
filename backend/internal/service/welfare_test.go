package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
)

func TestWelfareAmountAndIP(t *testing.T) {
	require.True(t, IsWelfareCode("wf-abcdefabcdefabcdefabcdefabcdefab"))
	for input, expected := range map[string]string{"1": "1.00000000", "0.00000001": "0.00000001", "999999.12345678": "999999.12345678", "1000000": "1000000.00000000"} {
		_, got, err := ParseWelfareAmount(input)
		require.NoError(t, err)
		require.Equal(t, expected, got)
	}
	for _, input := range []string{"0", "-1", "NaN", "Inf", "1e2", "01", "0.000000001", "1000000.00000001", "1,000", "1.2.3"} {
		_, _, err := ParseWelfareAmount(input)
		require.Error(t, err, input)
	}
	for input, expected := range map[string]string{"::ffff:203.0.113.2": "203.0.113.2", "2001:0db8::1": "2001:db8::1"} {
		got, err := NormalizeWelfareIP(input)
		require.NoError(t, err)
		require.Equal(t, expected, got)
	}
	for _, input := range []string{"", "unknown", "203.0.113.2:80", "fe80::1%en0", "0.0.0.0", "::", "ff02::1"} {
		_, err := NormalizeWelfareIP(input)
		require.Error(t, err, input)
	}
}
func TestWelfareTokenAndPrivacy(t *testing.T) {
	s := &WelfareService{secret: []byte("test-only-welfare-secret-0123456789")}
	token, err := s.NewDeviceToken()
	require.NoError(t, err)
	id, err := s.DeviceID(token)
	require.NoError(t, err)
	require.Len(t, id, 48)
	_, err = s.DeviceID(token + "x")
	require.ErrorIs(t, err, ErrWelfareChallenge)
	signed, err := s.sign(welfareChallenge{UserID: 7})
	require.NoError(t, err)
	var claim welfareChallenge
	require.NoError(t, s.verify(signed, &claim))
	require.EqualValues(t, 7, claim.UserID)
	require.ErrorIs(t, s.verify(signed+"x", &claim), ErrWelfareChallenge)
	require.ErrorIs(t, s.verify(strings.Repeat("x", 4097), &claim), ErrWelfareChallenge)
	batch := WelfareBatch{ID: 1, salt: "private-salt", fingerprint: "private-fingerprint"}
	raw, err := json.Marshal(batch)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "private-")
	require.NotEqual(t, s.key(batch, "ip", "203.0.113.2").hash, s.key(WelfareBatch{ID: 2, salt: "other"}, "ip", "203.0.113.2").hash)
}

func welfareFixture(t *testing.T) *WelfareService {
	t.Helper()
	dsn := os.Getenv("WELFARE_TEST_DSN")
	if dsn == "" {
		t.Skip("set WELFARE_TEST_DSN to a disposable PostgreSQL")
	}
	admin, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	schema := fmt.Sprintf("welfare_test_%d", time.Now().UnixNano())
	_, err = admin.Exec("CREATE SCHEMA " + schema)
	require.NoError(t, err)
	db, err := sql.Open("postgres", dsn+" search_path="+schema)
	require.NoError(t, err)
	db.SetMaxOpenConns(25)
	t.Cleanup(func() {
		db.Close()
		_, err := admin.Exec("DROP SCHEMA " + schema + " CASCADE")
		require.NoError(t, err)
		admin.Close()
	})
	_, err = db.Exec(`
CREATE TABLE settings(key TEXT PRIMARY KEY,value TEXT);
CREATE TABLE users(id BIGINT PRIMARY KEY,email TEXT,username TEXT NOT NULL DEFAULT '',status TEXT DEFAULT 'active',
 created_at TIMESTAMPTZ DEFAULT NOW()-INTERVAL '7 days',updated_at TIMESTAMPTZ DEFAULT NOW(),
 deleted_at TIMESTAMPTZ,balance NUMERIC(20,8) DEFAULT 0.10000001);
CREATE TABLE auth_identities(id BIGSERIAL PRIMARY KEY,user_id BIGINT,provider_type TEXT,
 provider_key TEXT,provider_subject TEXT,issuer TEXT,verified_at TIMESTAMPTZ,metadata JSONB DEFAULT '{}');
CREATE TABLE lottery_rounds(id BIGINT PRIMARY KEY,round_no BIGINT);
CREATE TABLE lottery_balance_ledger(id BIGSERIAL PRIMARY KEY,winner_id BIGINT NOT NULL UNIQUE,
 round_id BIGINT,user_id BIGINT,amount NUMERIC(20,8),balance_before NUMERIC(20,8),
 balance_after NUMERIC(20,8),created_at TIMESTAMPTZ);
CREATE TABLE redeem_codes(id BIGSERIAL PRIMARY KEY,type TEXT,value NUMERIC);
CREATE TABLE affiliate_rebates(id BIGSERIAL PRIMARY KEY);
INSERT INTO users(id,email,username) SELECT n,'fixture-'||n||'@example.test','fixture-user-'||n FROM generate_series(1,50) n;
INSERT INTO auth_identities(user_id,provider_type,provider_key,provider_subject,verified_at,metadata)
 SELECT id,'email','email',email,NOW(),'{"email_ownership_verified":true}'::jsonb FROM users;
`)
	require.NoError(t, err)
	migration, err := migrations.FS.ReadFile("274_welfare_redeem_and_menu_visibility.sql")
	require.NoError(t, err)
	for i := 0; i < 2; i++ {
		_, err = db.Exec(string(migration))
		require.NoError(t, err, "migration must be repeatable")
	}
	return &WelfareService{db: db, secret: []byte("test-only-welfare-secret-0123456789"), now: time.Now}
}
func TestWelfareAdminRecipientDetails(t *testing.T) {
	s := welfareFixture(t)
	ctx := context.Background()
	batch := welfareBatchFixture(t, s, 3)
	_, err := s.Claim(ctx, welfareInput(t, s, 2, batch.Codes[0].Code, "203.0.113.2", ""))
	require.NoError(t, err)
	_, err = s.Claim(ctx, welfareInput(t, s, 3, batch.Codes[1].Code, "203.0.113.3", ""))
	require.NoError(t, err)
	// These are current account details, not a stale claim-time snapshot.
	_, err = s.db.ExecContext(ctx, `UPDATE users SET username=$1,email=$2,deleted_at=NOW() WHERE id=2`, "领取人 <管理员>", "updated@example.test")
	require.NoError(t, err)
	_, err = s.db.ExecContext(ctx, `UPDATE users SET username='' WHERE id=3`)
	require.NoError(t, err)
	codes, err := s.ListCodes(ctx, batch.Batch.ID, 1, 20, false)
	require.NoError(t, err)
	require.EqualValues(t, 3, codes.Total)
	require.Len(t, codes.Items, 3)
	require.EqualValues(t, 2, *codes.Items[0].UsedBy)
	require.Equal(t, "领取人 <管理员>", codes.Items[0].UsedByUsername)
	require.Equal(t, "updated@example.test", codes.Items[0].UsedByEmail)
	require.Empty(t, codes.Items[1].UsedByUsername)
	require.Equal(t, "fixture-3@example.test", codes.Items[1].UsedByEmail)
	require.Nil(t, codes.Items[2].UsedBy)
	require.Empty(t, codes.Items[2].UsedByUsername)
	require.Empty(t, codes.Items[2].UsedByEmail)
	claims, err := s.ListClaims(ctx, batch.Batch.ID, 2, 1)
	require.NoError(t, err)
	require.EqualValues(t, 2, claims.Total)
	require.Len(t, claims.Items, 1)
	require.EqualValues(t, 2, claims.Items[0].UserID)
	require.Equal(t, codes.Items[0].UsedByUsername, claims.Items[0].Username)
	require.Equal(t, codes.Items[0].UsedByEmail, claims.Items[0].Email)
	exported, err := s.ExportCodes(ctx, batch.Batch.ID)
	require.NoError(t, err)
	require.Len(t, exported, 1)
	raw, err := json.Marshal(exported)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "used_by_email")
	require.NotContains(t, string(raw), "used_by_username")
}

func welfareBatchFixture(t *testing.T, s *WelfareService, count int) *WelfareGenerateResult {
	t.Helper()
	no := false
	yes, age := true, 24
	result, err := s.CreateBatch(context.Background(), 1, WelfareCreateInput{RequestID: fmt.Sprintf("fixture_%d", time.Now().UnixNano()), Name: "internal-only-name", Amount: "0.00000009", Count: count, ExpiresAt: s.now().Add(time.Hour), RequireCaptcha: &no, MinAccountAgeHours: &age, RequireVerifiedEmail: &yes})
	require.NoError(t, err)
	require.Len(t, result.Codes, count)
	require.True(t, result.Batch.RequireVerifiedEmail)
	require.True(t, result.Batch.DeviceLimit)
	require.Equal(t, 24, result.Batch.MinAccountAgeHours)
	return result
}
func welfareInput(t *testing.T, s *WelfareService, user int64, code, ip, device string) WelfareClaimInput {
	t.Helper()
	if device == "" {
		var err error
		device, err = s.NewDeviceToken()
		require.NoError(t, err)
	}
	prep, err := s.Prepare(context.Background(), user, code, ip, device)
	require.NoError(t, err)
	return WelfareClaimInput{UserID: user, Code: code, IP: ip, DeviceToken: device, ClaimToken: prep.ClaimToken}
}
func TestWelfareRealPostgresGenerationAndLimits(t *testing.T) {
	s := welfareFixture(t)
	ctx := context.Background()
	no := false
	input := WelfareCreateInput{RequestID: "durable_create_01", Name: "first", Amount: "1.2", Count: 3, ExpiresAt: s.now().Add(time.Hour), RequireCaptcha: &no}
	first, err := s.CreateBatch(ctx, 1, input)
	require.NoError(t, err)
	second, err := s.CreateBatch(ctx, 1, input)
	require.NoError(t, err)
	require.Equal(t, first, second)
	input.Count = 4
	_, err = s.CreateBatch(ctx, 1, input)
	require.ErrorIs(t, err, ErrWelfareRequestConflict)
	append1, err := s.GenerateCodes(ctx, first.Batch.ID, 1, "append_fixture_01", 2)
	require.NoError(t, err)
	append2, err := s.GenerateCodes(ctx, first.Batch.ID, 1, "append_fixture_01", 2)
	require.NoError(t, err)
	require.Equal(t, append1, append2)
	require.Equal(t, 5, append2.Batch.IssuedCount)
	_, err = s.GenerateCodes(ctx, first.Batch.ID, 1, "append_fixture_01", 3)
	require.ErrorIs(t, err, ErrWelfareRequestConflict)
	for _, count := range []int{0, 1001, -1} {
		_, err = s.GenerateCodes(ctx, first.Batch.ID, 1, "bad_count_req", count)
		require.ErrorIs(t, err, ErrWelfareInvalid)
	}
	input.RequestID = "budget_overflow_01"
	input.Amount = "1000000"
	input.Count = 2
	_, err = s.CreateBatch(ctx, 1, input)
	require.ErrorIs(t, err, ErrWelfareInvalid)
	result := welfareBatchFixture(t, s, 5)
	one := welfareInput(t, s, 2, result.Codes[0].Code, "203.0.113.1", "")
	receipt, err := s.Claim(ctx, one)
	require.NoError(t, err)
	require.InDelta(t, 0.10000010, receipt.NewBalance, 0.00000000001)
	sameAccount := welfareInput(t, s, 2, result.Codes[1].Code, "203.0.113.2", "")
	_, err = s.Claim(ctx, sameAccount)
	require.ErrorIs(t, err, ErrWelfareClaimed)
	sameIP := welfareInput(t, s, 3, result.Codes[1].Code, "::ffff:203.0.113.1", "")
	_, err = s.Claim(ctx, sameIP)
	require.ErrorIs(t, err, ErrWelfareClaimed, "shared exits must not bypass mandatory IP limit")
	sameDevice := welfareInput(t, s, 4, result.Codes[1].Code, "203.0.113.4", one.DeviceToken)
	_, err = s.Claim(ctx, sameDevice)
	require.ErrorIs(t, err, ErrWelfareClaimed)
	fresh := welfareInput(t, s, 5, result.Codes[1].Code, "203.0.113.5", "")
	_, err = s.Claim(ctx, fresh)
	require.NoError(t, err, "failed duplicate claims cannot burn the code")
	_, err = s.GenerateCodes(ctx, result.Batch.ID, 1, "after_claim_append", 1)
	require.NoError(t, err)
	_, err = s.Claim(ctx, sameAccount)
	require.ErrorIs(t, err, ErrWelfareClaimed, "append cannot reset entitlement")
	exported, err := s.ExportCodes(ctx, result.Batch.ID)
	require.NoError(t, err)
	require.Len(t, exported, 4)
	for _, code := range exported {
		require.Nil(t, code.UsedBy)
		require.NotEqual(t, one.Code, code.Code)
	}
	claims, err := s.ListClaims(ctx, result.Batch.ID, 1, 20)
	require.NoError(t, err)
	require.EqualValues(t, 2, claims.Total)
	var ledgerCount, rechargeCount, affiliateCount int
	require.NoError(t, s.db.QueryRow("SELECT COUNT(*) FROM lottery_balance_ledger").Scan(&ledgerCount))
	require.Equal(t, 2, ledgerCount)
	require.NoError(t, s.db.QueryRow("SELECT COUNT(*) FROM redeem_codes").Scan(&rechargeCount))
	require.Zero(t, rechargeCount)
	require.NoError(t, s.db.QueryRow("SELECT COUNT(*) FROM affiliate_rebates").Scan(&affiliateCount))
	require.Zero(t, affiliateCount)
	var before, after, balance string
	require.NoError(t, s.db.QueryRow("SELECT balance_before::text,balance_after::text FROM lottery_balance_ledger WHERE user_id=2").Scan(&before, &after))
	require.Equal(t, "0.10000001", before)
	require.Equal(t, "0.10000010", after)
	require.NoError(t, s.db.QueryRow("SELECT balance::text FROM users WHERE id=2").Scan(&balance))
	require.Equal(t, after, balance)
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, s.db)))
	history, total, err := listLotteryBalanceHistory(ctx, client, 2, 0, 20, RedeemTypeWelfareReward)
	require.NoError(t, err)
	require.EqualValues(t, 1, total)
	require.Equal(t, RedeemTypeWelfareReward, history[0].Type)
	require.Negative(t, history[0].ID)
	require.Empty(t, history[0].Notes)
	require.NotContains(t, history[0].Code, one.Code)
	_, total, err = listLotteryBalanceHistory(ctx, client, 2, 0, 20, RedeemTypeLotteryReward)
	require.NoError(t, err)
	require.Zero(t, total)
	_, err = s.Claim(ctx, welfareInput(t, s, 2, first.Codes[0].Code, "203.0.113.1", one.DeviceToken))
	require.NoError(t, err, "a different batch has its own entitlement scope")
	_, err = s.SetBatchStatus(ctx, result.Batch.ID, "closed")
	require.NoError(t, err)
	now := s.now()
	s.now = func() time.Time { return now.Add(2 * time.Hour) }
	retry, err := s.Claim(ctx, one)
	require.NoError(t, err)
	require.Equal(t, receipt, retry, "response-loss receipt remains readable after expiry and close")
}
func TestWelfareRealPostgresIdentityAndEligibility(t *testing.T) {
	s := welfareFixture(t)
	ctx := context.Background()
	result := welfareBatchFixture(t, s, 12)
	_, err := s.db.Exec("UPDATE users SET email='f.i.x.t.u.r.e@gmail.com' WHERE id=2; UPDATE auth_identities SET provider_subject='f.i.x.t.u.r.e@gmail.com' WHERE user_id=2; UPDATE users SET email='fixture+gift@googlemail.com' WHERE id=3; UPDATE auth_identities SET provider_subject='fixture+gift@googlemail.com' WHERE user_id=3;")
	require.NoError(t, err)
	_, err = s.Claim(ctx, welfareInput(t, s, 2, result.Codes[0].Code, "203.0.113.2", ""))
	require.NoError(t, err)
	_, err = s.Claim(ctx, welfareInput(t, s, 3, result.Codes[1].Code, "203.0.113.3", ""))
	require.ErrorIs(t, err, ErrWelfareClaimed, "canonical verified mailbox must dedup")
	_, err = s.db.Exec("INSERT INTO auth_identities(user_id,provider_type,provider_key,provider_subject,verified_at) VALUES(4,'google','google','verified-subject',NOW()),(5,'google','google','verified-subject',NOW()); UPDATE auth_identities SET metadata='{}' WHERE user_id=6; UPDATE users SET created_at=NOW() WHERE id=7; UPDATE users SET status='disabled' WHERE id=8; UPDATE auth_identities SET metadata='{\"backfill_source\":\"users.email\"}' WHERE user_id=9")
	require.NoError(t, err)
	_, err = s.Claim(ctx, welfareInput(t, s, 4, result.Codes[1].Code, "203.0.113.4", ""))
	require.NoError(t, err)
	_, err = s.Claim(ctx, welfareInput(t, s, 5, result.Codes[2].Code, "203.0.113.5", ""))
	require.ErrorIs(t, err, ErrWelfareClaimed)
	for id, expected := range map[int64]error{6: ErrWelfareEmailRequired, 7: ErrWelfareAccountTooNew, 8: ErrWelfareAccountInactive, 9: ErrWelfareEmailRequired} {
		_, err = s.Claim(ctx, welfareInput(t, s, id, result.Codes[2].Code, fmt.Sprintf("203.0.113.%d", id), ""))
		require.ErrorIs(t, err, expected, fmt.Sprint(id))
	}
	_, err = s.db.Exec("UPDATE auth_identities SET metadata='{}',verified_at=NULL WHERE user_id=10; INSERT INTO auth_identities(user_id,provider_type,provider_key,provider_subject,metadata) VALUES(10,'google','google','oauth-email-proof','{\"email\":\"fixture-10@example.test\",\"email_verified\":true}')")
	require.NoError(t, err)
	_, err = s.Claim(ctx, welfareInput(t, s, 10, result.Codes[2].Code, "203.0.113.10", ""))
	require.NoError(t, err, "actual verified OAuth mailbox accepted even without verified_at")
}

func TestWelfareRealPostgresGiveawayDefaultsAndIndependentEmailRule(t *testing.T) {
	s := welfareFixture(t)
	ctx := context.Background()
	no := false
	_, err := s.db.Exec("DELETE FROM auth_identities WHERE user_id IN (2,3); UPDATE users SET created_at=NOW() WHERE id IN (2,3)")
	require.NoError(t, err)
	result, err := s.CreateBatch(ctx, 1, WelfareCreateInput{RequestID: "giveaway_defaults", Name: "group gift", Amount: "5", Count: 4, ExpiresAt: s.now().Add(time.Hour), RequireCaptcha: &no})
	require.NoError(t, err)
	require.Zero(t, result.Batch.MinAccountAgeHours)
	require.False(t, result.Batch.RequireVerifiedEmail)
	require.True(t, result.Batch.DeviceLimit)
	input := welfareInput(t, s, 2, result.Codes[0].Code, "203.0.113.2", "")
	missingSession := input
	missingSession.DeviceToken = ""
	_, err = s.Claim(ctx, missingSession)
	require.ErrorIs(t, err, ErrWelfareBrowserSession, "a missing cookie is not an IP collision or an expired challenge")
	// Reproduce the reported batch: zero hours, but the independent email gate on.
	_, err = s.db.Exec("UPDATE welfare_batches SET require_verified_email=true WHERE id=$1", result.Batch.ID)
	require.NoError(t, err)
	_, err = s.Claim(ctx, input)
	require.ErrorIs(t, err, ErrWelfareEmailRequired)
	var unused int
	require.NoError(t, s.db.QueryRow("SELECT count(*) FROM welfare_codes WHERE batch_id=$1 AND used_by IS NULL", result.Batch.ID).Scan(&unused))
	require.Equal(t, 4, unused, "the rejected attempt must not consume its code")
	_, err = s.db.Exec("UPDATE welfare_batches SET require_verified_email=false WHERE id=$1", result.Batch.ID)
	require.NoError(t, err)
	receipt, err := s.Claim(ctx, input)
	require.NoError(t, err, "the same issued code and challenge work immediately after the scoped batch change")
	retry, err := s.Claim(ctx, input)
	require.NoError(t, err)
	require.Equal(t, receipt, retry)
	_, err = s.Claim(ctx, welfareInput(t, s, 2, result.Codes[1].Code, "203.0.113.3", ""))
	require.ErrorIs(t, err, ErrWelfareClaimed, "account limit remains mandatory without verified email")
	_, err = s.Claim(ctx, welfareInput(t, s, 3, result.Codes[1].Code, "203.0.113.2", ""))
	require.ErrorIs(t, err, ErrWelfareClaimed, "IP limit remains mandatory without verified email")
	_, err = s.Claim(ctx, welfareInput(t, s, 3, result.Codes[1].Code, "203.0.113.3", ""))
	require.NoError(t, err, "a different new account, IP and browser can claim without mailbox ownership records")
	_, err = s.db.Exec("UPDATE welfare_batches SET min_account_age_hours=24 WHERE id=$1", result.Batch.ID)
	require.NoError(t, err)
	_, err = s.db.Exec("UPDATE users SET created_at=NOW() WHERE id=4")
	require.NoError(t, err)
	_, err = s.Claim(ctx, welfareInput(t, s, 4, result.Codes[2].Code, "203.0.113.4", ""))
	require.ErrorIs(t, err, ErrWelfareAccountTooNew, "age failures never instruct the user to verify email")
}

func TestWelfareRealPostgresConcurrencyRollbackAndTokens(t *testing.T) {
	s := welfareFixture(t)
	ctx := context.Background()
	result := welfareBatchFixture(t, s, 25)
	inputs := make([]WelfareClaimInput, 20)
	for i := range inputs {
		inputs[i] = welfareInput(t, s, int64(i+2), result.Codes[i].Code, "203.0.113.50", "")
	}
	var wg sync.WaitGroup
	errs := make(chan error, len(inputs))
	for _, input := range inputs {
		wg.Add(1)
		go func(input WelfareClaimInput) { defer wg.Done(); _, err := s.Claim(ctx, input); errs <- err }(input)
	}
	wg.Wait()
	close(errs)
	success := 0
	for err := range errs {
		if err == nil {
			success++
		} else {
			require.ErrorIs(t, err, ErrWelfareClaimed)
		}
	}
	require.Equal(t, 1, success)
	var count int
	require.NoError(t, s.db.QueryRow("SELECT COUNT(*) FROM welfare_claims").Scan(&count))
	require.Equal(t, 1, count)
	other := welfareBatchFixture(t, s, 2)
	one := welfareInput(t, s, 30, other.Codes[0].Code, "203.0.113.30", "")
	_, err := s.db.Exec("CREATE FUNCTION reject_welfare_ledger() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'fixture ledger unavailable'; END $$; CREATE TRIGGER reject_welfare_ledger BEFORE INSERT ON lottery_balance_ledger FOR EACH ROW EXECUTE FUNCTION reject_welfare_ledger()")
	require.NoError(t, err)
	_, err = s.Claim(ctx, one)
	require.Error(t, err)
	var balance string
	require.NoError(t, s.db.QueryRow("SELECT balance::text FROM users WHERE id=30").Scan(&balance))
	require.Equal(t, "0.10000001", balance)
	require.NoError(t, s.db.QueryRow("SELECT COUNT(*) FROM welfare_claims WHERE batch_id=$1", other.Batch.ID).Scan(&count))
	require.Zero(t, count)
	require.NoError(t, s.db.QueryRow("SELECT COUNT(*) FROM welfare_claim_keys WHERE batch_id=$1", other.Batch.ID).Scan(&count))
	require.Zero(t, count)
	_, err = s.db.Exec("DROP TRIGGER reject_welfare_ledger ON lottery_balance_ledger")
	require.NoError(t, err)
	_, err = s.Claim(ctx, one)
	require.NoError(t, err)
	var receiptID int64
	wg = sync.WaitGroup{}
	ids := make(chan int64, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := s.Claim(ctx, one)
			if err == nil {
				ids <- got.ID
			} else {
				ids <- 0
			}
		}()
	}
	wg.Wait()
	close(ids)
	for id := range ids {
		require.Positive(t, id)
		if receiptID == 0 {
			receiptID = id
		}
		require.Equal(t, receiptID, id)
	}
	invalid := welfareInput(t, s, 31, other.Codes[1].Code, "203.0.113.31", "")
	for _, change := range []func(*WelfareClaimInput){func(v *WelfareClaimInput) { v.UserID++ }, func(v *WelfareClaimInput) { v.IP = "203.0.113.32" }, func(v *WelfareClaimInput) { v.ClaimToken += "x" }, func(v *WelfareClaimInput) { v.Code = result.Codes[24].Code }, func(v *WelfareClaimInput) { v.DeviceToken = one.DeviceToken }} {
		copy := invalid
		change(&copy)
		_, err = s.Claim(ctx, copy)
		require.ErrorIs(t, err, ErrWelfareChallenge)
	}
	now := s.now()
	s.now = func() time.Time { return now.Add(6 * time.Minute) }
	_, err = s.Claim(ctx, invalid)
	require.ErrorIs(t, err, ErrWelfareChallenge)
	s.now = time.Now
	s.secret = []byte("different-test-only-secret-0123456789")
	_, err = s.Prepare(ctx, 31, other.Codes[1].Code, "203.0.113.31", one.DeviceToken)
	require.ErrorIs(t, err, ErrWelfareChallenge)
	device, err := s.NewDeviceToken()
	require.NoError(t, err)
	_, err = s.Prepare(ctx, 31, other.Codes[1].Code, "203.0.113.31", device)
	require.ErrorIs(t, err, ErrWelfareUnavailable)
}
func TestWelfareRealPostgresStatesAndRateLimits(t *testing.T) {
	s := welfareFixture(t)
	ctx := context.Background()
	result := welfareBatchFixture(t, s, 2)
	input := welfareInput(t, s, 2, result.Codes[0].Code, "203.0.113.2", "")
	_, err := s.SetBatchStatus(ctx, result.Batch.ID, "paused")
	require.NoError(t, err)
	_, err = s.Claim(ctx, input)
	require.ErrorIs(t, err, ErrWelfareClosed)
	_, err = s.SetBatchStatus(ctx, result.Batch.ID, "open")
	require.NoError(t, err)
	_, err = s.db.Exec("UPDATE welfare_batches SET starts_at=NOW()+INTERVAL '30 minutes' WHERE id=$1", result.Batch.ID)
	require.NoError(t, err)
	_, err = s.Claim(ctx, input)
	require.ErrorIs(t, err, ErrWelfareClosed)
	_, err = s.db.Exec("UPDATE welfare_batches SET starts_at=NOW()-INTERVAL '2 hours',expires_at=NOW()-INTERVAL '1 hour' WHERE id=$1", result.Batch.ID)
	require.NoError(t, err)
	_, err = s.Claim(ctx, input)
	require.ErrorIs(t, err, ErrWelfareClosed)
	_, err = s.GenerateCodes(ctx, result.Batch.ID, 1, "expired_append_req", 1)
	require.ErrorIs(t, err, ErrWelfareClosed)
	_, err = s.SetBatchStatus(ctx, result.Batch.ID, "closed")
	require.NoError(t, err)
	_, err = s.SetBatchStatus(ctx, result.Batch.ID, "open")
	require.ErrorIs(t, err, ErrWelfareClosed)
	for i := 0; i < 10; i++ {
		require.NoError(t, s.ReserveAttempt(ctx, 2, "203.0.113.2"))
	}
	require.ErrorIs(t, s.ReserveAttempt(ctx, 2, "203.0.113.3"), ErrWelfareRateLimited)
	for id := int64(3); id < 33; id++ {
		require.NoError(t, s.ReserveAttempt(ctx, id, "203.0.113.40"))
	}
	require.ErrorIs(t, s.ReserveAttempt(ctx, 40, "203.0.113.40"), ErrWelfareRateLimited)
	now := s.now()
	s.now = func() time.Time { return now.Add(2 * time.Minute) }
	require.NoError(t, s.ReserveAttempt(ctx, 2, "203.0.113.2"))
}
