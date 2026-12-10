package admin

import (
	"context"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"net/http"
	"testing"
)

type blacklistAdminService struct {
	service.AdminService
	input *service.UpdateUserInput
}

func (s *blacklistAdminService) UpdateUser(_ context.Context, id int64, input *service.UpdateUserInput) (*service.User, error) {
	s.input = input
	user := &service.User{ID: id}
	if input.BlockedAccountIDs != nil {
		user.BlockedAccountIDs = *input.BlockedAccountIDs
	}
	return user, nil
}
func TestAdminUserAccountBlacklistRequest(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload map[string]any
		want    *[]int64
	}{
		{name: "bind", payload: map[string]any{"blocked_account_ids": []int64{11, 22}}, want: func() *[]int64 { ids := []int64{11, 22}; return &ids }()},
		{name: "clear", payload: map[string]any{"blocked_account_ids": []int64{}}, want: func() *[]int64 { ids := []int64{}; return &ids }()},
		{name: "omit", payload: map[string]any{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			svc := &blacklistAdminService{}
			h := &UserHandler{adminService: svc}
			r := gin.New()
			r.PUT("/users/:id", h.Update)
			rec := doJSON(t, r, http.MethodPut, "/users/42", tc.payload)
			require.Equal(t, 200, rec.Code)
			require.NotNil(t, svc.input)
			require.Equal(t, tc.want, svc.input.BlockedAccountIDs)
		})
	}
}
