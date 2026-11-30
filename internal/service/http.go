package service

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json/v2"
	"net/http"
	"time"
)

const maxResponseBytes = 1 << 20

func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if !getOnly(w, r) {
			return
		}
		writeJSON(w, map[string]string{"status": "ok"})
	})
	for _, path := range []string{"/v1/usage", "/v1/status"} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if !s.authorized(r) {
				w.Header().Set("WWW-Authenticate", "Bearer")
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			if !getOnly(w, r) {
				return
			}
			if path == "/v1/usage" {
				s.Trigger()
			}
			response, statuses := s.Snapshot(time.Now())
			if path == "/v1/usage" {
				writeJSON(w, response)
			} else {
				writeJSON(w, struct {
					Sources []Status `json:"sources"`
				}{statuses})
			}
		})
	}
	return mux
}
func (s *Service) authorized(r *http.Request) bool {
	if s.cfg.APIToken == "" {
		return true
	}
	want := sha256.Sum256([]byte("Bearer " + s.cfg.APIToken))
	got := sha256.Sum256([]byte(r.Header.Get("Authorization")))
	return subtle.ConstantTimeCompare(want[:], got[:]) == 1
}
func getOnly(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodGet {
		return true
	}
	w.Header().Set("Allow", "GET")
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	return false
}
func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Cache-Control", "no-store")
	b, err := json.Marshal(v, json.Deterministic(true))
	if err != nil || len(b) > maxResponseBytes {
		http.Error(w, "quota response unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(b)
}
