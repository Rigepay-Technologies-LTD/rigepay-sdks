package rigepay

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

type vectorFile struct {
	Signature struct {
		Secret    string `json:"secret"`
		URL       string `json:"url"`
		Timestamp string `json:"timestamp"`
		RequestID string `json:"request_id"`
		Body      string `json:"body"`
		Signature string `json:"signature"`
	} `json:"signature"`
}

func loadVectors(t *testing.T) vectorFile {
	t.Helper()
	raw, err := os.ReadFile("../vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v vectorFile
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestSignMatchesTheServerSignerVector(t *testing.T) {
	v := loadVectors(t).Signature
	if got := Sign(v.Secret, "POST", v.URL, v.Timestamp, v.RequestID, []byte(v.Body)); got != v.Signature {
		t.Fatalf("got %s want %s", got, v.Signature)
	}
}

func TestVerifyWebhook(t *testing.T) {
	v := loadVectors(t).Signature
	h := http.Header{}
	h.Set("X-RigePay-Timestamp", v.Timestamp)
	h.Set("X-RigePay-Request-ID", v.RequestID)
	h.Set("X-RigePay-Signature", v.Signature)
	now := time.Unix(1769424764+10, 0)
	if !VerifyWebhook(v.Secret, v.URL, h, []byte(v.Body), 5*time.Minute, now) {
		t.Fatal("the pinned delivery must verify")
	}
	if VerifyWebhook(v.Secret, v.URL, h, []byte(v.Body+" "), 5*time.Minute, now) {
		t.Fatal("a changed body must not verify")
	}
	if VerifyWebhook(v.Secret, "https://yourapp.example.com/webhooks/rigepay", h, []byte(v.Body), 5*time.Minute, now) {
		t.Fatal("the URL is part of the signed message")
	}
	if VerifyWebhook(v.Secret, v.URL, h, []byte(v.Body), 5*time.Minute, time.Unix(1769424764+301, 0)) {
		t.Fatal("an old timestamp must not verify")
	}
}

func TestRetryReusesTheIdempotencyKey(t *testing.T) {
	var calls int32
	var keys []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		keys = append(keys, r.Header.Get("X-Idempotency-Key"))
		if atomic.AddInt32(&calls, 1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"id": "e1"}})
	}))
	defer srv.Close()
	c := New("t")
	c.BaseURL = srv.URL
	out, err := c.Escrows.Create(context.Background(), map[string]any{"reference": "r"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if out["id"] != "e1" || len(keys) != 2 || keys[0] == "" || keys[0] != keys[1] {
		t.Fatalf("out=%v keys=%v", out, keys)
	}
}

func TestErrorsCarryTheCodeAndAreNotRetried(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"status":"error","code":"dispute_active","message":"frozen"}`))
	}))
	defer srv.Close()
	c := New("t")
	c.BaseURL = srv.URL
	_, err := c.Escrows.Release(context.Background(), "e1", SettleOptions{MilestoneID: "m1"})
	apiErr, ok := err.(*Error)
	if !ok || apiErr.Code != "dispute_active" || apiErr.Status != 409 {
		t.Fatalf("unexpected error %v", err)
	}
	if calls != 1 {
		t.Fatalf("a 409 must not be retried, got %d calls", calls)
	}
}

func unconfirmedServer(status int, body string, calls *int32) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(calls, 1)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
}

func TestPaymentStatusUnconfirmedIsNeverRetried(t *testing.T) {
	var calls int32
	srv := unconfirmedServer(502, `{"status":"error","code":"PAYMENT_STATUS_UNCONFIRMED","message":"We could not confirm this payment yet. Please check its status before trying again."}`, &calls)
	defer srv.Close()
	c := New("t")
	c.BaseURL = srv.URL
	_, err := c.Escrows.Create(context.Background(), map[string]any{"reference": "r"}, "")
	apiErr, ok := err.(*Error)
	if !ok || apiErr.Status != 502 || apiErr.Code != CodePaymentStatusUnconfirmed || !apiErr.IsPaymentStatusUnconfirmed() || apiErr.Message == "" {
		t.Fatalf("unexpected error %v", err)
	}
	if calls != 1 {
		t.Fatalf("expected exactly 1 request, got %d", calls)
	}
}

func TestPlain502And503AndProviderUnavailableStillRetry(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
	}{
		"502 without the code":     {502, `{"status":"error","code":"bad_gateway"}`},
		"503 PROVIDER_UNAVAILABLE": {503, `{"status":"error","code":"PROVIDER_UNAVAILABLE"}`},
	} {
		var calls int32
		srv := unconfirmedServer(tc.status, tc.body, &calls)
		c := New("t")
		c.BaseURL = srv.URL
		c.MaxRetries = 1
		_, err := c.Escrows.Create(context.Background(), map[string]any{"reference": "r"}, "")
		srv.Close()
		if err == nil || calls != 2 {
			t.Fatalf("%s: expected 2 requests and an error, got %d, %v", name, calls, err)
		}
	}
}

// truncatedServer promises more bytes than it sends, so reading the body fails mid-way.
func truncatedServer(status int, partial string, calls *int32) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(calls, 1)
		w.Header().Set("Content-Length", "500")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(partial))
	}))
}

func TestUnreadable502FailsClosedAndUnreadable503StillRetries(t *testing.T) {
	cases := map[string]func(*int32) *httptest.Server{
		"truncated 502": func(c *int32) *httptest.Server { return truncatedServer(502, `{"code":"PAYMENT_STA`, c) },
		"non-JSON 502":  func(c *int32) *httptest.Server { return unconfirmedServer(502, `<html>bad gateway</html>`, c) },
		"empty 502":     func(c *int32) *httptest.Server { return unconfirmedServer(502, ``, c) },
	}
	for name, mk := range cases {
		var calls int32
		srv := mk(&calls)
		c := New("t")
		c.BaseURL = srv.URL
		c.MaxRetries = 3
		_, err := c.Escrows.Create(context.Background(), map[string]any{"reference": "r"}, "")
		srv.Close()
		apiErr, ok := err.(*Error)
		if !ok || apiErr.Status != 502 || !apiErr.BodyUnreadable || apiErr.Message == "" || calls != 1 {
			t.Fatalf("%s: want one request and an unreadable-body error, got %d calls, %v", name, calls, err)
		}
	}
	var calls int32
	srv := truncatedServer(503, `{"code":"PROV`, &calls)
	defer srv.Close()
	c := New("t")
	c.BaseURL = srv.URL
	c.MaxRetries = 1
	_, err := c.Escrows.Create(context.Background(), map[string]any{"reference": "r"}, "")
	if err == nil || calls != 2 {
		t.Fatalf("a 503 with an unreadable body must still retry, got %d calls, %v", calls, err)
	}
}

func TestGetKeepsRetryingAnUnreadable502ButNotTheUnconfirmedCode(t *testing.T) {
	for name, mk := range map[string]func(*int32) *httptest.Server{
		"truncated": func(c *int32) *httptest.Server { return truncatedServer(502, `{"code":"PAYMENT_STA`, c) },
		"html":      func(c *int32) *httptest.Server { return unconfirmedServer(502, `<html>bad gateway</html>`, c) },
	} {
		var calls int32
		srv := mk(&calls)
		c := New("t")
		c.BaseURL = srv.URL
		c.MaxRetries = 1
		_, err := c.Escrows.Get(context.Background(), "e1")
		srv.Close()
		if err == nil || calls != 2 {
			t.Fatalf("GET with %s 502 must retry: %d calls, %v", name, calls, err)
		}
	}
	var calls int32
	srv := unconfirmedServer(502, `{"code":"PAYMENT_STATUS_UNCONFIRMED","message":"m"}`, &calls)
	defer srv.Close()
	c := New("t")
	c.BaseURL = srv.URL
	c.MaxRetries = 3
	_, err := c.Escrows.Get(context.Background(), "e1")
	if apiErr, ok := err.(*Error); !ok || !apiErr.IsPaymentStatusUnconfirmed() || calls != 1 {
		t.Fatalf("GET with the unconfirmed code must not retry: %d calls, %v", calls, err)
	}
}
