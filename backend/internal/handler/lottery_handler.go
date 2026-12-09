package handler

import (
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type LotteryHandler struct {
	service     *service.LotteryService
	authService *service.AuthService
}

func NewLotteryHandler(lotteryService *service.LotteryService, authService *service.AuthService) *LotteryHandler {
	return &LotteryHandler{service: lotteryService, authService: authService}
}

type lotteryJoinRequest struct {
	TurnstileToken        string `json:"turnstile_token"`
	TencentCaptchaTicket  string `json:"tencent_captcha_ticket"`
	TencentCaptchaRandstr string `json:"tencent_captcha_randstr"`
}

type lotteryReadRequest struct {
	RoundID         int64 `json:"round_id" binding:"gte=0"`
	ThroughWinnerID int64 `json:"through_winner_id" binding:"gte=0"`
}

type lotteryProgressRequest struct {
	ParticipantCount int `json:"participant_count"`
}

type lotteryPrizeCountRequest struct {
	PrizeCount int `json:"prize_count"`
}

type lotteryStatusRequest struct {
	Status string `json:"status"`
}

func (h *LotteryHandler) AdminAwardGoodStudents(c *gin.Context) {
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		response.Unauthorized(c, "User not authenticated")
		return
	}
	var req struct {
		RequestID string  `json:"request_id" binding:"required"`
		UserIDs   []int64 `json:"user_ids" binding:"required,min=1,max=100,dive,gt=0"`
		Amount    float64 `json:"amount" binding:"required,gt=0,lte=1000000"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid reward request")
		return
	}
	result, err := h.service.AwardGoodStudents(c.Request.Context(), subject.UserID, req.RequestID, req.UserIDs, req.Amount)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, result)
}

func (h *LotteryHandler) Current(c *gin.Context) {
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		response.Unauthorized(c, "User not authenticated")
		return
	}
	current, err := h.service.GetCurrent(c.Request.Context(), subject.UserID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, current)
}

func (h *LotteryHandler) MarkRead(c *gin.Context) {
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		response.Unauthorized(c, "User not authenticated")
		return
	}
	var req lotteryReadRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request body")
		return
	}
	if err := h.service.MarkRead(c.Request.Context(), subject.UserID, req.RoundID, req.ThroughWinnerID); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"success": true})
}

// Announcement serves the unauthenticated, redacted payload used by the QQ
// bot. It intentionally has no user-specific eligibility or participation data.
func (h *LotteryHandler) Announcement(c *gin.Context) {
	announcement, err := h.service.GetAnnouncement(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, announcement)
}

func (h *LotteryHandler) Join(c *gin.Context) {
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		response.Unauthorized(c, "User not authenticated")
		return
	}
	var req lotteryJoinRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request body")
		return
	}
	proof := captchaProof(req.TurnstileToken, req.TencentCaptchaTicket, req.TencentCaptchaRandstr)
	if err := h.authService.VerifyCaptcha(c.Request.Context(), proof, ip.GetClientIP(c)); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	result, err := h.service.Join(c.Request.Context(), subject.UserID, ip.GetClientIP(c))
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, result)
}

func (h *LotteryHandler) AdminUpdateProgress(c *gin.Context) {
	roundID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || roundID <= 0 {
		response.BadRequest(c, "Invalid round ID")
		return
	}
	var req lotteryProgressRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request body")
		return
	}
	round, err := h.service.UpdateProgress(c.Request.Context(), roundID, req.ParticipantCount)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, round)
}

func (h *LotteryHandler) Rounds(c *gin.Context) {
	page, pageSize := lotteryPagination(c)
	result, err := h.service.ListPublicRounds(c.Request.Context(), page, pageSize)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, result)
}

func (h *LotteryHandler) AdminUpdatePrizeCount(c *gin.Context) {
	roundID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || roundID <= 0 {
		response.BadRequest(c, "Invalid round ID")
		return
	}
	var req lotteryPrizeCountRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request body")
		return
	}
	round, err := h.service.UpdatePrizeCount(c.Request.Context(), roundID, req.PrizeCount)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, round)
}

func (h *LotteryHandler) AdminUpdateRoundStatus(c *gin.Context) {
	roundID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || roundID <= 0 {
		response.BadRequest(c, "Invalid round ID")
		return
	}
	var req lotteryStatusRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request body")
		return
	}
	round, err := h.service.UpdateRoundStatus(c.Request.Context(), roundID, req.Status)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, round)
}

func (h *LotteryHandler) AdminConfig(c *gin.Context) {
	cfg, err := h.service.GetConfig(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, cfg)
}

func (h *LotteryHandler) AdminUpdateConfig(c *gin.Context) {
	var cfg service.LotteryConfig
	if err := c.ShouldBindJSON(&cfg); err != nil {
		response.BadRequest(c, "Invalid request body")
		return
	}
	updated, err := h.service.UpdateConfig(c.Request.Context(), cfg)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, updated)
}

func (h *LotteryHandler) AdminStartRound(c *gin.Context) {
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		response.Unauthorized(c, "Admin not authenticated")
		return
	}
	round, err := h.service.StartRound(c.Request.Context(), subject.UserID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, round)
}

func (h *LotteryHandler) AdminDraw(c *gin.Context) {
	roundID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || roundID <= 0 {
		response.BadRequest(c, "Invalid round ID")
		return
	}
	result, err := h.service.DrawRound(c.Request.Context(), roundID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, result)
}

func (h *LotteryHandler) AdminRounds(c *gin.Context) {
	page, pageSize := lotteryPagination(c)
	result, err := h.service.ListRounds(c.Request.Context(), page, pageSize)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, result)
}

func (h *LotteryHandler) AdminParticipants(c *gin.Context) {
	roundID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || roundID <= 0 {
		response.BadRequest(c, "Invalid round ID")
		return
	}
	page, pageSize := lotteryPagination(c)
	result, err := h.service.ListParticipants(c.Request.Context(), roundID, page, pageSize)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, result)
}

func lotteryPagination(c *gin.Context) (int, int) {
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("page_size", "8"))
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 8
	}
	if pageSize > 100 {
		pageSize = 100
	}
	return page, pageSize
}
