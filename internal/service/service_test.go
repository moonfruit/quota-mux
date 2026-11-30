package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"quota-mux/internal/config"
	"quota-mux/internal/quota"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type collectorFunc func(context.Context, config.Source) (quota.Reading, error)

func (f collectorFunc) Collect(ctx context.Context, s config.Source) (quota.Reading, error) {
	return f(ctx, s)
}
func cfg() config.Config {
	return config.Config{APIToken: "local-secret", RefreshInterval: 10 * time.Millisecond, Timeout: time.Second, MaxStale: time.Minute, Sources: []config.Source{{ID: "a", Label: "A", Type: "minimax", Enabled: true, APIKey: "account-secret"}, {ID: "b", Label: "B", Type: "glm", Enabled: true}}}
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
	c.Sources[0].ProviderInstanceID = "claude:minimax"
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
			if a["providerInstanceId"] != "claude:minimax" || a["id"] != "a" {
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
func TestIndependentWorkersQuickReadsAndCancellation(t *testing.T) {
	slowStarted := make(chan struct{})
	var fastCalls atomic.Int32
	var active atomic.Int32
	c := cfg()
	c.RefreshInterval = time.Millisecond
	s := New(c, collectorFunc(func(ctx context.Context, src config.Source) (quota.Reading, error) {
		if src.ID == "a" {
			close(slowStarted)
			<-ctx.Done()
			return quota.Reading{}, ctx.Err()
		}
		if active.Add(1) != 1 {
			t.Error("overlapping collection")
		}
		defer active.Add(-1)
		fastCalls.Add(1)
		return sample(50), nil
	}))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	select {
	case <-slowStarted:
	case <-time.After(time.Second):
		t.Fatal("not started immediately")
	}
	deadline := time.Now().Add(time.Second)
	for fastCalls.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if fastCalls.Load() < 2 {
		t.Fatal("slow source blocked fast one")
	}
	before := time.Now()
	s.Snapshot(before)
	if time.Since(before) > 100*time.Millisecond {
		t.Fatal("snapshot blocked on probe")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("shutdown did not cancel probe")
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
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	deadline := time.Now().Add(time.Second)
	for {
		_, st := s.Snapshot(time.Now())
		if st[0].State == "error" {
			if st[0].Error != "timeout" {
				t.Fatal(st)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timeout missing")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
}

var _ = http.MethodGet
