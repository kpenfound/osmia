package retention_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/retention"
	"github.com/kpenfound/osmia/internal/kitchen/workspace"
)

type cleanupRoundTrip func(*http.Request) (*http.Response, error)

func (f cleanupRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCleanupCancellationClosesStreamingRequest(t *testing.T) {
	t.Parallel()
	received := make(chan struct{})
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request retention.CleanupRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		close(received)
		_, _ = io.Copy(io.Discard, r.Body)
	}))
	defer host.Close()
	transport := &http.Transport{Proxy: nil}
	defer transport.CloseIdleConnections()
	body := make(chan io.ReadCloser, 1)
	client := &http.Client{Transport: cleanupRoundTrip(func(r *http.Request) (*http.Response, error) {
		body <- r.Body
		return transport.RoundTrip(r)
	})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	local := &cleaner{inspection: workspace.Inspection{Fingerprint: "inspected-work"}}
	go func() {
		_, err := retention.RemoteCleanup(ctx, client, host.URL, "order", local)
		result <- err
	}()
	var requestBody io.ReadCloser
	select {
	case requestBody = <-body:
	case <-time.After(5 * time.Second):
		t.Fatal("cleanup request did not reach transport")
	}
	defer requestBody.Close()
	select {
	case <-received:
	case <-time.After(5 * time.Second):
		requestBody.Close()
		t.Fatal("cleanup inspection did not reach server")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) || local.removed {
			t.Fatalf("cancelled exchange authorized removal or hid cancellation: %v", err)
		}
	case <-time.After(5 * time.Second):
		requestBody.Close()
		<-result
		t.Fatal("cancelled cleanup kept its streaming request open")
	}
}
