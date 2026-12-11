package service

import (
	"context"
	"fmt"
	"testing"
)

type releaseSlotFixture struct {
	ConcurrencyCache
	cleanupCalls int
}

func (c *releaseSlotFixture) CleanupStaleProcessSlots(context.Context, string) error {
	c.cleanupCalls++
	return nil
}
func TestReleaseOverlapMustKeepOldProcessSlots(t *testing.T) {
	t.Setenv("SUB2API_RELEASE_MODE", "candidate")
	cache := &releaseSlotFixture{}
	_ = ProvideConcurrencyService(cache, nil, nil)
	fmt.Printf("RELEASE_OVERLAP startup_destructive_cleanup_calls=%d\n", cache.cleanupCalls)
	if cache.cleanupCalls != 0 {
		t.Fatalf("candidate erased old process leases: %d", cache.cleanupCalls)
	}
}
func TestReleaseNonOverlapKeepsExistingStartupContract(t *testing.T) {
	t.Setenv("SUB2API_RELEASE_MODE", "")
	cache := &releaseSlotFixture{}
	_ = ProvideConcurrencyService(cache, nil, nil)
	if cache.cleanupCalls != 1 {
		t.Fatal(cache.cleanupCalls)
	}
}
