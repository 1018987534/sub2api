package admin

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *AccountHandler) SetAccountCapabilityScoreSettings(settings *service.SettingService) {
	h.capabilityScoreSettings = settings
}

func capabilityScoreOwner(c *gin.Context) (int64, bool) {
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.Error(c, 401, "Authentication required")
		return 0, false
	}
	c.Header("Cache-Control", "no-store")
	return subject.UserID, true
}

func (h *AccountHandler) GetAccountCapabilityScores(c *gin.Context) {
	owner, ok := capabilityScoreOwner(c)
	if !ok {
		return
	}
	rows, err := h.capabilityScoreSettings.AccountCapabilityScoreSummaries(c.Request.Context(), owner)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"rubric": service.CapabilityScoreRubric, "average_method": "equal_weight_scored_days", "items": rows})
}

func (h *AccountHandler) GetAccountCapabilityScoreDay(c *gin.Context) {
	owner, ok := capabilityScoreOwner(c)
	if !ok {
		return
	}
	day, err := h.capabilityScoreSettings.GetCapabilityScoreDay(c.Request.Context(), owner, c.Param("date"))
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	c.Header("ETag", `"`+day.Revision+`"`)
	response.Success(c, day)
}

func (h *AccountHandler) UpdateAccountCapabilityScoreDay(c *gin.Context) {
	owner, ok := capabilityScoreOwner(c)
	if !ok {
		return
	}
	expected := c.GetHeader("If-Match")
	if expected == "" {
		response.Error(c, http.StatusPreconditionRequired, "Read the day first and send its ETag in If-Match")
		return
	}
	if len(expected) < 2 || !strings.HasPrefix(expected, `"`) || !strings.HasSuffix(expected, `"`) {
		response.BadRequest(c, "If-Match must be the exact quoted day revision")
		return
	}
	expected = strings.Trim(expected, `"`)
	if expected != "absent" && (len(expected) != 64 || strings.Trim(expected, "0123456789abcdef") != "") {
		response.BadRequest(c, "Invalid day revision")
		return
	}
	var day service.CapabilityScoreDay
	decoder := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 4<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&day); err != nil {
		response.BadRequest(c, "Invalid capability score document")
		return
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		response.BadRequest(c, "Only one score document is accepted")
		return
	}
	if day.Date != c.Param("date") {
		response.BadRequest(c, "Path and document dates differ")
		return
	}
	saved, err := h.capabilityScoreSettings.SaveCapabilityScoreDay(c.Request.Context(), owner, day, expected, h.accountUsageService)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	c.Header("ETag", `"`+saved.Revision+`"`)
	response.Success(c, saved)
}
