package handler

import (
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/gin-gonic/gin"
)

func (h *LotteryHandler) AdminRewardRecords(c *gin.Context) {
	if _, ok := middleware2.GetAuthSubjectFromContext(c); !ok {
		response.Unauthorized(c, "User not authenticated")
		return
	}
	page, pageSize := lotteryPagination(c)
	result, err := h.service.ListGoodStudentRewardRecords(c.Request.Context(), c.Query("status"), c.Query("search"), page, pageSize)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, result)
}

func (h *LotteryHandler) AdminRewardUsers(c *gin.Context) {
	if _, ok := middleware2.GetAuthSubjectFromContext(c); !ok {
		response.Unauthorized(c, "User not authenticated")
		return
	}
	start, startErr := time.Parse(time.RFC3339, c.Query("start_at"))
	end, endErr := time.Parse(time.RFC3339, c.Query("end_at"))
	if startErr != nil || endErr != nil {
		response.BadRequest(c, "Provide start_at and end_at as timestamps with a timezone")
		return
	}
	page, pageSize := lotteryPagination(c)
	result, err := h.service.ListGoodStudentRewardUsers(c.Request.Context(), start, end, c.Query("search"), page, pageSize)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, result)
}

func (h *LotteryHandler) ClaimReward(c *gin.Context) {
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		response.Unauthorized(c, "User not authenticated")
		return
	}
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.BadRequest(c, "Invalid reward ID")
		return
	}
	result, err := h.service.ClaimGoodStudentReward(c.Request.Context(), subject.UserID, id)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, result)
}
