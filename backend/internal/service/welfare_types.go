package service

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const RedeemTypeWelfareReward = "welfare_reward"
const welfareMaxBudget int64 = 1000000 * 100000000

var (
	ErrWelfareUnavailable     = infraerrors.ServiceUnavailable("WELFARE_UNAVAILABLE", "welfare redemption is temporarily unavailable")
	ErrWelfareInvalid         = infraerrors.BadRequest("WELFARE_INVALID", "invalid welfare request")
	ErrWelfareNotFound        = infraerrors.NotFound("WELFARE_CODE_NOT_FOUND", "welfare code not found")
	ErrWelfareClosed          = infraerrors.Conflict("WELFARE_CLOSED", "this welfare activity is not available")
	ErrWelfareClaimed         = infraerrors.Conflict("WELFARE_ALREADY_CLAIMED", "this welfare activity has already been claimed or its participation conditions are not met")
	ErrWelfareEligibility     = infraerrors.Forbidden("WELFARE_NOT_ELIGIBLE", "the account does not meet this activity's participation conditions")
	ErrWelfareEmailRequired   = infraerrors.Forbidden("WELFARE_EMAIL_VERIFICATION_REQUIRED", "this activity requires verification of your current account email")
	ErrWelfareAccountTooNew   = infraerrors.Forbidden("WELFARE_ACCOUNT_TOO_NEW", "the account has not reached this activity's minimum registration age")
	ErrWelfareAccountInactive = infraerrors.Forbidden("WELFARE_ACCOUNT_INACTIVE", "the account is unavailable; please contact the administrator")
	ErrWelfareChallenge       = infraerrors.BadRequest("WELFARE_CHALLENGE_REQUIRED", "please refresh the welfare verification and try again")
	ErrWelfareBrowserSession  = infraerrors.BadRequest("WELFARE_BROWSER_SESSION_REQUIRED", "the browser could not retain the redemption session; use HTTPS and allow this site's cookies")
	ErrWelfareRateLimited     = infraerrors.TooManyRequests("WELFARE_RATE_LIMITED", "too many welfare attempts; please try again in a minute")
	ErrWelfareRequestConflict = infraerrors.Conflict("WELFARE_REQUEST_CONFLICT", "this request ID was already used with different parameters")
	welfareAmountPattern      = regexp.MustCompile(`^(0|[1-9][0-9]{0,6})(\.[0-9]{1,8})?$`)
	welfareCodePattern        = regexp.MustCompile(`^WF-[A-Fa-f0-9]{32}$`)
	welfareRequestPattern     = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)
)

type WelfareService struct {
	db           *sql.DB
	secret       []byte
	settings     *SettingService
	authCache    APIKeyAuthCacheInvalidator
	billingCache *BillingCacheService
	now          func() time.Time
}

func NewWelfareService(db *sql.DB, cfg *config.Config, settings *SettingService, authCache APIKeyAuthCacheInvalidator, billingCache *BillingCacheService) *WelfareService {
	s := &WelfareService{db: db, settings: settings, authCache: authCache, billingCache: billingCache, now: time.Now}
	if cfg != nil {
		s.secret = []byte(cfg.JWT.Secret)
	}
	return s
}

type WelfareBatch struct {
	ID                   int64     `json:"id"`
	Name                 string    `json:"name"`
	Amount               string    `json:"amount"`
	Status               string    `json:"status"`
	StartsAt             time.Time `json:"starts_at"`
	ExpiresAt            time.Time `json:"expires_at"`
	IssuedCount          int       `json:"issued_count"`
	ClaimedCount         int       `json:"claimed_count"`
	MinAccountAgeHours   int       `json:"min_account_age_hours"`
	RequireVerifiedEmail bool      `json:"require_verified_email"`
	RequireCaptcha       bool      `json:"require_captcha"`
	DeviceLimit          bool      `json:"device_limit"`
	CreatedAt            time.Time `json:"created_at"`
	salt                 string
	fingerprint          string
}
type WelfareCreateInput struct {
	RequestID            string     `json:"request_id"`
	Name                 string     `json:"name"`
	Amount               string     `json:"amount"`
	Count                int        `json:"count"`
	StartsAt             *time.Time `json:"starts_at"`
	ExpiresAt            time.Time  `json:"expires_at"`
	MinAccountAgeHours   *int       `json:"min_account_age_hours"`
	RequireVerifiedEmail *bool      `json:"require_verified_email"`
	RequireCaptcha       *bool      `json:"require_captcha"`
	DeviceLimit          *bool      `json:"device_limit"`
}
type WelfareCode struct {
	ID             int64      `json:"id"`
	Code           string     `json:"code"`
	UsedBy         *int64     `json:"used_by,omitempty"`
	UsedByUsername string     `json:"used_by_username,omitempty"`
	UsedByEmail    string     `json:"used_by_email,omitempty"`
	UsedAt         *time.Time `json:"used_at,omitempty"`
}
type WelfareGenerateResult struct {
	Batch WelfareBatch  `json:"batch"`
	Codes []WelfareCode `json:"codes"`
}
type WelfareClaimResult struct {
	ID         int64     `json:"id"`
	Message    string    `json:"message"`
	Type       string    `json:"type"`
	Value      float64   `json:"value"`
	NewBalance float64   `json:"new_balance"`
	ClaimedAt  time.Time `json:"claimed_at"`
}
type WelfareClaim struct {
	ID        int64     `json:"id"`
	UserID    int64     `json:"user_id"`
	Username  string    `json:"username"`
	Email     string    `json:"email"`
	Code      string    `json:"code"`
	Amount    string    `json:"amount"`
	CreatedAt time.Time `json:"created_at"`
}
type WelfarePage[T any] struct {
	Items    []T   `json:"items"`
	Total    int64 `json:"total"`
	Page     int   `json:"page"`
	PageSize int   `json:"page_size"`
}
type WelfarePreparation struct {
	ClaimToken           string    `json:"claim_token"`
	Amount               string    `json:"amount"`
	ExpiresAt            time.Time `json:"expires_at"`
	RequireCaptcha       bool      `json:"require_captcha"`
	RequireVerifiedEmail bool      `json:"require_verified_email"`
	MinAccountAgeHours   int       `json:"min_account_age_hours"`
	DeviceLimit          bool      `json:"device_limit"`
}
type welfareChallenge struct {
	ID         string `json:"id"`
	UserID     int64  `json:"uid"`
	BatchID    int64  `json:"bid"`
	CodeHash   string `json:"code"`
	DeviceHash string `json:"device"`
	IPHash     string `json:"ip"`
	Expires    int64  `json:"exp"`
}
type welfareKey struct{ kind, hash string }

func IsWelfareCode(code string) bool {
	return welfareCodePattern.MatchString(NormalizeWelfareCode(code))
}
func NormalizeWelfareCode(code string) string { return strings.ToUpper(strings.TrimSpace(code)) }

func NormalizeWelfareIP(raw string) (string, error) {
	ip, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil || ip.IsUnspecified() || ip.IsMulticast() || ip.Zone() != "" {
		return "", ErrWelfareChallenge
	}
	return ip.Unmap().String(), nil
}
func ParseWelfareAmount(raw string) (int64, string, error) {
	raw = strings.TrimSpace(raw)
	if !welfareAmountPattern.MatchString(raw) {
		return 0, "", ErrWelfareInvalid
	}
	parts := strings.SplitN(raw, ".", 2)
	whole, _ := strconv.ParseInt(parts[0], 10, 64)
	fraction := ""
	if len(parts) == 2 {
		fraction = parts[1]
	}
	fraction += strings.Repeat("0", 8-len(fraction))
	minor, _ := strconv.ParseInt(fraction, 10, 64)
	minor += whole * 100000000
	if minor <= 0 || minor > welfareMaxBudget {
		return 0, "", ErrWelfareInvalid
	}
	return minor, fmt.Sprintf("%d.%08d", minor/100000000, minor%100000000), nil
}
func welfareRandom(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
func (s *WelfareService) hash(parts ...string) string {
	h := hmac.New(sha256.New, s.secret)
	for _, p := range parts {
		fmt.Fprintf(h, "%d:%s", len(p), p)
	}
	return hex.EncodeToString(h.Sum(nil))
}
func (s *WelfareService) available() error {
	if s == nil || s.db == nil || len(s.secret) < 16 {
		return ErrWelfareUnavailable
	}
	return nil
}
func (s *WelfareService) key(batch WelfareBatch, kind, value string) welfareKey {
	return welfareKey{kind, s.hash("claim", batch.salt, strconv.FormatInt(batch.ID, 10), kind, value)}
}
func (s *WelfareService) sign(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	p := base64.RawURLEncoding.EncodeToString(b)
	return p + "." + s.hash("welfare-token", p), nil
}
func (s *WelfareService) verify(token string, v any) error {
	if len(token) > 4096 {
		return ErrWelfareChallenge
	}
	p, sig, ok := strings.Cut(token, ".")
	if !ok || !hmac.Equal([]byte(sig), []byte(s.hash("welfare-token", p))) {
		return ErrWelfareChallenge
	}
	b, err := base64.RawURLEncoding.DecodeString(p)
	if err != nil || json.Unmarshal(b, v) != nil {
		return ErrWelfareChallenge
	}
	return nil
}
func (s *WelfareService) NewDeviceToken() (string, error) {
	id, err := welfareRandom(24)
	if err != nil {
		return "", err
	}
	return id + "." + s.hash("welfare-device", id), nil
}
func (s *WelfareService) DeviceID(token string) (string, error) {
	id, sig, ok := strings.Cut(token, ".")
	b, err := hex.DecodeString(id)
	if !ok || err != nil || len(b) != 24 || !hmac.Equal([]byte(sig), []byte(s.hash("welfare-device", id))) {
		return "", ErrWelfareChallenge
	}
	return id, nil
}
func (s *WelfareService) CaptchaAvailable(ctx context.Context) bool {
	if s == nil || s.settings == nil {
		return false
	}
	cfg, err := s.settings.GetCaptchaProviderConfig(ctx)
	if err != nil {
		return false
	}
	if captchaProvidersConflict(cfg.TurnstileEnabled, cfg.Tencent.Enabled, cfg.Aliyun.Enabled) {
		return false
	}
	public, err := s.settings.settingRepo.GetMultiple(ctx, []string{SettingKeyTurnstileSiteKey, SettingKeyAliyunCaptchaPrefix})
	if err != nil {
		return false
	}
	nonempty := func(v string) bool { return strings.TrimSpace(v) != "" }
	return (cfg.TurnstileEnabled && nonempty(cfg.TurnstileSecretKey) && nonempty(public[SettingKeyTurnstileSiteKey])) ||
		(cfg.Tencent.Enabled && nonempty(cfg.Tencent.AppID) && nonempty(cfg.Tencent.AppSecretKey) && nonempty(cfg.Tencent.CloudSecretID) && nonempty(cfg.Tencent.CloudSecretKey)) ||
		(cfg.Aliyun.Enabled && nonempty(cfg.Aliyun.AccessKeyID) && nonempty(cfg.Aliyun.AccessKeySecret) && nonempty(cfg.Aliyun.SceneID) && nonempty(public[SettingKeyAliyunCaptchaPrefix]))
}
func welfareNotFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrWelfareNotFound
	}
	return err
}

const welfareBatchColumns = `id,name,amount::text,status,starts_at,expires_at,issued_count,claimed_count,min_account_age_hours,require_verified_email,require_captcha,device_limit,created_at,dedup_salt,key_fingerprint`

type welfareScanner interface{ Scan(...any) error }

func scanWelfareBatch(row welfareScanner) (WelfareBatch, error) {
	var b WelfareBatch
	err := row.Scan(&b.ID, &b.Name, &b.Amount, &b.Status, &b.StartsAt, &b.ExpiresAt, &b.IssuedCount, &b.ClaimedCount, &b.MinAccountAgeHours, &b.RequireVerifiedEmail, &b.RequireCaptcha, &b.DeviceLimit, &b.CreatedAt, &b.salt, &b.fingerprint)
	return b, welfareNotFound(err)
}
func welfarePage(page, size int) (int, int) {
	if page < 1 {
		page = 1
	}
	if size < 1 || size > 100 {
		size = 20
	}
	if page > 100000 {
		page = 100000
	}
	return page, size
}
func (s *WelfareService) checkBatch(b WelfareBatch) error {
	if !hmac.Equal([]byte(b.fingerprint), []byte(s.hash("key-version", b.salt))) {
		return ErrWelfareUnavailable
	}
	now := s.now()
	if b.Status != "open" || now.Before(b.StartsAt) || !now.Before(b.ExpiresAt) {
		return ErrWelfareClosed
	}
	return nil
}
