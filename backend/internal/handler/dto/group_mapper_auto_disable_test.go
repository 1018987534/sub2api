package dto

import (
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestGroupAutoDisableAdminVisibility(t *testing.T) {
	g := &service.Group{AutoDisableEnabled: true}
	require.True(t, GroupFromServiceAdmin(g).AutoDisableEnabled)
	public := marshalToMap(t, GroupFromService(g))
	require.NotContains(t, public, "auto_disable_enabled")
}
