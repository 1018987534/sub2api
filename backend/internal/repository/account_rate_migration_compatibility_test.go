package repository

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
)

func TestAccountRateMigrationChecksumCompatibility(t *testing.T) {
	const name = "258_account_image_cost_pricing.sql"
	const historical = "0f7bdbd7f3463393246abf41a6df59b7d532e9357eec8de4b72d3dad1b60238f"
	data, err := migrations.FS.ReadFile(name)
	require.NoError(t, err)
	sum := sha256.Sum256([]byte(strings.TrimSpace(string(data))))
	current := hex.EncodeToString(sum[:])
	require.True(t, isMigrationChecksumCompatible(name, historical, current))
	require.False(t, isMigrationChecksumCompatible(name, strings.Repeat("0", 64), current))
	require.False(t, isMigrationChecksumCompatible(name, historical, strings.Repeat("0", 64)))
	require.False(t, isMigrationChecksumCompatible("259_manual_upstream_suppliers.sql", historical, current))
}
