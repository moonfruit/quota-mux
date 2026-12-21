package service

import (
	"quota-mux/internal/config"
	"quota-mux/internal/quota"
	"slices"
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
		if expiry := e.expireReading(now, s.cfg.MaxStale); !expiry.IsZero() {
			next = earlier(next, expiry)
		}
		if e.refreshing {
			continue
		}
		due := nextProbe(*e, s.cfg, s.activeUntil, now)
		if !due.After(now) {
			e.refreshing, e.started, e.attempt = true, now, now
			e.retryAt = time.Time{}
			if len(e.pendingResets) > 0 {
				e.pendingResets = slices.Collect(e.unattemptedResets)
			}
			ready = append(ready, i)
		} else {
			next = earlier(next, due)
		}
	}
	return ready, next
}

// Expiry wakes the scheduler even during an idle period or a slow probe.
// The last success and pending resets are still needed for status and polling.
func (e *entry) expireReading(now time.Time, maxStale time.Duration) time.Time {
	if e.success.IsZero() || len(e.reading.Windows) == 0 {
		return time.Time{}
	}
	// A reading exactly maxStale old is still valid.
	expiry := e.success.Add(maxStale).Add(time.Nanosecond)
	if now.Before(expiry) {
		return expiry
	}
	e.pendingResets = slices.Collect(e.unattemptedResets)
	e.reading = quota.Reading{}
	return time.Time{}
}

// Compare to probe start, since a slow probe can return pre-reset data.
// Persist the upstream times without adding the scheduler's grace period.
func (e entry) unattemptedResets(yield func(time.Time) bool) {
	for _, reset := range e.pendingResets {
		if reset.Add(resetGrace).After(e.started) && !yield(reset) {
			return
		}
	}
	for _, window := range e.reading.Windows {
		reset, err := time.Parse(time.RFC3339Nano, window.ResetsAt)
		if err != nil {
			continue
		}
		if reset.Add(resetGrace).After(e.started) && !yield(reset) {
			return
		}
	}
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
	for reset := range e.unattemptedResets {
		due = earlier(due, reset.Add(resetGrace))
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
