package intelligence

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestIntelligenceConcurrentChecksHaveIndependentSessions(t *testing.T) {
	var mu sync.Mutex
	var sessions []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sessions = append(sessions, r.Header.Get("session-id"))
		mu.Unlock()
		_, _ = fmt.Fprint(w, "{\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"21\"}]}]}")
	}))
	defer server.Close()
	probe := &HTTPProbe{LoadDubias: fixtureDubiasLoader, Endpoint: server.URL, Resolve: func(context.Context, Config) (string, error) { return "fixture-key", nil }}
	const count = 16
	records := make(chan Record, count)
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := DefaultConfig(123)
			c.Model = "real-model"
			records <- probe.Run(context.Background(), c)
		}()
	}
	wg.Wait()
	close(records)
	for record := range records {
		require.Equal(t, "normal", record.Status)
	}
	require.Len(t, sessions, count*3)
	seen := make(map[string]bool, count)
	for _, session := range sessions {
		_, err := uuid.Parse(session)
		require.NoError(t, err)
		require.False(t, seen[session], "independent checks must not share a retry identity")
		seen[session] = true
	}
}
