package service

import (
	"quota-mux/internal/config"
	"time"
)

// Allow the upstream clock to pass the advertised boundary before probing.
const resetGrace = time.Second

// schedule reserves due sources under the same lock used by requests and
// completions. A worker completion wakes Run to compute its next deadline.
func (s *Service) schedule(now time.Time) (ready []int, next time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if now.Before(s.activeUntil) {
		next = s.activeUntil
	}
	for i := range s.entries {
		e := &s.entries[i]
		if e.refreshing {
			continue
		}
		due := nextProbe(*e, s.cfg, s.activeUntil, now)
		if !due.After(now) {
			e.refreshing, e.started, e.attempt = true, now, now
			e.retryAt = time.Time{}
			ready = append(ready, i)
		} else {
			next = earlier(next, due)
		}
	}
	return ready, next
}

func nextProbe(e entry, c config.Config, activeUntil, now time.Time) time.Time {
	if e.attempt.IsZero() {
		return now
	}
	interval := c.IdleRefreshInterval
	if now.Before(activeUntil) {
		interval = c.ActiveRefreshInterval
	}
	due := e.attempt.Add(interval)
	if !e.retryAt.IsZero() {
		due = e.retryAt
	}
	for _, window := range e.reading.Windows {
		reset, err := time.Parse(time.RFC3339Nano, window.ResetsAt)
		if err != nil {
			continue
		}
		boundary := reset.Add(resetGrace)
		// Compare to probe START, not completion: a slow probe can cross a
		// reset while returning pre-reset data. Past boundaries already
		// attempted after reset must not create a permanent retry loop.
		if boundary.After(e.started) {
			due = earlier(due, boundary)
		}
	}
	// Keep an overdue boundary pending until the first permitted instant,
	// even when no further HTTP request arrives. Failures use this too.
	if earliest := e.attempt.Add(c.RefreshInterval); due.Before(earliest) {
		due = earliest
	}
	// A restored interrupted probe may still have had time left to run.
	// Its saved safe-retry deadline is a hard floor, even across a reset.
	if due.Before(e.retryAt) {
		due = e.retryAt
	}
	return due
}

func earlier(a, b time.Time) time.Time {
	if a.IsZero() || b.Before(a) {
		return b
	}
	return a
}
