// Package service maintains independent, immutable-at-read quota snapshots.
package service

import (
	"context"
	"errors"
	"log"
	"maps"
	"quota-mux/internal/collect"
	"quota-mux/internal/config"
	"quota-mux/internal/quota"
	"slices"
	"sync"
	"time"
)

type Status struct {
	ID           string             `json:"id"`
	Type         string             `json:"type"`
	State        string             `json:"state"`
	LastAttempt  *time.Time         `json:"last_attempt,omitzero"`
	LastSuccess  *time.Time         `json:"last_success,omitzero"`
	Error        string             `json:"error,omitempty"`
	Boosts       map[string]float64 `json:"boost_permille,omitempty"`
	Experimental bool               `json:"experimental,omitzero"`
}
type entry struct {
	source                    config.Source
	reading                   quota.Reading
	started, attempt, success time.Time
	failure                   string
	refreshing                bool
	retryAt                   time.Time
	pendingResets             []time.Time
}
type Service struct {
	cfg            config.Config
	collector      quota.Collector
	mu             sync.RWMutex
	entries        []entry
	trigger        chan struct{}
	activeUntil    time.Time
	lastCacheState []byte
}

func New(c config.Config, collector quota.Collector) *Service {
	s := &Service{cfg: c, collector: collector, trigger: make(chan struct{}, 1)}
	for _, src := range c.Sources {
		if src.Enabled {
			s.entries = append(s.entries, entry{source: src})
		}
	}
	return s
}

// Trigger extends the active polling period without waiting for collection.
// HTTP reads coalesce; the scheduler still enforces per-source spacing.
func (s *Service) Trigger() {
	s.mu.Lock()
	s.activeUntil = time.Now().UTC().Add(s.cfg.ActivityWindow)
	s.mu.Unlock()
	s.wake()
}

func (s *Service) wake() {
	select {
	case s.trigger <- struct{}{}:
	default:
	}
}

// Run owns the timer and all workers, and waits for them on cancellation.
// Call once, after RestoreCache. Only due sources are probed on startup.
func (s *Service) Run(ctx context.Context) {
	var wg sync.WaitGroup
	cacheFailed := false
	persist := func() {
		if err := s.saveCache(); err != nil {
			if !cacheFailed {
				log.Print("quota-mux: ", err)
			}
			cacheFailed = true
		} else {
			cacheFailed = false
		}
	}
	defer func() { wg.Wait(); persist() }()
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for ctx.Err() == nil {
		ready, next := s.schedule(time.Now().UTC())
		// Persist reservations before launching collectors, including crash
		// recovery deadlines. Completion wakes persist the resulting readings.
		persist()
		for _, i := range ready {
			wg.Go(func() { s.worker(ctx, i) })
		}
		timer.Stop()
		var timerC <-chan time.Time
		if !next.IsZero() {
			timer.Reset(time.Until(next))
			timerC = timer.C
		}
		select {
		case <-ctx.Done():
			return
		case <-s.trigger:
		case <-timerC:
		}
	}
}
func (s *Service) worker(ctx context.Context, i int) {
	src := s.entries[i].source
	probe, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	r, err := s.collector.Collect(probe, src)
	if probe.Err() != nil {
		err = probe.Err()
	}
	s.record(i, time.Now().UTC(), r, err)
	s.wake()
}
func (s *Service) record(i int, now time.Time, r quota.Reading, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := &s.entries[i]
	e.attempt = now
	e.refreshing = false
	if err != nil {
		e.failure = errorCode(err)
		if errors.Is(err, context.Canceled) {
			e.retryAt = now.Add(s.cfg.RefreshInterval)
		}
		return
	}
	e.reading = quota.Reading{Windows: slices.Clone(r.Windows), Boosts: maps.Clone(r.Boosts)}
	e.pendingResets = nil
	e.success = now
	e.failure = ""
}
func errorCode(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, collect.ErrInvalidData):
		return "invalid_data"
	case errors.Is(err, collect.ErrBusiness):
		return "upstream_rejected"
	case errors.Is(err, collect.ErrAuth):
		return "auth_failed"
	case errors.Is(err, collect.ErrHTTP):
		return "http_failed"
	case errors.Is(err, collect.ErrTooLarge):
		return "response_too_large"
	case errors.Is(err, collect.ErrCommand):
		return "command_failed"
	default:
		return "probe_failed"
	}
}
func (s *Service) Snapshot(now time.Time) (quota.Response, []Status) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	response := quota.Response{Version: 1, Accounts: make([]quota.Account, 0, len(s.entries))}
	statuses := make([]Status, 0, len(s.entries))
	for _, e := range s.entries {
		a := quota.Account{ID: e.source.ID, Label: e.source.Label, ProviderInstanceID: e.source.ProviderInstanceID, Windows: []quota.Window{}}
		status := Status{ID: e.source.ID, Type: e.source.Type, State: "pending", Error: e.failure, Experimental: e.source.Type == "glm"}
		if !e.attempt.IsZero() {
			status.LastAttempt = new(e.attempt)
		}
		if !e.success.IsZero() {
			status.LastSuccess = new(e.success)
		}
		switch {
		case e.success.IsZero():
			if e.failure != "" {
				status.State = "error"
				a.Label += "（采集失败）"
			} else {
				a.Label += "（等待采集）"
			}
		case len(e.reading.Windows) == 0 || now.Sub(e.success) > s.cfg.MaxStale:
			status.State = "error"
			a.Label += "（缓存过期）"
			if status.Error == "" {
				status.Error = "cache_expired"
			}
		default:
			a.Windows = slices.Clone(e.reading.Windows)
			status.Boosts = maps.Clone(e.reading.Boosts)
			status.State = "ok"
			if e.failure != "" {
				status.State = "stale"
				a.Label += "（缓存/采集失败）"
			}
		}
		response.Accounts = append(response.Accounts, a)
		statuses = append(statuses, status)
	}
	return response, statuses
}
