package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/lib/pq"
)

const manualSupplierID = "manual_supplier_id"

// UpstreamSupplierHandler manages local metadata only; it has no upstream client.
type UpstreamSupplierHandler struct {
	db       *sql.DB
	accounts *AccountHandler
}

func NewUpstreamSupplierHandler(db *sql.DB, accounts *AccountHandler) *UpstreamSupplierHandler {
	return &UpstreamSupplierHandler{db: db, accounts: accounts}
}

type manualSupplier struct {
	ID           int64     `json:"id"`
	Name         string    `json:"name"`
	BaseURL      string    `json:"base_url"`
	GatewayURLs  []string  `json:"gateway_urls"`
	RechargeURL  string    `json:"recharge_url"`
	Balance      *float64  `json:"balance"`
	Notes        string    `json:"notes"`
	AccountCount int       `json:"account_count"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

func supplierURL(raw string, optional bool) (string, error) {
	raw = strings.TrimSpace(raw)
	if optional && raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 2048 || u == nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.Fragment != "" || (!optional && u.RawQuery != "") {
		return "", infraerrors.BadRequest("SUPPLIER_INVALID_URL", "请填写完整的 HTTP 或 HTTPS 地址，网关地址不能包含登录信息、查询参数或锚点")
	}
	if !optional {
		u.Path = strings.TrimRight(u.Path, "/")
		u.RawPath = strings.TrimRight(u.RawPath, "/")
	}
	return u.String(), nil
}

func supplierRequest(c *gin.Context, dst any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
	d := json.NewDecoder(c.Request.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil || d.Decode(new(any)) != io.EOF {
		response.BadRequest(c, "请求格式不正确")
		return false
	}
	return true
}

func supplierParam(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("supplierID"), 10, 64)
	if err != nil || id <= 0 {
		response.BadRequest(c, "供应商编号不正确")
		return 0, false
	}
	return id, true
}

func supplierError(c *gin.Context, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		response.NotFound(c, "供应商不存在")
		return
	}
	response.ErrorFrom(c, err)
}

func (h *UpstreamSupplierHandler) List(c *gin.Context) {
	rows, err := h.db.QueryContext(c.Request.Context(), `SELECT s.id,s.name,s.base_url,s.recharge_url,s.balance,s.notes,s.created_at,s.updated_at,s.gateway_urls,
        (SELECT COUNT(*) FROM accounts a WHERE a.deleted_at IS NULL AND a.extra->>'manual_supplier_id'=s.id::text)
        FROM manual_upstream_suppliers s WHERE s.merged_into_id IS NULL ORDER BY s.id`)
	if err != nil {
		supplierError(c, err)
		return
	}
	defer rows.Close()
	items := []manualSupplier{}
	for rows.Next() {
		var s manualSupplier
		var gateways []byte
		if err = rows.Scan(&s.ID, &s.Name, &s.BaseURL, &s.RechargeURL, &s.Balance, &s.Notes, &s.CreatedAt, &s.UpdatedAt, &gateways, &s.AccountCount); err != nil {
			supplierError(c, err)
			return
		}
		items = append(items, s)
		if err = json.Unmarshal(gateways, &items[len(items)-1].GatewayURLs); err != nil {
			supplierError(c, err)
			return
		}
	}
	if err = rows.Err(); err != nil {
		supplierError(c, err)
		return
	}
	response.Success(c, items)
}

func (h *UpstreamSupplierHandler) Save(c *gin.Context) {
	var input struct {
		Name        string    `json:"name"`
		BaseURL     string    `json:"base_url"`
		RechargeURL string    `json:"recharge_url"`
		Balance     *float64  `json:"balance"`
		Notes       string    `json:"notes"`
		GatewayURLs *[]string `json:"gateway_urls"`
	}
	if !supplierRequest(c, &input) {
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || len([]rune(input.Name)) > 100 || len([]rune(input.Notes)) > 2000 || (input.Balance != nil && (math.IsInf(*input.Balance, 0) || math.IsNaN(*input.Balance) || math.Abs(*input.Balance) >= 1e14)) {
		response.BadRequest(c, "请检查供应商名称、备注或余额")
		return
	}
	var err error
	if input.BaseURL, err = supplierURL(input.BaseURL, false); err != nil {
		supplierError(c, err)
		return
	}
	if input.RechargeURL, err = supplierURL(input.RechargeURL, true); err != nil {
		supplierError(c, err)
		return
	}
	var id int64
	var gatewayPayload any
	if input.GatewayURLs != nil {
		gateways, normalizeErr := normalizeSupplierGateways(input.BaseURL, *input.GatewayURLs)
		if normalizeErr != nil {
			supplierError(c, normalizeErr)
			return
		}
		encoded, _ := json.Marshal(gateways)
		gatewayPayload = string(encoded)
	}
	if c.Param("supplierID") == "" {
		err = h.db.QueryRowContext(c.Request.Context(), `INSERT INTO manual_upstream_suppliers(name,base_url,recharge_url,balance,notes,gateway_urls) VALUES($1,$2,$3,$4,$5,COALESCE($6::jsonb,'[]'::jsonb)) RETURNING id`, input.Name, input.BaseURL, input.RechargeURL, input.Balance, input.Notes, gatewayPayload).Scan(&id)
	} else {
		var ok bool
		id, ok = supplierParam(c)
		if !ok {
			return
		}
		err = h.db.QueryRowContext(c.Request.Context(), `UPDATE manual_upstream_suppliers SET name=$2,base_url=$3,recharge_url=$4,balance=$5,notes=$6,gateway_urls=COALESCE($7::jsonb,gateway_urls),updated_at=NOW() WHERE id=$1 AND merged_into_id IS NULL RETURNING id`, id, input.Name, input.BaseURL, input.RechargeURL, input.Balance, input.Notes, gatewayPayload).Scan(&id)
	}
	if err != nil {
		supplierError(c, err)
		return
	}
	response.Success(c, gin.H{"id": id})
}

// Row locks serialize creation/association and deletion without changing the
// existing account repository or its transaction boundaries.
func (h *UpstreamSupplierHandler) locked(c *gin.Context) (*sql.Tx, int64, string, error) {
	id, ok := supplierParam(c)
	if !ok {
		return nil, 0, "", nil
	}
	tx, err := h.db.BeginTx(c.Request.Context(), nil)
	if err != nil {
		return nil, 0, "", err
	}
	var base string
	err = tx.QueryRowContext(c.Request.Context(), `SELECT base_url FROM manual_upstream_suppliers WHERE id=$1 AND merged_into_id IS NULL FOR UPDATE`, id).Scan(&base)
	if err != nil {
		_ = tx.Rollback()
		return nil, 0, "", err
	}
	return tx, id, base, nil
}

func (h *UpstreamSupplierHandler) Delete(c *gin.Context) {
	tx, id, _, err := h.locked(c)
	if err != nil {
		supplierError(c, err)
		return
	}
	if tx == nil {
		return
	}
	defer tx.Rollback()
	var count int
	err = tx.QueryRowContext(c.Request.Context(), `SELECT COUNT(*) FROM accounts WHERE deleted_at IS NULL AND extra->>'manual_supplier_id'=$1`, strconv.FormatInt(id, 10)).Scan(&count)
	if err != nil {
		supplierError(c, err)
		return
	}
	if count > 0 {
		response.Error(c, 409, "请先解除或删除供应商下的本地 Key 账号")
		return
	}
	if err = tx.QueryRowContext(c.Request.Context(), `SELECT COUNT(*) FROM manual_upstream_suppliers WHERE merged_into_id=$1`, id).Scan(&count); err != nil {
		supplierError(c, err)
		return
	}
	if count > 0 {
		response.Error(c, 409, "此供应商保留已合并的来源记录，不能直接删除")
		return
	}
	if _, err = tx.ExecContext(c.Request.Context(), `DELETE FROM manual_upstream_suppliers WHERE id=$1`, id); err == nil {
		err = tx.Commit()
	}
	if err != nil {
		supplierError(c, err)
		return
	}
	response.Success(c, gin.H{"deleted": true})
}

func (h *UpstreamSupplierHandler) Accounts(c *gin.Context) {
	id, ok := supplierParam(c)
	if !ok {
		return
	}
	var base string
	var gatewayJSON []byte
	if err := h.db.QueryRowContext(c.Request.Context(), `SELECT base_url,gateway_urls FROM manual_upstream_suppliers WHERE id=$1 AND merged_into_id IS NULL`, id).Scan(&base, &gatewayJSON); err != nil {
		supplierError(c, err)
		return
	}
	candidates := c.Query("candidates") == "true"
	query := `SELECT id FROM accounts WHERE deleted_at IS NULL AND type='apikey' AND extra->>'manual_supplier_id'=$1 ORDER BY id DESC`
	var argument any = strconv.FormatInt(id, 10)
	if candidates {
		gateways, decodeErr := supplierGatewayVariants(base, gatewayJSON)
		if decodeErr != nil {
			supplierError(c, decodeErr)
			return
		}
		query = `SELECT id FROM accounts WHERE deleted_at IS NULL AND type='apikey' AND COALESCE(extra->>'manual_supplier_id','')='' AND RTRIM(credentials->>'base_url','/')=ANY($1::text[]) ORDER BY id DESC`
		argument = pq.Array(gateways)
	}
	rows, err := h.db.QueryContext(c.Request.Context(), query, argument)
	if err != nil {
		supplierError(c, err)
		return
	}
	ids := []int64{}
	for rows.Next() {
		var accountID int64
		if err = rows.Scan(&accountID); err != nil {
			break
		}
		ids = append(ids, accountID)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		supplierError(c, err)
		return
	}
	accounts, err := h.accounts.adminService.GetAccountsByIDs(c.Request.Context(), ids)
	if err != nil {
		supplierError(c, err)
		return
	}
	items := make([]*dto.Account, 0, len(accounts))
	for _, a := range accounts {
		items = append(items, dto.AccountFromService(a))
	}
	response.Success(c, items)
}

func prepareSupplierAccount(req *CreateAccountRequest, id int64, base string) error {
	switch req.Platform {
	case service.PlatformOpenAI, service.PlatformAnthropic, service.PlatformGemini, service.PlatformGrok, service.PlatformKimi, service.PlatformZhipu, service.PlatformDeepseek:
	default:
		return infraerrors.BadRequest("SUPPLIER_INVALID_PLATFORM", "请选择支持的 Key 模型类型")
	}
	key, _ := req.Credentials["api_key"].(string)
	if strings.TrimSpace(key) == "" {
		return infraerrors.BadRequest("SUPPLIER_KEY_REQUIRED", "请填写 API Key")
	}
	req.Type = service.AccountTypeAPIKey
	// Supplier creation deliberately exposes only a small local configuration.
	req.Credentials = map[string]any{"api_key": strings.TrimSpace(key), "base_url": base}
	req.Extra = map[string]any{manualSupplierID: strconv.FormatInt(id, 10)}
	if req.Platform == service.PlatformOpenAI {
		req.Extra["openai_passthrough"] = true
	}
	if req.Platform == service.PlatformAnthropic {
		req.Extra["anthropic_passthrough"] = true
	}
	disabled := false
	req.ProbeEnabled = &disabled
	req.GroupSyncEnabled = &disabled
	return nil
}

func (h *UpstreamSupplierHandler) CreateAccount(c *gin.Context) {
	var req CreateAccountRequest
	if !supplierRequest(c, &req) {
		return
	}
	tx, id, base, err := h.locked(c)
	if err != nil {
		supplierError(c, err)
		return
	}
	if tx == nil {
		return
	}
	defer tx.Rollback()
	if requested, _ := req.Credentials["base_url"].(string); requested != "" && requested != base {
		if base, err = supplierAccountGateway(c.Request.Context(), tx, id, base, requested); err != nil {
			supplierError(c, err)
			return
		}
	}
	if err = prepareSupplierAccount(&req, id, base); err != nil {
		supplierError(c, err)
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || (req.RateMultiplier != nil && *req.RateMultiplier < 0) || req.Concurrency < 1 {
		response.BadRequest(c, "请检查账号名称、倍率与并发上限")
		return
	}
	if req.Priority < 1 {
		req.Priority = 1
	}
	// Reuse local account validation and idempotency, without initiating any
	// upstream discovery or capability probes from this manual workflow.
	result, err := executeAdminIdempotent(c, "admin.suppliers.accounts.create", req, service.DefaultWriteIdempotencyTTL(), func(ctx context.Context) (any, error) {
		account, err := h.accounts.adminService.CreateAccount(ctx, &service.CreateAccountInput{
			Name: req.Name, Platform: req.Platform, Type: req.Type,
			Credentials: req.Credentials, Extra: req.Extra,
			Concurrency: req.Concurrency, Priority: req.Priority, RateMultiplier: req.RateMultiplier,
			GroupIDs: req.GroupIDs, ProbeEnabled: req.ProbeEnabled, GroupSyncEnabled: req.GroupSyncEnabled,
		})
		if err != nil {
			return nil, err
		}
		return h.accounts.buildAccountResponseWithRuntime(ctx, account), nil
	})
	if err != nil {
		var mixedErr *service.MixedChannelError
		if errors.As(err, &mixedErr) {
			response.Error(c, http.StatusConflict, mixedErr.Error())
			return
		}
		supplierError(c, err)
		return
	}
	if result != nil && result.Replayed {
		c.Header("X-Idempotency-Replayed", "true")
	}
	response.Success(c, result.Data)
}

func (h *UpstreamSupplierHandler) Associate(c *gin.Context) {
	var input struct {
		AccountID int64 `json:"account_id"`
	}
	if !supplierRequest(c, &input) {
		return
	}
	if input.AccountID <= 0 {
		response.BadRequest(c, "请选择本地账号")
		return
	}
	tx, id, base, err := h.locked(c)
	if err != nil {
		supplierError(c, err)
		return
	}
	if tx == nil {
		return
	}
	defer tx.Rollback()
	account, err := h.accounts.adminService.GetAccount(c.Request.Context(), input.AccountID)
	if err != nil {
		supplierError(c, err)
		return
	}
	raw, _ := account.Credentials["base_url"].(string)
	accountBase, err := supplierAccountGateway(c.Request.Context(), tx, id, base, raw)
	if account.Type != service.AccountTypeAPIKey || err != nil {
		response.BadRequest(c, "只能关联使用该供应商网关地址的本地 Key 账号")
		return
	}
	// Compare-and-set prevents two suppliers concurrently taking one account.
	result, err := tx.ExecContext(c.Request.Context(), `UPDATE accounts SET extra=COALESCE(extra,'{}'::jsonb)||jsonb_build_object('manual_supplier_id',$2::text),updated_at=NOW() WHERE id=$1 AND deleted_at IS NULL AND type='apikey' AND COALESCE(extra->>'manual_supplier_id','')='' AND RTRIM(credentials->>'base_url','/')=$3`, input.AccountID, strconv.FormatInt(id, 10), accountBase)
	if err == nil {
		var n int64
		n, err = result.RowsAffected()
		if err == nil && n == 0 {
			err = infraerrors.Conflict("SUPPLIER_ACCOUNT_ALREADY_LINKED", "该账号已关联供应商，请刷新后重试")
		}
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		supplierError(c, err)
		return
	}
	response.Success(c, gin.H{"linked": true})
}

func (h *UpstreamSupplierHandler) Unlink(c *gin.Context) {
	id, ok := supplierParam(c)
	if !ok {
		return
	}
	accountID, err := strconv.ParseInt(c.Param("accountID"), 10, 64)
	if err != nil || accountID <= 0 {
		response.BadRequest(c, "账号编号不正确")
		return
	}
	result, err := h.db.ExecContext(c.Request.Context(), `UPDATE accounts SET extra=extra-'manual_supplier_id',updated_at=NOW() WHERE id=$1 AND deleted_at IS NULL AND extra->>'manual_supplier_id'=$2`, accountID, strconv.FormatInt(id, 10))
	if err != nil {
		supplierError(c, err)
		return
	}
	n, err := result.RowsAffected()
	if err != nil {
		supplierError(c, err)
		return
	}
	if n == 0 {
		response.NotFound(c, "关联不存在")
		return
	}
	response.Success(c, gin.H{"unlinked": true})
}
