// Package service maintains independent, immutable-at-read quota snapshots.
package service

import (
	"context"
	"errors"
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
	LastAttempt  *time.Time         `json:"last_attempt,omitempty"`
	LastSuccess  *time.Time         `json:"last_success,omitempty"`
	Error        string             `json:"error,omitempty"`
	Boosts       map[string]float64 `json:"boost_permille,omitempty"`
	Experimental bool               `json:"experimental,omitempty"`
}
type entry struct {
	source           config.Source
	reading          quota.Reading
	attempt, success time.Time
	failure          string
}
type Service struct {
	cfg       config.Config
	collector quota.Collector
	mu        sync.RWMutex
	entries   []entry
}

func New(c config.Config, collector quota.Collector) *Service {
	s := &Service{cfg: c, collector: collector}
	for _, src := range c.Sources {
		if src.Enabled {
			s.entries = append(s.entries, entry{source: src})
		}
	}
	return s
}

// Run owns all workers and returns only when they have stopped. Call once.
func (s *Service) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for i := range s.entries {
		wg.Add(1)
		go func() { defer wg.Done(); s.worker(ctx, i) }()
	}
	wg.Wait()
}
func (s *Service) worker(ctx context.Context, i int) {
	src := s.entries[i].source
	for ctx.Err() == nil {
		s.mu.Lock()
		s.entries[i].attempt = time.Now().UTC()
		s.mu.Unlock()
		probe, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
		r, err := s.collector.Collect(probe, src)
		if probe.Err() != nil {
			err = probe.Err()
		}
		cancel()
		if ctx.Err() != nil {
			return
		}
		s.record(i, time.Now().UTC(), r, err)
		timer := time.NewTimer(s.cfg.RefreshInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
func (s *Service) record(i int, now time.Time, r quota.Reading, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := &s.entries[i]
	e.attempt = now
	if err != nil {
		e.failure = errorCode(err)
		return
	}
	e.reading = quota.Reading{Windows: slices.Clone(r.Windows), Boosts: maps.Clone(r.Boosts)}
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
			v := e.attempt
			status.LastAttempt = &v
		}
		if !e.success.IsZero() {
			v := e.success
			status.LastSuccess = &v
		}
		switch {
		case e.success.IsZero():
			if e.failure != "" {
				status.State = "error"
				a.Label += "（采集失败）"
			} else {
				a.Label += "（等待采集）"
			}
		case now.Sub(e.success) > s.cfg.MaxStale:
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
