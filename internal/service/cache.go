package service

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"quota-mux/internal/config"
	"quota-mux/internal/quota"
)

const maxCacheBytes = 8 << 20

var errCacheRead = errors.New("cannot restore disk cache; using uncached state")
var errCacheWrite = errors.New("cannot save disk cache; continuing with memory cache")

type cacheData[T any] struct {
	Version     int       `json:"version"`
	SavedAt     time.Time `json:"saved_at"`
	ActiveUntil time.Time `json:"active_until"`
	Entries     []T       `json:"entries"`
}
type cacheFile = cacheData[cacheEntry]

type cacheEntry struct {
	Identity      string             `json:"identity"`
	Started       time.Time          `json:"started"`
	Attempt       time.Time          `json:"attempt"`
	Success       time.Time          `json:"success"`
	RetryAt       time.Time          `json:"retry_at"`
	RetryDelay    time.Duration      `json:"retry_delay,omitzero"`
	InflightUntil time.Time          `json:"inflight_until"`
	ProbeTimeout  time.Duration      `json:"probe_timeout,omitzero"`
	Failure       string             `json:"failure,omitempty"`
	Expired       bool               `json:"expired,omitzero"`
	PendingResets []time.Time        `json:"pending_resets,omitempty"`
	Windows       []quota.Window     `json:"windows"`
	Boosts        map[string]float64 `json:"boosts,omitempty"`
}

// Presentation is deliberately excluded: editing labels/provider bindings must
// not discard a valid reading. Credentials participate only in the digest.
func sourceIdentity(src config.Source) string {
	b, _ := json.Marshal([]string{src.ID, src.Type, src.APIKey, src.Endpoint, src.Binary}, jsontext.EscapeForHTML(true))
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// RestoreCache is called once, before serving requests or starting Run.
// Missing files are normal. Validate all matching entries before applying any.
func (s *Service) RestoreCache() error {
	if s.cfg.CacheFile == "" {
		return nil
	}
	f, err := os.Open(s.cfg.CacheFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errCacheRead
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxCacheBytes+1))
	if err != nil || len(b) > maxCacheBytes {
		return errCacheRead
	}
	now := time.Now().UTC()
	var disk cacheData[jsontext.Value]
	strict := json.JoinOptions(json.RejectUnknownMembers(true), jsonv1.FormatDurationAsNano(true))
	if json.Unmarshal(b, &disk, strict) != nil || disk.Version != 1 || disk.SavedAt.IsZero() || disk.SavedAt.After(now.Add(5*time.Second)) {
		return errCacheRead
	}
	// Ignore obsolete sources before decoding their payloads. Run rewrites
	// the cache using only enabled sources on its first persistence pass.
	sources := make(map[string]int, len(s.entries))
	for i := range s.entries {
		sources[sourceIdentity(s.entries[i].source)] = i
	}
	records := make(map[int]cacheEntry)
	for _, raw := range disk.Entries {
		var key struct {
			Identity string `json:"identity"`
		}
		if json.Unmarshal(raw, &key) != nil {
			continue
		}
		i, ok := sources[key.Identity]
		if !ok {
			continue
		}
		var saved cacheEntry
		if _, dup := records[i]; dup || json.Unmarshal(raw, &saved, strict) != nil || !validCacheEntry(saved, disk.SavedAt) {
			return errCacheRead
		}
		records[i] = saved
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, saved := range records {
		e := &s.entries[i]
		e.started, e.attempt, e.success = saved.Started, saved.Attempt, saved.Success
		e.failure, e.reading = saved.Failure, quota.Reading{Windows: saved.Windows, Boosts: saved.Boosts}
		e.pendingResets = saved.PendingResets
		e.expireReading(now, s.cfg.MaxStale)
		e.retryAt = saved.RetryAt
		if !saved.InflightUntil.IsZero() {
			// A crashed probe has no completion record. Wait out its saved timeout
			// and the minimum spacing, then retry instead of waiting an idle hour.
			e.retryAt = saved.InflightUntil.Add(s.cfg.RefreshInterval)
			e.failure = "cancelled"
		}
	}
	if len(records) > 0 {
		s.activeUntil = disk.ActiveUntil
		if limit := now.Add(s.cfg.ActivityWindow); s.activeUntil.After(limit) {
			s.activeUntil = limit
		}
	}
	return nil
}

func validCacheEntry(e cacheEntry, savedAt time.Time) bool {
	if e.Started.IsZero() || e.Attempt.IsZero() || e.Started.After(e.Attempt) || e.Attempt.After(savedAt) || e.Success.After(e.Attempt) {
		return false
	}
	switch e.Failure {
	case "", "timeout", "cancelled", "invalid_data", "upstream_rejected", "auth_failed", "http_failed", "response_too_large", "command_failed", "probe_failed":
	default:
		return false
	}
	if !e.InflightUntil.IsZero() && (e.ProbeTimeout <= 0 || !e.InflightUntil.Equal(e.Started.Add(e.ProbeTimeout))) {
		return false
	}
	if !e.RetryAt.IsZero() && (e.RetryDelay <= 0 || !e.RetryAt.Equal(e.Attempt.Add(e.RetryDelay))) {
		return false
	}
	if e.Expired {
		for _, reset := range e.PendingResets {
			if !reset.Add(resetGrace).After(e.Started) {
				return false
			}
		}
		return !e.Success.IsZero() && len(e.Windows) == 0 && len(e.Boosts) == 0
	}
	if len(e.PendingResets) > 0 {
		return false
	}
	if e.Success.IsZero() {
		return len(e.Windows) == 0 && len(e.Boosts) == 0
	}
	if len(e.Windows) == 0 {
		return false
	}
	seen := map[string]bool{}
	for _, w := range e.Windows {
		if w.ID == "" || strings.TrimSpace(w.ID) != w.ID || seen[w.ID] || w.Label == "" || strings.TrimSpace(w.Label) != w.Label || w.UsedPercent < 0 || w.UsedPercent > 100 {
			return false
		}
		seen[w.ID] = true
		switch w.Kind {
		case "session", "weekly", "monthly", "other":
		default:
			return false
		}
		if w.ResetsAt != "" {
			if _, err := time.Parse(time.RFC3339Nano, w.ResetsAt); err != nil {
				return false
			}
		}
	}
	for _, boost := range e.Boosts {
		if boost < 0 {
			return false
		}
	}
	return true
}

// Only Run writes the cache. It snapshots under the lock, then releases it
// before disk I/O, so API reads never wait for a filesystem operation.
func (s *Service) saveCache() error {
	if s.cfg.CacheFile == "" {
		return nil
	}
	s.mu.RLock()
	now := time.Now().UTC()
	disk := cacheFile{Version: 1, ActiveUntil: s.activeUntil, Entries: make([]cacheEntry, 0, len(s.entries))}
	for _, e := range s.entries {
		if e.attempt.IsZero() {
			continue
		}
		// Shutdown can cross an expiry while waiting for workers, after the
		// last schedule pass. Trim the snapshot copy before writing it.
		e.expireReading(now, s.cfg.MaxStale)
		saved := cacheEntry{
			Identity: sourceIdentity(e.source), Started: e.started, Attempt: e.attempt, Success: e.success,
			RetryAt: e.retryAt, Failure: e.failure, PendingResets: e.pendingResets,
			Expired: !e.success.IsZero() && len(e.reading.Windows) == 0,
			Windows: e.reading.Windows, Boosts: e.reading.Boosts,
		}
		if !e.retryAt.IsZero() {
			saved.RetryDelay = e.retryAt.Sub(e.attempt)
		}
		if e.refreshing {
			saved.InflightUntil = e.started.Add(s.cfg.Timeout)
			saved.ProbeTimeout = s.cfg.Timeout
		}
		disk.Entries = append(disk.Entries, saved)
	}
	s.mu.RUnlock()
	// Exclude the write timestamp when deciding whether any state changed.
	state, err := json.Marshal(disk, json.Deterministic(true), jsonv1.FormatDurationAsNano(true))
	if err != nil {
		return errCacheWrite
	}
	if bytes.Equal(state, s.lastCacheState) {
		return nil
	}
	disk.SavedAt = time.Now().UTC()
	b, err := json.Marshal(disk, json.Deterministic(true), jsonv1.FormatDurationAsNano(true))
	if err != nil || len(b) > maxCacheBytes {
		return errCacheWrite
	}
	dir := filepath.Dir(s.cfg.CacheFile)
	if os.MkdirAll(dir, 0700) != nil {
		return errCacheWrite
	}
	f, err := os.CreateTemp(dir, ".quota-mux-cache-*")
	if err != nil {
		return errCacheWrite
	}
	name := f.Name()
	defer os.Remove(name)
	if _, err = f.Write(b); err != nil {
		f.Close()
		return errCacheWrite
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return errCacheWrite
	}
	if f.Close() != nil {
		return errCacheWrite
	}
	if os.Rename(name, s.cfg.CacheFile) != nil {
		return errCacheWrite
	}
	s.lastCacheState = state
	return nil
}
