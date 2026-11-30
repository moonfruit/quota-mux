package service

import (
	"context"
	jsonv1 "encoding/json"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"quota-mux/internal/config"
	"quota-mux/internal/quota"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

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
}

func TestCacheRecoversInterruptedProbeWithoutImmediateRetry(t *testing.T) {
	c := schedulingConfig()
	c.Timeout = 3 * time.Minute
	c.CacheFile = filepath.Join(t.TempDir(), "cache.json")
	s := New(c, nil)
	base := time.Now().UTC()
	s.schedule(base)
	// A previously known reset must not bypass the interrupted probe's
	// saved timeout plus minimum spacing after restart.
	r := sample(25)
	r.Windows[0].ResetsAt = base.Add(10 * time.Second).Format(time.RFC3339Nano)
	s.entries[0].reading = r
	s.entries[0].success = base.Add(-time.Minute)
	if err := s.saveCache(); err != nil {
		t.Fatal(err)
	}
	restored := New(c, nil)
	if err := restored.RestoreCache(); err != nil {
		t.Fatal(err)
	}
	if restored.entries[0].refreshing {
		t.Fatal("persisted inflight flag blocked source forever")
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
	if status[0].State != "error" || len(response.Accounts[0].Windows) != 0 {
		t.Fatal("expired cache displayed as fresh")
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
		b, err := os.ReadFile(c.CacheFile)
		if err != nil {
			t.Fatal(err)
		}
		var disk cacheFile
		if err := json.Unmarshal(b, &disk, jsonv1.FormatDurationAsNano(true)); err != nil {
			t.Fatal(err)
		}
		far := time.Date(2999, 1, 1, 0, 0, 0, 0, time.UTC)
		if inflight {
			disk.Entries[0].InflightUntil = far
		} else {
			disk.Entries[0].RetryAt = far
		}
		b, err = json.Marshal(disk, json.Deterministic(true), jsonv1.FormatDurationAsNano(true))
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
