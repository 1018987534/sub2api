package handler

import (
	"context"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/intelligence"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type intelligenceManagementStore struct {
	intelligence.Store
	items   []intelligence.Config
	deleted []intelligence.ProbeKey
	version int
	err     error
}

func (s *intelligenceManagementStore) Configs(context.Context) ([]intelligence.Config, error) {
	return s.items, s.err
}
func (s *intelligenceManagementStore) DeleteModel(_ context.Context, key intelligence.ProbeKey, version int) error {
	s.deleted = append(s.deleted, key)
	s.version = version
	return s.err
}
func TestIntelligenceDeleteEveryModel(t *testing.T) {
	for _, id := range []int64{0, 17} {
		t.Run(strconv.FormatInt(id, 10), func(t *testing.T) {
			for _, conflict := range []bool{false, true} {
				s := &intelligenceManagementStore{}
				if conflict {
					s.err = intelligence.ErrConflict
				}
				h := &IntelligenceHandler{store: s}
				w := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(w)
				c.Request = httptest.NewRequest("DELETE", "/models/"+strconv.FormatInt(id, 10)+"?version=2", nil)
				c.Params = gin.Params{{Key: "groupID", Value: "123"}, {Key: "probeID", Value: strconv.FormatInt(id, 10)}}
				h.DeleteModel(c)
				want := 200
				if conflict {
					want = 409
				}
				require.Equal(t, want, w.Code)
				require.Equal(t, []intelligence.ProbeKey{{GroupID: 123, ProbeID: id}}, s.deleted)
				require.Equal(t, 2, s.version)
			}
		})
	}
	for _, id := range []string{"-1", "invalid"} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("DELETE", "/models/"+id+"?version=2", nil)
		c.Params = gin.Params{{Key: "groupID", Value: "123"}, {Key: "probeID", Value: id}}
		(&IntelligenceHandler{}).DeleteModel(c)
		require.Equal(t, 400, w.Code)
	}
}
func TestIntelligenceRecoveryUsesRemainingModel(t *testing.T) {
	c := intelligence.DefaultConfig(123)
	c.ProbeID = 17
	c.Enabled = true
	c.APIKeyID = 42
	disabled := c
	disabled.ProbeID = 0
	disabled.Enabled = false
	s := &intelligenceManagementStore{items: []intelligence.Config{disabled, c}}
	h := &IntelligenceHandler{store: s, groups: &intelligencePickerGroups{group: &service.Group{ID: 123, Platform: "openai", Status: "active"}}}
	selected, err := h.recoveryConfig(context.Background())
	require.NoError(t, err)
	require.Equal(t, c, selected)
	s.items = []intelligence.Config{c}
	selected, err = h.recoveryConfig(context.Background())
	require.NoError(t, err)
	require.Equal(t, c, selected)
	s.items = nil
	_, err = h.recoveryConfig(context.Background())
	require.ErrorIs(t, err, intelligence.ErrInvalid)
}
