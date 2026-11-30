package collect

import (
	"fmt"
	"quota-mux/internal/quota"
)

func parseGLM(b []byte) (quota.Reading, error) {
	var v struct {
		Success bool `json:"success"`
		Data    struct {
			Limits []struct {
				Type      string   `json:"type"`
				Unit      int      `json:"unit"`
				Number    int      `json:"number"`
				Total     *float64 `json:"usage"`
				Remaining *float64 `json:"remaining"`
				Reset     *int64   `json:"nextResetTime"`
			} `json:"limits"`
		} `json:"data"`
	}
	if err := decode(b, &v); err != nil {
		return quota.Reading{}, err
	}
	if !v.Success {
		return quota.Reading{}, ErrBusiness
	}
	r := quota.Reading{}
	for _, w := range v.Data.Limits {
		if w.Unit != 3 && w.Unit != 6 {
			continue
		}
		if w.Number <= 0 || w.Total == nil || w.Remaining == nil || *w.Total <= 0 || *w.Remaining < 0 || *w.Remaining > *w.Total {
			return quota.Reading{}, ErrInvalidData
		}
		reset, err := resetMillis(w.Reset)
		if err != nil {
			return quota.Reading{}, err
		}
		kind, unit := "session", "h"
		if w.Unit == 6 {
			kind, unit = "weekly", "week"
		}
		label := fmt.Sprintf("%d%s", w.Number, unit)
		if w.Type != "" {
			label = w.Type + " · " + label
		}
		r.Windows = append(r.Windows, quota.Window{ID: fmt.Sprintf("%s-%d-%d", w.Type, w.Unit, w.Number), Kind: kind, Label: label, UsedPercent: (*w.Total - *w.Remaining) / *w.Total * 100, ResetsAt: reset})
	}
	return validate(r)
}
