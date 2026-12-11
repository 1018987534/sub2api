package releasecontrol

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
)

func TestPreparedCandidateDoesNotStartJobsAndSurvivesRestart(t *testing.T) {
	old := Default
	defer func() { Default = old }()
	dir := t.TempDir()
	t.Setenv("SUB2API_RELEASE_MODE", "candidate")
	t.Setenv("SUB2API_RELEASE_SOCKET", dir+"/control.sock")
	t.Setenv("SUB2API_RELEASE_ACTIVE_FILE", dir+"/active")
	t.Setenv("SUB2API_RELEASE_REVISION", "0123456789012345678901234567890123456789")
	if err := ConfigureFromEnv(); err != nil {
		t.Fatal(err)
	}
	starts := 0
	Start("fixture", func() { starts++ })
	if err := Default.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	if starts != 0 || !Candidate() {
		t.Fatal("prepare promoted candidate")
	}
	if err := Default.Promote(context.Background()); err != nil {
		t.Fatal(err)
	}
	if starts != 1 {
		t.Fatal(starts)
	}
	if err := ConfigureFromEnv(); err != nil {
		t.Fatal(err)
	}
	if Candidate() || !Overlap() {
		t.Fatal("restart lost active state or erased overlap protection")
	}
	Start("restart", func() { starts++ })
	if starts != 2 {
		t.Fatal(starts)
	}
}

func TestCandidateDefersAllJobsAndPromotesOnce(t *testing.T) {
	r := New(true)
	var starts atomic.Int64
	var migration atomic.Int64
	for i := 0; i < 32; i++ {
		r.Start("fixture", func() {
			if migration.Load() != 1 {
				t.Error("job started before migration")
			}
			starts.Add(1)
		})
	}
	if starts.Load() != 0 {
		t.Fatal("candidate started jobs")
	}
	r.before = append(r.before, func(context.Context) error { migration.Add(1); return nil })
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := r.Promote(context.Background()); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if starts.Load() != 32 || migration.Load() != 1 || r.Passive() {
		t.Fatalf("starts=%d migrations=%d passive=%t", starts.Load(), migration.Load(), r.Passive())
	}
}
func TestCandidateMigrationFailureKeepsPassiveAndRetryable(t *testing.T) {
	r := New(true)
	started := false
	r.Start("fixture", func() { started = true })
	failure := true
	r.before = append(r.before, func(context.Context) error {
		if failure {
			return errors.New("migration denied")
		}
		return nil
	})
	if r.Promote(context.Background()) == nil || started || !r.Passive() {
		t.Fatal("failed candidate acquired jobs")
	}
	failure = false
	if err := r.Promote(context.Background()); err != nil || !started || r.Passive() {
		t.Fatalf("retry: %v", err)
	}
}
func TestExistingDefaultStartsImmediately(t *testing.T) {
	r := New(false)
	n := 0
	r.Start("fixture", func() { n++ })
	if n != 1 {
		t.Fatal(n)
	}
}
func TestReleaseEnvironmentFailsClosed(t *testing.T) {
	old := Default
	defer func() { Default = old }()
	t.Setenv("SUB2API_RELEASE_MODE", "invalid")
	if ConfigureFromEnv() == nil {
		t.Fatal("invalid mode accepted")
	}
	t.Setenv("SUB2API_RELEASE_MODE", "candidate")
	t.Setenv("SUB2API_RELEASE_SOCKET", "")
	if ConfigureFromEnv() == nil {
		t.Fatal("uncontrollable candidate accepted")
	}
	t.Setenv("SUB2API_RELEASE_SOCKET", "/private/control.sock")
	t.Setenv("SUB2API_RELEASE_ACTIVE_FILE", t.TempDir()+"/active")
	t.Setenv("SUB2API_RELEASE_REVISION", "0123456789012345678901234567890123456789")
	if err := ConfigureFromEnv(); err != nil || !Candidate() {
		t.Fatal(err)
	}
}
