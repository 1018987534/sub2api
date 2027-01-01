package handler

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

const welfareDeviceCookie = "__Host-welfare_device"

type WelfareHandler struct {
	service *service.WelfareService
	auth    *service.AuthService
	cfg     *config.Config
}

func NewWelfareHandler(s *service.WelfareService, auth *service.AuthService, cfg *config.Config) *WelfareHandler {
	return &WelfareHandler{service: s, auth: auth, cfg: cfg}
}
func welfareError(c *gin.Context, err error) {
	reason := infraerrors.Reason(err)
	if !strings.HasPrefix(reason, "WELFARE_") && !strings.HasPrefix(reason, "TURNSTILE_") && !strings.HasPrefix(reason, "TENCENT_CAPTCHA_") && !strings.HasPrefix(reason, "ALIYUN_CAPTCHA_") && reason != "CAPTCHA_PROVIDER_CONFLICT" {
		slog.Error("welfare operation failed", "reason", reason)
		err = service.ErrWelfareUnavailable
	}
	response.ErrorFrom(c, err)
}
func (h *WelfareHandler) clientIP(c *gin.Context) (string, error) {
	// Never permit legacy/raw forwarded-header overrides on a gift claim.
	value, err := service.NormalizeWelfareIP(ip.GetTrustedClientIP(c))
	if err != nil {
		return "", err
	}
	if h.cfg != nil && h.cfg.Server.Mode == "release" {
		a, _ := netip.ParseAddr(value)
		if a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() {
			return "", service.ErrWelfareChallenge
		}
	}
	return value, nil
}
func (h *WelfareHandler) Prepare(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		response.Unauthorized(c, "User not authenticated")
		return
	}
	var req RedeemRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request")
		return
	}
	remote, err := h.clientIP(c)
	if err != nil {
		welfareError(c, err)
		return
	}
	if err = h.service.ReserveAttempt(c.Request.Context(), subject.UserID, remote); err != nil {
		welfareError(c, err)
		return
	}
	cookie, _ := c.Cookie(welfareDeviceCookie)
	if _, err = h.service.DeviceID(cookie); err != nil {
		cookie, err = h.service.NewDeviceToken()
		if err != nil {
			welfareError(c, err)
			return
		}
		http.SetCookie(c.Writer, &http.Cookie{Name: welfareDeviceCookie, Value: cookie, Path: "/", MaxAge: 365 * 24 * 3600, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
	}
	result, err := h.service.Prepare(c.Request.Context(), subject.UserID, req.Code, remote, cookie)
	if err != nil {
		welfareError(c, err)
		return
	}
	response.Success(c, result)
}
func (h *WelfareHandler) Redeem(c *gin.Context, req RedeemRequest) {
	c.Header("Cache-Control", "no-store")
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		response.Unauthorized(c, "User not authenticated")
		return
	}
	remote, err := h.clientIP(c)
	if err != nil {
		welfareError(c, err)
		return
	}
	if err = h.service.ReserveAttempt(c.Request.Context(), subject.UserID, remote); err != nil {
		welfareError(c, err)
		return
	}
	cookie, _ := c.Cookie(welfareDeviceCookie)
	result, err := h.service.Claim(c.Request.Context(), service.WelfareClaimInput{UserID: subject.UserID, Code: req.Code, IP: remote, DeviceToken: cookie, ClaimToken: req.ClaimToken, VerifyCaptcha: func(ctx context.Context) error {
		if h.auth == nil {
			return service.ErrWelfareUnavailable
		}
		return h.auth.VerifyCaptcha(ctx, captchaProof(req.TurnstileToken, req.TencentCaptchaTicket, req.TencentCaptchaRandstr), remote)
	}})
	if err != nil {
		welfareError(c, err)
		return
	}
	response.Success(c, result)
}
func welfareID(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.BadRequest(c, "Invalid welfare batch ID")
		return 0, false
	}
	return id, true
}
func welfarePagination(c *gin.Context) (int, int) {
	page, _ := strconv.Atoi(c.Query("page"))
	size, _ := strconv.Atoi(c.Query("page_size"))
	return page, size
}
func (h *WelfareHandler) AdminList(c *gin.Context) {
	page, size := welfarePagination(c)
	result, err := h.service.ListBatches(c.Request.Context(), page, size, c.Query("search"))
	if err != nil {
		welfareError(c, err)
		return
	}
	response.Success(c, result)
}
func (h *WelfareHandler) AdminCapabilities(c *gin.Context) {
	response.Success(c, gin.H{"captcha_available": h.service.CaptchaAvailable(c.Request.Context()), "phone_verification_available": false, "max_generate_count": 1000, "max_batch_count": 10000})
}
func (h *WelfareHandler) AdminGet(c *gin.Context) {
	id, ok := welfareID(c)
	if !ok {
		return
	}
	result, err := h.service.GetBatch(c.Request.Context(), id)
	if err != nil {
		welfareError(c, err)
		return
	}
	response.Success(c, result)
}
func (h *WelfareHandler) AdminCreate(c *gin.Context) {
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		response.Unauthorized(c, "User not authenticated")
		return
	}
	var input service.WelfareCreateInput
	if err := c.ShouldBindJSON(&input); err != nil {
		response.BadRequest(c, "Invalid welfare request")
		return
	}
	result, err := h.service.CreateBatch(c.Request.Context(), subject.UserID, input)
	if err != nil {
		welfareError(c, err)
		return
	}
	response.Success(c, result)
}
func (h *WelfareHandler) AdminGenerate(c *gin.Context) {
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		response.Unauthorized(c, "User not authenticated")
		return
	}
	id, ok := welfareID(c)
	if !ok {
		return
	}
	var req struct {
		RequestID string `json:"request_id"`
		Count     int    `json:"count"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid welfare generation request")
		return
	}
	result, err := h.service.GenerateCodes(c.Request.Context(), id, subject.UserID, req.RequestID, req.Count)
	if err != nil {
		welfareError(c, err)
		return
	}
	response.Success(c, result)
}
func (h *WelfareHandler) AdminStatus(c *gin.Context) {
	id, ok := welfareID(c)
	if !ok {
		return
	}
	var req struct {
		Status string `json:"status"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid status")
		return
	}
	result, err := h.service.SetBatchStatus(c.Request.Context(), id, req.Status)
	if err != nil {
		welfareError(c, err)
		return
	}
	response.Success(c, result)
}
func (h *WelfareHandler) AdminCodes(c *gin.Context) {
	id, ok := welfareID(c)
	if !ok {
		return
	}
	page, size := welfarePagination(c)
	result, err := h.service.ListCodes(c.Request.Context(), id, page, size, c.Query("unused_only") == "true")
	if err != nil {
		welfareError(c, err)
		return
	}
	response.Success(c, result)
}
func (h *WelfareHandler) AdminClaims(c *gin.Context) {
	id, ok := welfareID(c)
	if !ok {
		return
	}
	page, size := welfarePagination(c)
	result, err := h.service.ListClaims(c.Request.Context(), id, page, size)
	if err != nil {
		welfareError(c, err)
		return
	}
	response.Success(c, result)
}
func (h *WelfareHandler) AdminExport(c *gin.Context) {
	id, ok := welfareID(c)
	if !ok {
		return
	}
	codes, err := h.service.ExportCodes(c.Request.Context(), id)
	if err != nil {
		welfareError(c, err)
		return
	}
	// Intentionally only unused codes: never leak recipients or internal notes
	// into content intended to be copied into a customer group.
	lines := make([]string, 0, len(codes))
	for _, code := range codes {
		lines = append(lines, code.Code)
	}
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=welfare-batch-%d.txt", id))
	c.Data(http.StatusOK, "text/plain; charset=utf-8", []byte(strings.Join(lines, "\n")))
}
