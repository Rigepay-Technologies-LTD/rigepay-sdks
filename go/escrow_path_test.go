package rigepay

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEscrowIDsCannotChangeThePathOrAddAQuery(t *testing.T) {
	var raw []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw = append(raw, r.RequestURI)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{}})
	}))
	defer srv.Close()
	c := New("t")
	c.BaseURL = srv.URL
	ctx := context.Background()
	hostile := "e1/../../admin?x=1#frag"

	_, _ = c.Escrows.Get(ctx, hostile)
	_, _ = c.Escrows.Fund(ctx, hostile, "")
	_, _ = c.Escrows.Release(ctx, hostile, SettleOptions{})
	_, _ = c.Escrows.Refund(ctx, hostile, SettleOptions{})
	_, _ = c.Escrows.Cancel(ctx, hostile, "")
	_, _ = c.Escrows.OpenDispute(ctx, hostile, "reason", "")
	_, _ = c.Escrows.Concede(ctx, hostile, hostile, "")

	if len(raw) != 7 {
		t.Fatalf("expected 7 requests, got %d: %v", len(raw), raw)
	}
	for _, uri := range raw {
		if strings.Contains(uri, "?") {
			t.Errorf("the id leaked into the query string: %s", uri)
		}
		if strings.Contains(uri, "/../") || strings.Contains(uri, "/admin") {
			t.Errorf("the id escaped its path segment: %s", uri)
		}
		if !strings.Contains(uri, "/escrows/") {
			t.Errorf("request left the escrows resource: %s", uri)
		}
	}
}

func TestOrdinaryEscrowIDsAreUnchanged(t *testing.T) {
	var raw []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw = append(raw, r.URL.Path)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{}})
	}))
	defer srv.Close()
	c := New("t")
	c.BaseURL = srv.URL
	_, _ = c.Escrows.Get(context.Background(), "esc_123")
	_, _ = c.Escrows.Concede(context.Background(), "esc_123", "dsp_9", "")
	if len(raw) != 2 || !strings.HasSuffix(raw[0], "/escrows/esc_123") || !strings.HasSuffix(raw[1], "/escrows/esc_123/disputes/dsp_9/concede") {
		t.Fatalf("paths changed for ordinary ids: %v", raw)
	}
}
