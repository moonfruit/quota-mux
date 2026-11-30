package service

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/http/httptest"
	"quota-mux/internal/config"
	"quota-mux/internal/quota"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type collectorFunc func(context.Context, config.Source) (quota.Reading, error)

func (f collectorFunc) Collect(ctx context.Context, s config.Source) (quota.Reading, error) {
	return f(ctx, s)
}
func cfg() config.Config {
	return config.Config{APIToken: "local-secret", RefreshInterval: 10 * time.Millisecond, ActiveRefreshInterval: time.Hour, IdleRefreshInterval: 2 * time.Hour, ActivityWindow: time.Hour, Timeout: time.Second, MaxStale: time.Minute, Sources: []config.Source{{ID: "a", Label: "A", Type: "minimax", Enabled: true, APIKey: "account-secret"}, {ID: "b", Label: "B", Type: "glm", Enabled: true}}}
}
func sample(p float64) quota.Reading {
	return quota.Reading{Windows: []quota.Window{{ID: "w", Kind: "session", Label: "5h", UsedPercent: p, ResetsAt: "2026-12-01T00:00:00Z"}}, Boosts: map[string]float64{"w": 2000}}
}
func TestSnapshotLifecycleIsolationAndNoMutation(t *testing.T) {
	s := New(cfg(), nil)
	now := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	r, st := s.Snapshot(now)
	if len(r.Accounts) != 2 || len(r.Accounts[0].Windows) != 0 || st[0].State != "pending" {
		t.Fatalf("%+v %+v", r, st)
	}
	s.record(0, now, sample(25), nil)
	s.record(1, now, sample(75), nil)
	r, st = s.Snapshot(now)
	if r.Accounts[0].Windows[0].UsedPercent != 25 || r.Accounts[1].Windows[0].UsedPercent != 75 || st[0].State != "ok" {
		t.Fatal("mixed accounts")
	}
	r.Accounts[0].Windows[0].UsedPercent = 99
	st[0].Boosts["w"] = 99
	r, st = s.Snapshot(now)
	if r.Accounts[0].Windows[0].UsedPercent != 25 || st[0].Boosts["w"] != 2000 {
		t.Fatal("mutable snapshot")
	}
	s.record(0, now.Add(10*time.Second), quota.Reading{}, errors.New("account-secret"))
	r, st = s.Snapshot(now.Add(20 * time.Second))
	if st[0].State != "stale" || st[1].State != "ok" || r.Accounts[0].Windows[0].ResetsAt != "2026-12-01T00:00:00Z" || r.Accounts[0].Label == "A" {
		t.Fatal("lost stale state")
	}
	b, _ := json.Marshal(st)
	if strings.Contains(string(b), "account-secret") {
		t.Fatal("error leaked")
	}
	r, st = s.Snapshot(now.Add(61 * time.Second))
	if st[0].State != "error" || len(r.Accounts[0].Windows) != 0 {
		t.Fatal("expired result shown as current")
	}
	s.record(0, now.Add(62*time.Second), sample(5), nil)
	r, st = s.Snapshot(now.Add(63 * time.Second))
	if st[0].State != "ok" || r.Accounts[0].Label != "A" || r.Accounts[0].Windows[0].UsedPercent != 5 {
		t.Fatal("recovery failed")
	}
}
func TestHTTPContractAuthAndMethods(t *testing.T) {
	c := cfg()
	c.Sources[0].ProviderInstanceID = "claudeAgent_minimax"
	s := New(c, nil)
	s.record(0, time.Now(), sample(25), nil)
	for _, tc := range []struct {
		path, method, token string
		code                int
	}{{"/v1/usage", "GET", "", 401}, {"/v1/status", "GET", "wrong", 401}, {"/v1/usage", "GET", "local-secret", 200}, {"/v1/status", "GET", "local-secret", 200}, {"/healthz", "GET", "", 200}, {"/v1/usage", "POST", "local-secret", 405}, {"/v1/usage", "HEAD", "local-secret", 405}, {"/unknown", "GET", "local-secret", 404}} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		if tc.token != "" {
			req.Header.Set("Authorization", "Bearer "+tc.token)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		if w.Code != tc.code {
			t.Fatalf("%+v: %d %s", tc, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "secret") {
			t.Fatal("credential leaked")
		}
		if tc.path == "/v1/status" && w.Code == 200 {
			var body struct {
				Sources []map[string]any `json:"sources"`
			}
			if e := json.Unmarshal(w.Body.Bytes(), &body); e != nil {
				t.Fatal(e)
			}
			if _, present := body.Sources[0]["experimental"]; present {
				t.Fatal("non-experimental source included experimental field")
			}
			if body.Sources[1]["experimental"] != true {
				t.Fatal("glm source missing experimental flag")
			}
		}
		if tc.path == "/v1/usage" && w.Code == 200 {
			var body map[string]any
			if e := json.Unmarshal(w.Body.Bytes(), &body); e != nil {
				t.Fatal(e)
			}
			if body["version"] != float64(1) {
				t.Fatal(body)
			}
			accounts := body["accounts"].([]any)
			a := accounts[0].(map[string]any)
			if a["providerInstanceId"] != "claudeAgent_minimax" || a["id"] != "a" {
				t.Fatal(a)
			}
			if _, ok := accounts[1].(map[string]any)["windows"].([]any); !ok {
				t.Fatal("windows must be [], not null")
			}
			win := a["windows"].([]any)[0].(map[string]any)
			if win["usedPercent"] != float64(25) || win["kind"] != "session" || win["resetsAt"] != "2026-12-01T00:00:00Z" {
				t.Fatal(win)
			}
		}
	}
}

func TestHTTPProviderAssociationFromConfig(t *testing.T) {
	c, err := config.Parse([]byte(`{"sources":[{"id":"antigravity","type":"antigravity"},{"id":"account-2","type":"minimax","api_key":"test-key","provider_instance_id":"claudeAgent_minimax"},{"id":"standalone","type":"antigravity","provider_instance_id":""}]}`))
	if err != nil {
		t.Fatal(err)
	}
	w := request(t, New(c, nil), "/v1/usage", "")
	var response quota.Response
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &response) != nil {
		t.Fatal("invalid quota response")
	}
	for i, want := range []string{"antigravity", "claudeAgent_minimax", ""} {
		if response.Accounts[i].ProviderInstanceID != want {
			t.Fatalf("account %d provider = %q, want %q", i, response.Accounts[i].ProviderInstanceID, want)
		}
	}
}
func TestHTTPResponseLimitAndEmptyAccounts(t *testing.T) {
	c := cfg()
	c.Sources = nil
	s := New(c, nil)
	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/v1/usage", nil)
	req.Header.Set("Authorization", "Bearer local-secret")
	s.Handler().ServeHTTP(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"accounts":[]`) {
		t.Fatal(w.Body.String())
	}
	c = cfg()
	c.Sources[0].Label = strings.Repeat("x", 1<<20)
	s = New(c, nil)
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != 503 || w.Body.Len() > 1024 {
		t.Fatal("oversized JSON emitted")
	}
}

func startTestService(t *testing.T, s *Service) context.CancelFunc {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("shutdown did not cancel probe")
		}
	})
	return cancel
}
func request(t *testing.T, s *Service, path, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	return w
}
func awaitState(t *testing.T, s *Service, i int, state string) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		_, status := s.Snapshot(time.Now())
		if status[i].State == state {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("source %d never reached %s", i, state)
}
func ageAttempt(s *Service, i int) {
	// Simulate elapsed cooldown without making the suite wait for wall-clock TTLs.
	s.mu.Lock()
	s.entries[i].attempt = time.Now().Add(-max(s.cfg.RefreshInterval, s.cfg.ActiveRefreshInterval) - time.Second)
	s.mu.Unlock()
}
func TestStartupAndIdlePollingWithoutUsageRequests(t *testing.T) {
	c := cfg()
	c.Sources = c.Sources[:1]
	c.RefreshInterval = 10 * time.Millisecond
	c.ActiveRefreshInterval = 20 * time.Millisecond
	c.IdleRefreshInterval = 40 * time.Millisecond
	calls := make(chan time.Time, 16)
	s := New(c, collectorFunc(func(context.Context, config.Source) (quota.Reading, error) {
		calls <- time.Now()
		return sample(25), nil
	}))
	startTestService(t, s)
	previous := awaitCall(t, calls)
	request(t, s, "/healthz", "")
	request(t, s, "/v1/status", "local-secret")
	for range 2 {
		now := awaitCall(t, calls)
		if now.Sub(previous) < c.IdleRefreshInterval {
			t.Fatal("idle polling used active cadence")
		}
		previous = now
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.activeUntil.IsZero() {
		t.Fatal("diagnostics activated fast polling")
	}
}

func awaitCall(t *testing.T, calls <-chan time.Time) time.Time {
	t.Helper()
	select {
	case now := <-calls:
		return now
	case <-time.After(time.Second):
		t.Fatal("scheduled probe did not run")
		return time.Time{}
	}
}

func TestUsageRequestsActivatePollingAndCoalesce(t *testing.T) {
	c := cfg()
	c.Sources = c.Sources[:1]
	c.APIToken = ""
	c.RefreshInterval = 20 * time.Millisecond
	c.ActiveRefreshInterval = 40 * time.Millisecond
	c.ActivityWindow = time.Hour
	calls := make(chan time.Time, 32)
	s := New(c, collectorFunc(func(context.Context, config.Source) (quota.Reading, error) {
		calls <- time.Now()
		return sample(25), nil
	}))
	startTestService(t, s)
	previous := awaitCall(t, calls)
	awaitState(t, s, 0, "ok")
	var wg sync.WaitGroup
	for range 30 {
		wg.Go(func() {
			if request(t, s, "/v1/usage", "").Code != 200 {
				t.Error("local request rejected")
			}
		})
	}
	wg.Wait()
	// No further HTTP reads: active polling must sustain itself.
	for range 3 {
		now := awaitCall(t, calls)
		if now.Sub(previous) < c.ActiveRefreshInterval {
			t.Fatal("requests bypassed polling interval")
		}
		previous = now
	}
}

func TestPendingResetTimerFiresWithoutAnotherRequest(t *testing.T) {
	c := cfg()
	c.Sources = c.Sources[:1]
	c.RefreshInterval = 40 * time.Millisecond
	calls := make(chan time.Time, 4)
	s := New(c, collectorFunc(func(context.Context, config.Source) (quota.Reading, error) {
		calls <- time.Now()
		return sample(25), nil
	}))
	// The previous probe straddled the reset; its cooldown has just begun.
	now := time.Now()
	s.entries[0].attempt = now
	s.entries[0].started = now.Add(-2 * time.Second)
	s.entries[0].reading.Windows = []quota.Window{{ResetsAt: now.Add(-time.Second).Format(time.RFC3339Nano)}}
	startTestService(t, s)
	fired := awaitCall(t, calls)
	if fired.Sub(now) < c.RefreshInterval {
		t.Fatal("boundary probe ignored cooldown")
	}
}

func TestIndependentInflightRefreshAndCancellation(t *testing.T) {
	c := cfg()
	c.RefreshInterval = time.Hour
	slowStarted := make(chan struct{})
	var slowCalls, fastCalls atomic.Int32
	s := New(c, collectorFunc(func(ctx context.Context, src config.Source) (quota.Reading, error) {
		if src.ID == "a" {
			if slowCalls.Add(1) == 1 {
				close(slowStarted)
			}
			<-ctx.Done()
			return quota.Reading{}, ctx.Err()
		}
		fastCalls.Add(1)
		return sample(50), nil
	}))
	cancel := startTestService(t, s)
	before := time.Now()
	request(t, s, "/v1/usage", "local-secret")
	if time.Since(before) > 100*time.Millisecond {
		t.Fatal("HTTP waited on slow probe")
	}
	select {
	case <-slowStarted:
	case <-time.After(time.Second):
		t.Fatal("startup did not start probe")
	}
	awaitState(t, s, 1, "ok")
	ageAttempt(s, 0)
	ageAttempt(s, 1)
	for range 30 {
		request(t, s, "/v1/usage", "local-secret")
	}
	deadline := time.Now().Add(time.Second)
	for fastCalls.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if fastCalls.Load() != 2 || slowCalls.Load() != 1 {
		t.Fatal("slow account blocked fast account or duplicated inflight work")
	}
	cancel()
}
func TestFailedRequestRespectsCooldown(t *testing.T) {
	c := cfg()
	c.Sources = c.Sources[:1]
	c.RefreshInterval = time.Hour
	var calls atomic.Int32
	s := New(c, collectorFunc(func(context.Context, config.Source) (quota.Reading, error) {
		calls.Add(1)
		return quota.Reading{}, errors.New("secret")
	}))
	startTestService(t, s)
	request(t, s, "/v1/usage", "local-secret")
	awaitState(t, s, 0, "error")
	for range 20 {
		request(t, s, "/v1/usage", "local-secret")
	}
	time.Sleep(20 * time.Millisecond)
	if calls.Load() != 1 {
		t.Fatal("failure caused a retry storm")
	}
	ageAttempt(s, 0)
	request(t, s, "/v1/usage", "local-secret")
	deadline := time.Now().Add(time.Second)
	for calls.Load() != 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if calls.Load() != 2 {
		t.Fatal("failed source never retried on demand")
	}
}
func TestUnauthorizedAndInvalidMethodCannotActivatePolling(t *testing.T) {
	s := New(cfg(), nil)
	request(t, s, "/v1/usage", "")
	request(t, s, "/healthz", "")
	request(t, s, "/v1/status", "local-secret")
	r := httptest.NewRequest(http.MethodPost, "/v1/usage", nil)
	r.Header.Set("Authorization", "Bearer local-secret")
	s.Handler().ServeHTTP(httptest.NewRecorder(), r)
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.activeUntil.IsZero() {
		t.Fatal("non-usage read activated polling")
	}
}
func TestWorkerTimeoutIsObservable(t *testing.T) {
	c := cfg()
	c.Sources = c.Sources[:1]
	c.Timeout = 10 * time.Millisecond
	c.RefreshInterval = time.Hour
	s := New(c, collectorFunc(func(ctx context.Context, _ config.Source) (quota.Reading, error) {
		<-ctx.Done()
		return quota.Reading{}, ctx.Err()
	}))
	startTestService(t, s)
	request(t, s, "/v1/usage", "local-secret")
	awaitState(t, s, 0, "error")
	_, st := s.Snapshot(time.Now())
	if st[0].Error != "timeout" {
		t.Fatal(st)
	}
}
