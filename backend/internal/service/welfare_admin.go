package service

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/lib/pq"
)

type welfareQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func welfareLoadBatch(ctx context.Context, q welfareQueryer, id int64, lock bool) (WelfareBatch, error) {
	query := "SELECT " + welfareBatchColumns + " FROM welfare_batches WHERE id=$1"
	if lock {
		query += " FOR UPDATE"
	}
	return scanWelfareBatch(q.QueryRowContext(ctx, query, id))
}
func welfareLoadCodes(ctx context.Context, q welfareQueryer, batchID, generationID int64, unused bool, offset, limit int) ([]WelfareCode, error) {
	rows, err := q.QueryContext(ctx, `SELECT c.id,c.code,c.used_by,c.used_at,COALESCE(u.username,''),COALESCE(u.email,'') FROM welfare_codes c LEFT JOIN users u ON u.id=c.used_by WHERE c.batch_id=$1 AND ($2::bigint=0 OR c.generation_id=$2) AND (NOT $3 OR c.used_by IS NULL) ORDER BY c.id OFFSET $4 LIMIT $5`, batchID, generationID, unused, offset, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	codes := []WelfareCode{}
	for rows.Next() {
		var c WelfareCode
		if err := rows.Scan(&c.ID, &c.Code, &c.UsedBy, &c.UsedAt, &c.UsedByUsername, &c.UsedByEmail); err != nil {
			return nil, err
		}
		codes = append(codes, c)
	}
	return codes, rows.Err()
}
func (s *WelfareService) CreateBatch(ctx context.Context, actor int64, input WelfareCreateInput) (*WelfareGenerateResult, error) {
	if err := s.available(); err != nil {
		return nil, err
	}
	input.Name = strings.TrimSpace(input.Name)
	minor, amount, err := ParseWelfareAmount(input.Amount)
	if err != nil || actor <= 0 || !welfareRequestPattern.MatchString(input.RequestID) || input.Name == "" || utf8.RuneCountInString(input.Name) > 100 || input.Count < 1 || input.Count > 1000 || minor*int64(input.Count) > welfareMaxBudget {
		return nil, ErrWelfareInvalid
	}
	input.Amount = amount
	age := 0
	if input.MinAccountAgeHours != nil {
		age = *input.MinAccountAgeHours
	}
	if age < 0 || age > 8760 {
		return nil, ErrWelfareInvalid
	}
	input.MinAccountAgeHours = &age
	verified, captcha, device := false, true, true
	if input.RequireVerifiedEmail != nil {
		verified = *input.RequireVerifiedEmail
	}
	if input.RequireCaptcha != nil {
		captcha = *input.RequireCaptcha
	}
	if input.DeviceLimit != nil {
		device = *input.DeviceLimit
	}
	input.RequireVerifiedEmail = &verified
	input.RequireCaptcha = &captcha
	input.DeviceLimit = &device
	raw, _ := json.Marshal(input)
	digest := sha256.Sum256(raw)
	requestHash := hex.EncodeToString(digest[:])
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// A durable request lock and persisted digest make retries safe across processes.
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('welfare-create:' || $1,0))`, input.RequestID); err != nil {
		return nil, err
	}
	var existingID int64
	var existingHash string
	err = tx.QueryRowContext(ctx, `SELECT id,request_hash FROM welfare_batches WHERE request_id=$1`, input.RequestID).Scan(&existingID, &existingHash)
	if err == nil {
		if existingHash != requestHash {
			return nil, ErrWelfareRequestConflict
		}
		batch, err := welfareLoadBatch(ctx, tx, existingID, false)
		if err != nil {
			return nil, err
		}
		var generation int64
		if err = tx.QueryRowContext(ctx, `SELECT id FROM welfare_generations WHERE batch_id=$1 AND request_id='initial'`, existingID).Scan(&generation); err != nil {
			return nil, err
		}
		codes, err := welfareLoadCodes(ctx, tx, existingID, generation, false, 0, 1000)
		if err != nil {
			return nil, err
		}
		if err = tx.Commit(); err != nil {
			return nil, err
		}
		return &WelfareGenerateResult{Batch: batch, Codes: codes}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	now := s.now().UTC()
	start := now
	if input.StartsAt != nil {
		start = input.StartsAt.UTC()
	}
	if !input.ExpiresAt.After(now) || !input.ExpiresAt.After(start) || input.ExpiresAt.After(now.AddDate(1, 0, 0)) {
		return nil, ErrWelfareInvalid
	}
	if captcha && !s.CaptchaAvailable(ctx) {
		return nil, ErrWelfareUnavailable
	}
	salt, err := welfareRandom(24)
	if err != nil {
		return nil, err
	}
	var batchID int64
	err = tx.QueryRowContext(ctx, `INSERT INTO welfare_batches(request_id,request_hash,name,amount,starts_at,expires_at,min_account_age_hours,require_verified_email,require_captcha,device_limit,dedup_salt,key_fingerprint,created_by,created_at,updated_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$14) RETURNING id`,
		input.RequestID, requestHash, input.Name, amount, start, input.ExpiresAt.UTC(), age, verified, captcha, device, salt, s.hash("key-version", salt), actor, now).Scan(&batchID)
	if err != nil {
		return nil, err
	}
	result, err := s.generateWelfareCodes(ctx, tx, batchID, actor, "initial", input.Count)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}
func (s *WelfareService) GenerateCodes(ctx context.Context, batchID, actor int64, requestID string, count int) (*WelfareGenerateResult, error) {
	if err := s.available(); err != nil {
		return nil, err
	}
	if actor <= 0 || batchID <= 0 || count < 1 || count > 1000 || !welfareRequestPattern.MatchString(requestID) {
		return nil, ErrWelfareInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	result, err := s.generateWelfareCodes(ctx, tx, batchID, actor, requestID, count)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}
func (s *WelfareService) generateWelfareCodes(ctx context.Context, tx *sql.Tx, batchID, actor int64, requestID string, count int) (*WelfareGenerateResult, error) {
	batch, err := welfareLoadBatch(ctx, tx, batchID, true)
	if err != nil {
		return nil, err
	}
	var generation int64
	var priorCount int
	err = tx.QueryRowContext(ctx, `SELECT id,code_count FROM welfare_generations WHERE batch_id=$1 AND request_id=$2`, batchID, requestID).Scan(&generation, &priorCount)
	if err == nil {
		if priorCount != count {
			return nil, ErrWelfareRequestConflict
		}
		codes, err := welfareLoadCodes(ctx, tx, batchID, generation, false, 0, 1000)
		return &WelfareGenerateResult{Batch: batch, Codes: codes}, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	// Scheduled and paused batches can be stocked, but never a closed/expired batch.
	if batch.Status == "closed" || !s.now().Before(batch.ExpiresAt) {
		return nil, ErrWelfareClosed
	}
	if batch.fingerprint != s.hash("key-version", batch.salt) {
		return nil, ErrWelfareUnavailable
	}
	minor, _, err := ParseWelfareAmount(batch.Amount)
	if err != nil {
		return nil, err
	}
	if batch.IssuedCount+count > 10000 || minor*int64(batch.IssuedCount+count) > welfareMaxBudget {
		return nil, ErrWelfareInvalid
	}
	if err = tx.QueryRowContext(ctx, `INSERT INTO welfare_generations(batch_id,request_id,code_count,created_by) VALUES($1,$2,$3,$4) RETURNING id`, batchID, requestID, count, actor).Scan(&generation); err != nil {
		return nil, err
	}
	values := make([]string, 0, count)
	seen := make(map[string]bool, count)
	for len(values) < count {
		v, err := welfareRandom(16)
		if err != nil {
			return nil, err
		}
		v = "WF-" + strings.ToUpper(v)
		if !seen[v] {
			seen[v] = true
			values = append(values, v)
		}
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO welfare_codes(batch_id,generation_id,code) SELECT $1,$2,v FROM unnest($3::text[]) AS t(v)`, batchID, generation, pq.Array(values)); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE welfare_batches SET issued_count=issued_count+$2,updated_at=NOW() WHERE id=$1`, batchID, count); err != nil {
		return nil, err
	}
	batch.IssuedCount += count
	codes, err := welfareLoadCodes(ctx, tx, batchID, generation, false, 0, 1000)
	return &WelfareGenerateResult{Batch: batch, Codes: codes}, err
}
func (s *WelfareService) GetBatch(ctx context.Context, id int64) (*WelfareBatch, error) {
	if err := s.available(); err != nil {
		return nil, err
	}
	b, err := welfareLoadBatch(ctx, s.db, id, false)
	return &b, err
}
func (s *WelfareService) ListBatches(ctx context.Context, page, size int, search string) (*WelfarePage[WelfareBatch], error) {
	if err := s.available(); err != nil {
		return nil, err
	}
	page, size = welfarePage(page, size)
	search = strings.TrimSpace(search)
	if utf8.RuneCountInString(search) > 100 {
		return nil, ErrWelfareInvalid
	}
	result := &WelfarePage[WelfareBatch]{Items: []WelfareBatch{}, Page: page, PageSize: size}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM welfare_batches WHERE name ILIKE '%'||$1||'%'`, search).Scan(&result.Total); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+welfareBatchColumns+" FROM welfare_batches WHERE name ILIKE '%'||$1||'%' ORDER BY id DESC OFFSET $2 LIMIT $3", search, (page-1)*size, size)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		b, err := scanWelfareBatch(rows)
		if err != nil {
			return nil, err
		}
		result.Items = append(result.Items, b)
	}
	return result, rows.Err()
}
func (s *WelfareService) SetBatchStatus(ctx context.Context, id int64, status string) (*WelfareBatch, error) {
	if err := s.available(); err != nil {
		return nil, err
	}
	if status != "open" && status != "paused" && status != "closed" {
		return nil, ErrWelfareInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	b, err := welfareLoadBatch(ctx, tx, id, true)
	if err != nil {
		return nil, err
	}
	if b.Status == "closed" && status != "closed" {
		return nil, ErrWelfareClosed
	}
	if status == "open" && !s.now().Before(b.ExpiresAt) {
		return nil, ErrWelfareClosed
	}
	if _, err = tx.ExecContext(ctx, `UPDATE welfare_batches SET status=$2,updated_at=NOW() WHERE id=$1`, id, status); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	b.Status = status
	return &b, nil
}
func (s *WelfareService) ListCodes(ctx context.Context, id int64, page, size int, unused bool) (*WelfarePage[WelfareCode], error) {
	if _, err := s.GetBatch(ctx, id); err != nil {
		return nil, err
	}
	page, size = welfarePage(page, size)
	result := &WelfarePage[WelfareCode]{Page: page, PageSize: size}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM welfare_codes WHERE batch_id=$1 AND (NOT $2 OR used_by IS NULL)`, id, unused).Scan(&result.Total); err != nil {
		return nil, err
	}
	var err error
	result.Items, err = welfareLoadCodes(ctx, s.db, id, 0, unused, (page-1)*size, size)
	return result, err
}
func (s *WelfareService) ExportCodes(ctx context.Context, id int64) ([]WelfareCode, error) {
	if _, err := s.GetBatch(ctx, id); err != nil {
		return nil, err
	}
	return welfareLoadCodes(ctx, s.db, id, 0, true, 0, 10000)
}
func (s *WelfareService) ListClaims(ctx context.Context, id int64, page, size int) (*WelfarePage[WelfareClaim], error) {
	if _, err := s.GetBatch(ctx, id); err != nil {
		return nil, err
	}
	page, size = welfarePage(page, size)
	result := &WelfarePage[WelfareClaim]{Items: []WelfareClaim{}, Page: page, PageSize: size}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM welfare_claims WHERE batch_id=$1`, id).Scan(&result.Total); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT l.id,l.user_id,COALESCE(u.username,''),COALESCE(u.email,''),c.code,l.amount::text,l.created_at FROM welfare_claims l LEFT JOIN users u ON u.id=l.user_id JOIN welfare_codes c ON c.id=l.code_id WHERE l.batch_id=$1 ORDER BY l.id DESC OFFSET $2 LIMIT $3`, id, (page-1)*size, size)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c WelfareClaim
		if err := rows.Scan(&c.ID, &c.UserID, &c.Username, &c.Email, &c.Code, &c.Amount, &c.CreatedAt); err != nil {
			return nil, err
		}
		result.Items = append(result.Items, c)
	}
	return result, rows.Err()
}
