package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
)

// ReserveAttempt persists bounded windows so restarting Redis cannot reset the
// public anti-enumeration limits. It never consumes a code or an entitlement.
func (s *WelfareService) ReserveAttempt(ctx context.Context, userID int64, rawIP string) error {
	if err := s.available(); err != nil {
		return err
	}
	ip, err := NormalizeWelfareIP(rawIP)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	window := s.now().UTC().Truncate(time.Minute)
	for _, entry := range []struct {
		kind, value string
		limit       int
	}{{"ip", ip, 30}, {"user", strconv.FormatInt(userID, 10), 10}} {
		var count int
		err = tx.QueryRowContext(ctx, `INSERT INTO welfare_attempt_windows(key_hash,window_at,attempts) VALUES($1,$2,1) ON CONFLICT(key_hash,window_at) DO UPDATE SET attempts=welfare_attempt_windows.attempts+1 RETURNING attempts`, s.hash("attempt", entry.kind, entry.value), window).Scan(&count)
		if err != nil {
			return err
		}
		if count > entry.limit {
			return ErrWelfareRateLimited
		}
	}
	// Bound pruning work. At most two windows per attempt survive briefly; no raw IP.
	if _, err = tx.ExecContext(ctx, `DELETE FROM welfare_attempt_windows WHERE (key_hash,window_at) IN (SELECT key_hash,window_at FROM welfare_attempt_windows WHERE window_at<$1 LIMIT 200)`, window.Add(-5*time.Minute)); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *WelfareService) Prepare(ctx context.Context, userID int64, code, rawIP, deviceToken string) (*WelfarePreparation, error) {
	if err := s.available(); err != nil {
		return nil, err
	}
	code = NormalizeWelfareCode(code)
	if !IsWelfareCode(code) || userID <= 0 {
		return nil, ErrWelfareNotFound
	}
	ip, err := NormalizeWelfareIP(rawIP)
	if err != nil {
		return nil, err
	}
	deviceID, err := s.DeviceID(deviceToken)
	if err != nil {
		return nil, err
	}
	var batchID int64
	var usedBy *int64
	if err = s.db.QueryRowContext(ctx, `SELECT batch_id,used_by FROM welfare_codes WHERE code=$1`, code).Scan(&batchID, &usedBy); err != nil {
		return nil, welfareNotFound(err)
	}
	batch, err := welfareLoadBatch(ctx, s.db, batchID, false)
	if err != nil {
		return nil, err
	}
	// An owner can always retrieve an already-committed receipt after a timeout.
	if usedBy == nil {
		if err = s.checkBatch(batch); err != nil {
			return nil, err
		}
	} else if *usedBy != userID {
		return nil, ErrWelfareClaimed
	}
	challengeID, err := welfareRandom(24)
	if err != nil {
		return nil, err
	}
	token, err := s.sign(welfareChallenge{ID: challengeID, UserID: userID, BatchID: batchID, CodeHash: s.hash("code", code), DeviceHash: s.hash("device", deviceID), IPHash: s.hash("ip", ip), Expires: s.now().Add(5 * time.Minute).Unix()})
	if err != nil {
		return nil, err
	}
	return &WelfarePreparation{ClaimToken: token, Amount: batch.Amount, ExpiresAt: batch.ExpiresAt, RequireCaptcha: batch.RequireCaptcha, RequireVerifiedEmail: batch.RequireVerifiedEmail, MinAccountAgeHours: batch.MinAccountAgeHours, DeviceLimit: batch.DeviceLimit}, nil
}

type WelfareClaimInput struct {
	UserID                            int64
	Code, IP, DeviceToken, ClaimToken string
	VerifyCaptcha                     func(context.Context) error
}

func (s *WelfareService) Claim(ctx context.Context, input WelfareClaimInput) (*WelfareClaimResult, error) {
	if err := s.available(); err != nil {
		return nil, err
	}
	code := NormalizeWelfareCode(input.Code)
	if !IsWelfareCode(code) {
		return nil, ErrWelfareNotFound
	}
	ip, err := NormalizeWelfareIP(input.IP)
	if err != nil {
		return nil, err
	}
	deviceID, err := s.DeviceID(input.DeviceToken)
	if err != nil {
		return nil, ErrWelfareBrowserSession
	}
	var challenge welfareChallenge
	if err = s.verify(input.ClaimToken, &challenge); err != nil {
		return nil, err
	}
	if challenge.UserID != input.UserID || challenge.ID == "" || challenge.CodeHash != s.hash("code", code) || challenge.DeviceHash != s.hash("device", deviceID) || challenge.IPHash != s.hash("ip", ip) {
		return nil, ErrWelfareChallenge
	}
	var codeID, batchID int64
	if err = s.db.QueryRowContext(ctx, `SELECT id,batch_id FROM welfare_codes WHERE code=$1`, code).Scan(&codeID, &batchID); err != nil {
		return nil, welfareNotFound(err)
	}
	if batchID != challenge.BatchID {
		return nil, ErrWelfareChallenge
	}
	if prior, err := welfareClaimReceipt(ctx, s.db, codeID, input.UserID); err != nil {
		return nil, err
	} else if prior != nil {
		return prior, nil
	}
	if challenge.Expires <= s.now().Unix() || challenge.Expires > s.now().Add(6*time.Minute).Unix() {
		return nil, ErrWelfareChallenge
	}
	batch, err := welfareLoadBatch(ctx, s.db, batchID, false)
	if err != nil {
		return nil, err
	}
	if err = s.checkBatch(batch); err != nil {
		return nil, err
	}
	if batch.RequireCaptcha {
		if !s.CaptchaAvailable(ctx) || input.VerifyCaptcha == nil {
			return nil, ErrWelfareUnavailable
		}
		if err = input.VerifyCaptcha(ctx); err != nil {
			return nil, err
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	batch, err = welfareLoadBatch(ctx, tx, batchID, true)
	if err != nil {
		return nil, err
	}
	if prior, err := welfareClaimReceipt(ctx, tx, codeID, input.UserID); err != nil {
		return nil, err
	} else if prior != nil {
		return prior, nil
	}
	if err = s.checkBatch(batch); err != nil {
		return nil, err
	}
	// Identity/email changes on the user row serialize with this eligibility read.
	var email, status string
	var created time.Time
	if err = tx.QueryRowContext(ctx, `SELECT email,status,created_at FROM users WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, input.UserID).Scan(&email, &status, &created); err != nil {
		return nil, ErrWelfareAccountInactive
	}
	if status != StatusActive {
		return nil, ErrWelfareAccountInactive
	}
	if batch.MinAccountAgeHours > 0 && s.now().Before(created.Add(time.Duration(batch.MinAccountAgeHours)*time.Hour)) {
		return nil, ErrWelfareAccountTooNew
	}
	var usedBy *int64
	if err = tx.QueryRowContext(ctx, `SELECT used_by FROM welfare_codes WHERE id=$1 AND batch_id=$2 FOR UPDATE`, codeID, batchID).Scan(&usedBy); err != nil {
		return nil, welfareNotFound(err)
	}
	if usedBy != nil {
		return nil, ErrWelfareClaimed
	}
	keys := []welfareKey{s.key(batch, "ip", ip)}
	if batch.DeviceLimit {
		keys = append(keys, s.key(batch, "device", deviceID))
	}
	// Read only verified identity records. The email-verification setting by
	// itself is not proof of mailbox ownership; OAuth nickname/avatar never count.
	rows, err := tx.QueryContext(ctx, `SELECT provider_type,provider_key,provider_subject,COALESCE(issuer,''),verified_at IS NOT NULL,COALESCE(metadata->>'email',''),COALESCE(metadata->>'email_verified','false'),COALESCE(metadata->>'email_ownership_verified','false') FROM auth_identities WHERE user_id=$1 ORDER BY id`, input.UserID)
	if err != nil {
		return nil, err
	}
	verified := false
	for rows.Next() {
		var kind, key, subject, issuer, identityEmail, emailVerified, ownershipVerified string
		var identityVerified bool
		if err = rows.Scan(&kind, &key, &subject, &issuer, &identityVerified, &identityEmail, &emailVerified, &ownershipVerified); err != nil {
			rows.Close()
			return nil, err
		}
		if kind == "email" && key == "email" && identityVerified && ownershipVerified == "true" && strings.EqualFold(strings.TrimSpace(subject), strings.TrimSpace(email)) {
			verified = true
		}
		trustedEmailProvider := kind == "github" || kind == "google" || kind == "oidc"
		if trustedEmailProvider && emailVerified == "true" && strings.EqualFold(strings.TrimSpace(identityEmail), strings.TrimSpace(email)) {
			verified = true
			identityVerified = true
		}
		if kind != "email" && identityVerified && strings.TrimSpace(subject) != "" {
			keys = append(keys, s.key(batch, "oauth", fmt.Sprintf("%d:%s%d:%s%d:%s%d:%s", len(kind), kind, len(key), key, len(issuer), issuer, len(subject), subject)))
		}
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if batch.RequireVerifiedEmail && !verified {
		return nil, ErrWelfareEmailRequired
	}
	if verified {
		keys = append(keys, s.key(batch, "email", NormalizeEmailForAliasDedup(email)))
	}
	// Reject repeated account/identity before any balance update; constraints below
	// remain the final authority, even across multiple application processes.
	var already bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM welfare_claims WHERE batch_id=$1 AND user_id=$2)`, batchID, input.UserID).Scan(&already); err != nil {
		return nil, err
	}
	if already {
		return nil, ErrWelfareClaimed
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].kind == keys[j].kind {
			return keys[i].hash < keys[j].hash
		}
		return keys[i].kind < keys[j].kind
	})
	var before, after string
	if err = tx.QueryRowContext(ctx, `UPDATE users SET balance=balance+$1::numeric,updated_at=NOW() WHERE id=$2 AND status='active' AND deleted_at IS NULL RETURNING (balance-$1::numeric)::text,balance::text`, batch.Amount, input.UserID).Scan(&before, &after); err != nil {
		return nil, err
	}
	now := s.now().UTC().Truncate(time.Microsecond)
	var claimID int64
	if err = tx.QueryRowContext(ctx, `INSERT INTO welfare_claims(batch_id,code_id,user_id,challenge_id,amount,balance_before,balance_after,created_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8) RETURNING id`, batchID, codeID, input.UserID, challenge.ID, batch.Amount, before, after, now).Scan(&claimID); err != nil {
		return nil, welfareClaimError(err)
	}
	for i, key := range keys {
		if i > 0 && key == keys[i-1] {
			continue
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO welfare_claim_keys(batch_id,kind,key_hash,claim_id) VALUES($1,$2,$3,$4)`, batchID, key.kind, key.hash, claimID); err != nil {
			return nil, welfareClaimError(err)
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE welfare_codes SET used_by=$2,used_at=$3 WHERE id=$1 AND used_by IS NULL`, codeID, input.UserID, now); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE welfare_batches SET claimed_count=claimed_count+1,updated_at=$2 WHERE id=$1`, batchID, now); err != nil {
		return nil, err
	}
	// This is the existing gift ledger, never redeem_codes, recharge orders or an
	// affiliate action. Existing user/admin history consumes the same ledger.
	if _, err = tx.ExecContext(ctx, `INSERT INTO lottery_balance_ledger(welfare_claim_id,user_id,amount,balance_before,balance_after,created_at) VALUES($1,$2,$3,$4,$5,$6)`, claimID, input.UserID, batch.Amount, before, after, now); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	if s.authCache != nil {
		s.authCache.InvalidateAuthCacheByUserID(ctx, input.UserID)
	}
	if s.billingCache != nil {
		_ = s.billingCache.InvalidateUserBalance(ctx, input.UserID)
	}
	value, _ := strconv.ParseFloat(batch.Amount, 64)
	balance, _ := strconv.ParseFloat(after, 64)
	return &WelfareClaimResult{ID: claimID, Message: "Welfare redeemed successfully", Type: RedeemTypeWelfareReward, Value: value, NewBalance: balance, ClaimedAt: now}, nil
}
func welfareClaimReceipt(ctx context.Context, q welfareQueryer, codeID, userID int64) (*WelfareClaimResult, error) {
	result := &WelfareClaimResult{Type: RedeemTypeWelfareReward, Message: "Welfare redeemed successfully"}
	err := q.QueryRowContext(ctx, `SELECT id,amount::double precision,balance_after::double precision,created_at FROM welfare_claims WHERE code_id=$1 AND user_id=$2`, codeID, userID).Scan(&result.ID, &result.Value, &result.NewBalance, &result.ClaimedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	result.ClaimedAt = result.ClaimedAt.UTC()
	return result, err
}
func welfareClaimError(err error) error {
	var pg *pq.Error
	if errors.As(err, &pg) && pg.Code == "23505" {
		return ErrWelfareClaimed
	}
	return err
}
