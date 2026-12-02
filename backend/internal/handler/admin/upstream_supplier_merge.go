package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/gin-gonic/gin"
)

func normalizeSupplierGateways(base string, input []string) ([]string, error) {
	if len(input) > 32 {
		return nil, infraerrors.BadRequest("SUPPLIER_TOO_MANY_GATEWAYS", "最多配置 16 个备用网关")
	}
	urls := []string{}
	seen := map[string]bool{base: true}
	for _, raw := range input {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		value, err := supplierURL(raw, false)
		if err != nil {
			return nil, err
		}
		if !seen[value] {
			seen[value] = true
			urls = append(urls, value)
		}
	}
	if len(urls) > 16 {
		return nil, infraerrors.BadRequest("SUPPLIER_TOO_MANY_GATEWAYS", "最多配置 16 个备用网关")
	}
	return urls, nil
}

func supplierGatewayVariants(base string, raw []byte) ([]string, error) {
	var aliases []string
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &aliases); err != nil {
			return nil, err
		}
	}
	aliases, err := normalizeSupplierGateways(base, aliases)
	if err != nil {
		return nil, err
	}
	result := []string{}
	seen := map[string]bool{}
	for _, value := range append([]string{base}, aliases...) {
		root := strings.TrimSuffix(value, "/v1")
		for _, candidate := range []string{root, root + "/v1"} {
			if !seen[candidate] {
				seen[candidate] = true
				result = append(result, candidate)
			}
		}
	}
	return result, nil
}

func supplierAccountGateway(ctx context.Context, tx *sql.Tx, id int64, base, requested string) (string, error) {
	requested, err := supplierURL(requested, false)
	if err != nil {
		return "", err
	}
	var raw []byte
	if err := tx.QueryRowContext(ctx, `SELECT gateway_urls FROM manual_upstream_suppliers WHERE id=$1`, id).Scan(&raw); err != nil {
		return "", err
	}
	variants, err := supplierGatewayVariants(base, raw)
	if err != nil {
		return "", err
	}
	for _, candidate := range variants {
		if candidate == requested {
			return requested, nil
		}
	}
	return "", infraerrors.BadRequest("SUPPLIER_GATEWAY_MISMATCH", "只能使用该供应商已配置的网关地址")
}

// Merge keeps the source metadata as an archive and moves only associations.
// Credentials, model mappings, groups, pricing and scheduling stay untouched.
func (h *UpstreamSupplierHandler) Merge(c *gin.Context) {
	sourceID, ok := supplierParam(c)
	if !ok {
		return
	}
	var input struct {
		TargetID int64 `json:"target_supplier_id"`
	}
	if !supplierRequest(c, &input) {
		return
	}
	if input.TargetID <= 0 || input.TargetID == sourceID {
		response.BadRequest(c, "请选择另一个供应商")
		return
	}
	ctx := c.Request.Context()
	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		supplierError(c, err)
		return
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT id,base_url,gateway_urls,merged_into_id FROM manual_upstream_suppliers WHERE id IN ($1,$2) ORDER BY id FOR UPDATE`, sourceID, input.TargetID)
	if err != nil {
		supplierError(c, err)
		return
	}
	type stored struct {
		id     int64
		base   string
		raw    []byte
		merged sql.NullInt64
	}
	values := map[int64]stored{}
	for rows.Next() {
		var value stored
		if err = rows.Scan(&value.id, &value.base, &value.raw, &value.merged); err != nil {
			break
		}
		values[value.id] = value
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		supplierError(c, err)
		return
	}
	source, sourceOK := values[sourceID]
	target, targetOK := values[input.TargetID]
	if !sourceOK || !targetOK {
		supplierError(c, sql.ErrNoRows)
		return
	}
	if target.merged.Valid {
		response.Error(c, 409, "目标供应商已合并，请刷新后重试")
		return
	}
	if source.merged.Valid {
		if source.merged.Int64 == input.TargetID {
			response.Success(c, gin.H{"id": input.TargetID, "replayed": true})
			return
		}
		response.Error(c, 409, "此供应商已合并到其他供应商")
		return
	}
	var sourceAliases, targetAliases []string
	if err = json.Unmarshal(source.raw, &sourceAliases); err == nil {
		err = json.Unmarshal(target.raw, &targetAliases)
	}
	if err != nil {
		supplierError(c, err)
		return
	}
	aliases, err := normalizeSupplierGateways(target.base, append(append(targetAliases, source.base), sourceAliases...))
	if err != nil {
		supplierError(c, err)
		return
	}
	encoded, err := json.Marshal(aliases)
	if err != nil {
		supplierError(c, err)
		return
	}
	if _, err = tx.ExecContext(ctx, `UPDATE manual_upstream_suppliers SET gateway_urls=$2::jsonb,updated_at=NOW() WHERE id=$1`, input.TargetID, string(encoded)); err != nil {
		supplierError(c, err)
		return
	}
	moved, err := tx.ExecContext(ctx, `UPDATE accounts SET extra=COALESCE(extra,'{}'::jsonb)||jsonb_build_object('manual_supplier_id',$2::text),updated_at=NOW() WHERE deleted_at IS NULL AND extra->>'manual_supplier_id'=$1`, strconv.FormatInt(sourceID, 10), strconv.FormatInt(input.TargetID, 10))
	if err != nil {
		supplierError(c, err)
		return
	}
	count, err := moved.RowsAffected()
	if err != nil {
		supplierError(c, err)
		return
	}
	if _, err = tx.ExecContext(ctx, `UPDATE manual_upstream_suppliers SET merged_into_id=$2,updated_at=NOW() WHERE id=$1 OR merged_into_id=$1`, sourceID, input.TargetID); err != nil {
		supplierError(c, err)
		return
	}
	if err = tx.Commit(); err != nil {
		supplierError(c, err)
		return
	}
	response.Success(c, gin.H{"id": input.TargetID, "moved_accounts": count})
}
