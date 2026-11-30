package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"quota-mux/internal/collect"
	"quota-mux/internal/config"
	"quota-mux/internal/quota"
	"testing"
	"time"
)

func TestMiniMaxZeroCountdownDoesNotForceMinimumInterval(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"base_resp":{"status_code":0},"model_remains":[{"model_name":"general","current_interval_remaining_percent":75,"current_weekly_remaining_percent":40,"remains_time":0,"weekly_remains_time":0}]}`))
	}))
	defer upstream.Close()
	c := schedulingConfig()
	c.Sources = c.Sources[:1]
	c.Sources[0].Endpoint = upstream.URL
	s := New(c, collect.New())
	for range 2 {
		s.entries[0].started = time.Now().UTC()
		r, err := s.collector.Collect(context.Background(), c.Sources[0])
		if err != nil {
			t.Fatal(err)
		}
		completed := time.Now().UTC()
		s.record(0, completed, r, nil)
		due := nextProbe(s.entries[0], c, time.Time{}, completed)
		if !due.Equal(completed.Add(c.IdleRefreshInterval)) {
			t.Fatalf("expired upstream countdown shortened idle interval to %s", due.Sub(completed))
		}
	}
}

func schedulingConfig() config.Config {
	c := cfg()
	c.RefreshInterval = time.Minute
	c.ActiveRefreshInterval = 5 * time.Minute
	c.IdleRefreshInterval = time.Hour
	c.ActivityWindow = time.Hour
	return c
}

func TestNextProbeModesAndWindowBoundaries(t *testing.T) {
	base := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	c := schedulingConfig()
	for _, tc := range []struct {
		name                                 string
		started, completed, now, activeUntil time.Duration
		resets                               []time.Duration
		want                                 time.Duration
	}{
		{name: "idle", want: time.Hour},
		{name: "active", activeUntil: time.Hour, want: 5 * time.Minute},
		{name: "active period expires exactly", now: time.Hour, activeUntil: time.Hour, want: time.Hour},
		{name: "idle uses earliest of all model windows", resets: []time.Duration{20 * time.Minute, 4 * time.Minute, 7 * time.Hour}, want: 4*time.Minute + time.Second},
		{name: "active reset before next regular refresh", activeUntil: time.Hour, resets: []time.Duration{2 * time.Minute}, want: 2*time.Minute + time.Second},
		{name: "reset waits for minimum spacing", resets: []time.Duration{10 * time.Second}, want: time.Minute},
		{name: "pending reset remains due after cooldown", now: time.Minute, resets: []time.Duration{10 * time.Second}, want: time.Minute},
		{name: "probe spans reset", started: 0, completed: 40 * time.Second, now: 40 * time.Second, resets: []time.Duration{20 * time.Second}, want: 100 * time.Second},
		{name: "old reset does not cause retry loop", started: 2 * time.Minute, completed: 2 * time.Minute, now: 2 * time.Minute, resets: []time.Duration{time.Minute}, want: 62 * time.Minute},
		{name: "already probed one boundary still honors another", started: 2 * time.Minute, completed: 2 * time.Minute, now: 2 * time.Minute, resets: []time.Duration{time.Minute, 4 * time.Minute}, want: 4*time.Minute + time.Second},
		{name: "failure also uses completion cooldown", started: 2 * time.Minute, completed: 3 * time.Minute, now: 3 * time.Minute, activeUntil: time.Hour, resets: []time.Duration{150 * time.Second}, want: 4 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := entry{started: base.Add(tc.started), attempt: base.Add(tc.completed)}
			for _, reset := range tc.resets {
				e.reading.Windows = append(e.reading.Windows, quota.Window{ResetsAt: base.Add(reset).Format(time.RFC3339Nano)})
			}
			// A missing or unusable reset must not invent an immediate refresh.
			e.reading.Windows = append(e.reading.Windows, quota.Window{}, quota.Window{ResetsAt: "invalid"})
			got := nextProbe(e, c, base.Add(tc.activeUntil), base.Add(tc.now))
			if !got.Equal(base.Add(tc.want)) {
				t.Fatalf("next probe = %s, want %s", got.Sub(base), tc.want)
			}
		})
	}
	if got := nextProbe(entry{}, c, time.Time{}, base); !got.Equal(base) {
		t.Fatal("startup must collect immediately")
	}
}

func TestScheduleRetainsResetDuringCooldownAndCoalescesRequests(t *testing.T) {
	c := schedulingConfig()
	c.Sources = c.Sources[:1]
	s := New(c, nil)
	base := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	s.entries[0].started, s.entries[0].attempt = base, base
	s.entries[0].reading.Windows = []quota.Window{{ResetsAt: base.Add(10 * time.Second).Format(time.RFC3339)}}
	for _, now := range []time.Duration{11 * time.Second, 30 * time.Second, 59 * time.Second} {
		ready, next := s.schedule(base.Add(now))
		if len(ready) != 0 || !next.Equal(base.Add(time.Minute)) {
			t.Fatalf("cooldown lost pending reset: ready=%v next=%v", ready, next)
		}
	}
	ready, _ := s.schedule(base.Add(time.Minute))
	if len(ready) != 1 || ready[0] != 0 {
		t.Fatal("reset was not dispatched at the first allowed instant")
	}
	for range 10 {
		ready, _ = s.schedule(base.Add(time.Minute))
		if len(ready) != 0 {
			t.Fatal("inflight probe duplicated")
		}
	}
}

func TestScheduleWakesAtActivityExpiryAndExtendsOnNewRequest(t *testing.T) {
	s := New(schedulingConfig(), nil)
	base := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	for i := range s.entries {
		s.entries[i].started, s.entries[i].attempt = base, base
	}
	s.activeUntil = base.Add(3 * time.Minute)
	ready, next := s.schedule(base)
	if len(ready) != 0 || !next.Equal(s.activeUntil) {
		t.Fatal("scheduler must wake to leave active mode before next fast probe")
	}
	ready, next = s.schedule(base.Add(3 * time.Minute))
	if len(ready) != 0 || !next.Equal(base.Add(time.Hour)) {
		t.Fatal("active cadence survived expiry")
	}
	// Last request, not the first request, defines the end of the active period.
	s.activeUntil = time.Now().Add(-time.Second)
	s.Trigger()
	s.mu.RLock()
	until := s.activeUntil
	s.mu.RUnlock()
	if until.Before(time.Now().Add(59*time.Minute)) || until.After(time.Now().Add(time.Hour)) {
		t.Fatal("request did not extend activity by one hour")
	}
}
