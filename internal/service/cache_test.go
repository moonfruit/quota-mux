package service

import (
	"context"
	jsonv1 "encoding/json"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"quota-mux/internal/collect"
	"quota-mux/internal/config"
	"quota-mux/internal/quota"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func readCacheFile(t *testing.T, path string) cacheFile {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var disk cacheFile
	if err := json.Unmarshal(b, &disk, jsonv1.FormatDurationAsNano(true)); err != nil {
		t.Fatal(err)
	}
	return disk
}

func TestGingkooCacheIsolatedByAPIKey(t *testing.T) {
	load := func(token string) config.Config {
		t.Helper()
		c, err := config.Parse([]byte(`{"sources":[{"id":"gingkoo","type":"gingkoo","api_key":"` + token + `"}]}`))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	c := load("first-credential")
	c.CacheFile = filepath.Join(t.TempDir(), "cache.json")
	s := New(c, nil)
	now := time.Now().UTC()
	s.entries[0].started = now
	s.record(0, now, sample(25), nil)
	if err := s.saveCache(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(c.CacheFile)
	if err != nil || strings.Contains(string(b), "first-credential") {
		t.Fatal("expected a cache without credentials")
	}
	for key, want := range map[string]string{"first-credential": "ok", "changed-credential": "pending"} {
		next := load(key)
		next.CacheFile = c.CacheFile
		restored := New(next, nil)
		if err := restored.RestoreCache(); err != nil {
			t.Fatal(err)
		}
		if _, status := restored.Snapshot(now); status[0].State != want {
			t.Fatalf("got %s, want %s", status[0].State, want)
		}
	}
}

func TestGingkooAuthenticationFailureSurvivesRestart(t *testing.T) {
	c := schedulingConfig()
	c.CacheFile = filepath.Join(t.TempDir(), "cache.json")
	c.Sources = []config.Source{{ID: "gingkoo", Type: "gingkoo", APIKey: "sample", Enabled: true}}
	s := New(c, nil)
	now := time.Now().UTC()
	s.entries[0].started = now
	s.record(0, now, quota.Reading{}, collect.ErrAuth)
	if err := s.saveCache(); err != nil {
		t.Fatal(err)
	}
	next := New(c, nil)
	if err := next.RestoreCache(); err != nil {
		t.Fatal(err)
	}
	if _, st := next.Snapshot(now); st[0].Error != "auth_failed" {
		t.Fatalf("wrong error category: %+v", st[0])
	}
}

func TestCacheExpiresWithoutRequestsOrProbes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := schedulingConfig()
		c.Sources = c.Sources[:1]
		c.CacheFile = filepath.Join(t.TempDir(), "cache.json")
		base := time.Now().UTC()
		s := New(c, collectorFunc(func(context.Context, config.Source) (quota.Reading, error) {
			t.Error("cache cleanup triggered a probe")
			return quota.Reading{}, context.Canceled
		}))
		s.entries[0].started = base
		r := sample(25)
		r.Windows[0].ResetsAt = base.Add(5 * time.Minute).Format(time.RFC3339Nano)
		s.record(0, base, r, nil)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go s.Run(ctx)
		time.Sleep(c.MaxStale)
		synctest.Wait()
		if saved := readCacheFile(t, c.CacheFile).Entries[0]; len(saved.Windows) != 1 || saved.Boosts["w"] != 2000 {
			t.Fatal("valid reading removed at the max_stale boundary")
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		if saved := readCacheFile(t, c.CacheFile).Entries[0]; !saved.Expired || len(saved.Windows) != 0 || len(saved.Boosts) != 0 {
			t.Fatal("expired reading still on disk")
		}
		if e := s.entries[0]; len(e.reading.Windows) != 0 || len(e.reading.Boosts) != 0 {
			t.Fatal("expired reading still in memory")
		}
		// Increasing max_stale after cleanup cannot bring back the old reading.
		c.MaxStale = time.Hour
		restored := New(c, nil)
		if err := restored.RestoreCache(); err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		_, st := restored.Snapshot(now)
		if st[0].Error != "cache_expired" || st[0].LastSuccess == nil || !st[0].LastSuccess.Equal(base) {
			t.Fatal("lost expiry status or last success", st)
		}
		ready, next := restored.schedule(now)
		if len(ready) != 0 || !next.Equal(base.Add(5*time.Minute+resetGrace)) {
			t.Fatalf("cleanup changed reset schedule: ready=%v next=%v", ready, next)
		}
		restored.record(0, now, sample(50), nil)
		resp, st := restored.Snapshot(now)
		if st[0].State != "ok" || resp.Accounts[0].Windows[0].UsedPercent != 50 || len(restored.entries[0].pendingResets) != 0 {
			t.Fatal("new reading did not replace expired state")
		}
	})
}

func TestCacheDropsUnrecognizedSourceBeforeValidatingItsPayload(t *testing.T) {
	c := schedulingConfig()
	c.CacheFile = filepath.Join(t.TempDir(), "cache.json")
	s := New(c, nil)
	now := time.Now().UTC()
	for i := range s.entries {
		s.entries[i].started = now
		s.record(i, now, sample(25), nil)
	}
	if err := s.saveCache(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(c.CacheFile)
	if err != nil {
		t.Fatal(err)
	}
	// A field the current version cannot decode must still fail for a live source.
	id := sourceIdentity(c.Sources[0])
	b = []byte(strings.Replace(string(b), id+`"`, id+`","unknown":true`, 1))
	if err := os.WriteFile(c.CacheFile, b, 0600); err != nil {
		t.Fatal(err)
	}
	if err := New(c, nil).RestoreCache(); err == nil {
		t.Fatal("accepted unknown field on a configured source")
	}
	c.Sources[0].Enabled = false
	restored := New(c, nil)
	if err := restored.RestoreCache(); err != nil {
		t.Fatal(err)
	}
	if err := restored.saveCache(); err != nil {
		t.Fatal(err)
	}
	entries := readCacheFile(t, c.CacheFile).Entries
	if len(entries) != 1 || entries[0].Identity != sourceIdentity(c.Sources[1]) || !entries[0].Success.Equal(now) || len(entries[0].Windows) != 1 {
		t.Fatal("expected only the configured account with its original reading")
	}
}

func TestCacheRestartRestoresSnapshotsAndSchedule(t *testing.T) {
	c := schedulingConfig()
	c.CacheFile = filepath.Join(t.TempDir(), "cache.json")
	c.MaxStale = 2 * time.Hour
	base := time.Now().UTC().Add(-2 * time.Minute)
	s := New(c, nil)
	for i := range s.entries {
		s.entries[i].started = base
		s.record(i, base, sample(float64(25+i)), nil)
	}
	s.activeUntil = base.Add(time.Hour)
	if err := s.saveCache(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(c.CacheFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "account-secret") || strings.Contains(string(b), "local-secret") {
		t.Fatal("credentials leaked to cache")
	}
	info, _ := os.Stat(c.CacheFile)
	if info.Mode().Perm() != 0600 {
		t.Fatal("cache must be private")
	}
	var calls atomic.Int32
	restored := New(c, collectorFunc(func(context.Context, config.Source) (quota.Reading, error) { calls.Add(1); return sample(50), nil }))
	if err := restored.RestoreCache(); err != nil {
		t.Fatal(err)
	}
	response, status := restored.Snapshot(time.Now())
	if status[0].State != "ok" || response.Accounts[0].Windows[0].UsedPercent != 25 || response.Accounts[1].Windows[0].UsedPercent != 26 {
		t.Fatal("snapshot not restored")
	}
	if !restored.activeUntil.Equal(s.activeUntil) {
		t.Fatal("activity window not restored")
	}
	if due := nextProbe(restored.entries[0], c, restored.activeUntil, time.Now()); !due.Equal(base.Add(5 * time.Minute)) {
		t.Fatal("schedule restarted from now", due)
	}
	startTestService(t, restored)
	time.Sleep(30 * time.Millisecond)
	if calls.Load() != 0 {
		t.Fatal("restart unnecessarily probed upstream")
	}
}

func TestCacheIsolatesCredentialsAndUsesCurrentPresentation(t *testing.T) {
	c := schedulingConfig()
	c.CacheFile = filepath.Join(t.TempDir(), "cache.json")
	s := New(c, nil)
	now := time.Now().UTC()
	for i := range s.entries {
		s.entries[i].started = now
		s.record(i, now, sample(25), nil)
	}
	if err := s.saveCache(); err != nil {
		t.Fatal(err)
	}
	c.Sources[0].APIKey = "another-account-secret"
	c.Sources[1].Label = "New label"
	c.Sources[1].ProviderInstanceID = "new_provider"
	r := New(c, nil)
	if err := r.RestoreCache(); err != nil {
		t.Fatal(err)
	}
	response, status := r.Snapshot(now)
	if status[0].State != "pending" || status[1].State != "ok" || response.Accounts[1].Label != "New label" || response.Accounts[1].ProviderInstanceID != "new_provider" {
		t.Fatal("cache identity or current presentation lost")
	}
}

func TestCacheRetainsFailedCooldownAndResetDeadline(t *testing.T) {
	c := schedulingConfig()
	c.CacheFile = filepath.Join(t.TempDir(), "cache.json")
	base := time.Now().UTC().Add(-30 * time.Second)
	s := New(c, nil)
	s.entries[0].started = base
	reading := sample(25)
	reading.Windows[0].ResetsAt = base.Add(10 * time.Second).Format(time.RFC3339Nano)
	s.record(0, base, reading, nil)
	s.record(0, base.Add(time.Second), quota.Reading{}, errors.New("private upstream error"))
	if err := s.saveCache(); err != nil {
		t.Fatal(err)
	}
	r := New(c, nil)
	if err := r.RestoreCache(); err != nil {
		t.Fatal(err)
	}
	_, status := r.Snapshot(base.Add(30 * time.Second))
	if status[0].State != "stale" || status[0].Error != "probe_failed" {
		t.Fatal(status)
	}
	if due := nextProbe(r.entries[0], c, time.Time{}, base.Add(30*time.Second)); !due.Equal(base.Add(61 * time.Second)) {
		t.Fatal("lost pending reset or cooldown", due)
	}
	// A final save after expiry must clear the reading even without another
	// scheduler pass. The failed attempt still controls the retry cooldown.
	r.cfg.MaxStale = 20 * time.Second
	if err := r.saveCache(); err != nil {
		t.Fatal(err)
	}
	saved := readCacheFile(t, c.CacheFile).Entries[0]
	if !saved.Expired || len(saved.Windows) != 0 || len(saved.Boosts) != 0 || saved.Failure != "probe_failed" ||
		!saved.Attempt.Equal(base.Add(time.Second)) || len(saved.PendingResets) != 1 {
		t.Fatal("expired failed reading was retained or lost its scheduling state")
	}
}

func TestCacheRecoversInterruptedProbeWithoutImmediateRetry(t *testing.T) {
	c := schedulingConfig()
	c.Timeout = 3 * time.Minute
	c.CacheFile = filepath.Join(t.TempDir(), "cache.json")
	c.Sources = c.Sources[:1]
	s := New(c, nil)
	base := time.Now().UTC()
	s.schedule(base)
	// A previously known reset must not bypass the interrupted probe's
	// saved timeout plus minimum spacing after restart.
	r := sample(25)
	r.Windows[0].ResetsAt = base.Add(10 * time.Second).Format(time.RFC3339Nano)
	s.entries[0].reading = r
	s.entries[0].success = base.Add(-c.MaxStale)
	expiry := base.Add(time.Nanosecond)
	if ready, next := s.schedule(base); len(ready) != 0 || !next.Equal(expiry) {
		t.Fatal("inflight probe suppressed expiry")
	}
	if ready, _ := s.schedule(expiry); len(ready) != 0 || len(s.entries[0].reading.Windows) != 0 {
		t.Fatal("expiry duplicated the inflight probe or kept the reading")
	}
	if err := s.saveCache(); err != nil {
		t.Fatal(err)
	}
	restored := New(c, nil)
	if err := restored.RestoreCache(); err != nil {
		t.Fatal(err)
	}
	if restored.entries[0].refreshing || len(restored.entries[0].pendingResets) != 1 {
		t.Fatal("unexpected inflight flag or lost pending reset")
	}
	due := nextProbe(restored.entries[0], c, time.Time{}, base)
	if !due.Equal(base.Add(c.Timeout + c.RefreshInterval)) {
		t.Fatal("interrupted attempt not retried after safe deadline", due)
	}
}

func TestCacheMissingCorruptAndExpired(t *testing.T) {
	c := schedulingConfig()
	c.CacheFile = filepath.Join(t.TempDir(), "cache.json")
	s := New(c, nil)
	if err := s.RestoreCache(); err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{"{broken", "null", `{"version":999}`, `{"version":1,"entries":[],"active_until":"2999-01-01T00:00:00Z"}`} {
		if err := os.WriteFile(c.CacheFile, []byte(b), 0600); err != nil {
			t.Fatal(err)
		}
		if err := New(c, nil).RestoreCache(); err == nil {
			t.Fatal("corrupt cache accepted")
		}
	}
	s = New(c, nil)
	// The reading was valid when written, but has expired by restart.
	s.cfg.MaxStale = 4 * time.Hour
	old := time.Now().UTC().Add(-3 * time.Hour)
	s.entries[0].started = old
	s.record(0, old, sample(25), nil)
	if err := s.saveCache(); err != nil {
		t.Fatal(err)
	}
	r := New(c, nil)
	if err := r.RestoreCache(); err != nil {
		t.Fatal(err)
	}
	response, status := r.Snapshot(time.Now())
	if status[0].State != "error" || status[0].Error != "cache_expired" || len(response.Accounts[0].Windows) != 0 ||
		len(r.entries[0].reading.Windows) != 0 || len(r.entries[0].reading.Boosts) != 0 {
		t.Fatal("expired cache restored on startup")
	}
	ready, _ := r.schedule(time.Now())
	if len(ready) == 0 {
		t.Fatal("overdue source not refreshed")
	}
}

func TestCancelledProbeResumesAfterMinimumSpacing(t *testing.T) {
	c := schedulingConfig()
	c.CacheFile = filepath.Join(t.TempDir(), "cache.json")
	s := New(c, nil)
	base := time.Now().UTC()
	s.entries[0].started = base
	s.record(0, base, quota.Reading{}, context.Canceled)
	if err := s.saveCache(); err != nil {
		t.Fatal(err)
	}
	r := New(c, nil)
	if err := r.RestoreCache(); err != nil {
		t.Fatal(err)
	}
	if due := nextProbe(r.entries[0], c, time.Time{}, base); !due.Equal(base.Add(c.RefreshInterval)) {
		t.Fatal("cancelled probe postponed for full idle interval", due)
	}
}

func TestCacheRejectsCorruptRetryDeadlines(t *testing.T) {
	for _, inflight := range []bool{false, true} {
		c := schedulingConfig()
		c.CacheFile = filepath.Join(t.TempDir(), "cache.json")
		s := New(c, nil)
		now := time.Now().UTC()
		s.schedule(now)
		if !inflight {
			s.record(0, now, quota.Reading{}, context.Canceled)
		}
		if err := s.saveCache(); err != nil {
			t.Fatal(err)
		}
		disk := readCacheFile(t, c.CacheFile)
		far := time.Date(2999, 1, 1, 0, 0, 0, 0, time.UTC)
		if inflight {
			disk.Entries[0].InflightUntil = far
		} else {
			disk.Entries[0].RetryAt = far
		}
		b, err := json.Marshal(disk, json.Deterministic(true), jsonv1.FormatDurationAsNano(true))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(c.CacheFile, b, 0600); err != nil {
			t.Fatal(err)
		}
		if err := New(c, nil).RestoreCache(); err == nil {
			t.Fatal("corrupt deadline can indefinitely suppress refresh")
		}
	}
}
