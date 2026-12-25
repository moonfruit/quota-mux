package collect

import (
	"fmt"
	"math"
	"quota-mux/internal/quota"
	"time"
	"unicode"
)

func parseMiniMax(b []byte, now time.Time) (quota.Reading, error) {
	var v struct {
		Base *struct {
			Code *int `json:"status_code"`
		} `json:"base_resp"`
		Models []struct {
			Name            string   `json:"model_name"`
			Interval        *float64 `json:"current_interval_remaining_percent"`
			Weekly          *float64 `json:"current_weekly_remaining_percent"`
			IntervalBoost   *float64 `json:"interval_boost_permille"`
			WeeklyBoost     *float64 `json:"weekly_boost_permille"`
			IntervalRemains *int64   `json:"remains_time"`
			WeeklyRemains   *int64   `json:"weekly_remains_time"`
			Start           *int64   `json:"start_time"`
			End             *int64   `json:"end_time"`
		} `json:"model_remains"`
	}
	if err := decode(b, &v); err != nil {
		return quota.Reading{}, err
	}
	if v.Base == nil || v.Base.Code == nil || *v.Base.Code != 0 {
		return quota.Reading{}, ErrBusiness
	}
	r := quota.Reading{Boosts: map[string]float64{}}
	seen := map[string]bool{}
	for _, m := range v.Models {
		if !validText(m.Name) || seen[m.Name] {
			return quota.Reading{}, ErrInvalidData
		}
		seen[m.Name] = true
		labelName := []rune(m.Name)
		labelName[0] = unicode.ToUpper(labelName[0])
		interval, kind := "5h", "session"
		if m.Start != nil && m.End != nil {
			if *m.Start < 0 || *m.End <= *m.Start || (*m.End-*m.Start)%60000 != 0 {
				return quota.Reading{}, ErrInvalidData
			}
			mins := (*m.End - *m.Start) / 60000
			interval = fmt.Sprintf("%dm", mins)
			if mins%60 == 0 {
				interval = fmt.Sprintf("%dh", mins/60)
			}
			if mins != 300 {
				kind = "other"
			}
		}
		for _, w := range []struct {
			id, kind   string
			pct, boost *float64
			remains    *int64
		}{
			{interval, kind, m.Interval, m.IntervalBoost, m.IntervalRemains}, {"weekly", "weekly", m.Weekly, m.WeeklyBoost, m.WeeklyRemains},
		} {
			if w.pct == nil {
				continue
			}
			if !percent(*w.pct) {
				return quota.Reading{}, ErrInvalidData
			}
			boost := 1000.0
			if w.boost != nil && *w.boost != 0 {
				boost = *w.boost
			}
			if boost < 0 || math.IsInf(boost, 0) || math.IsNaN(boost) {
				return quota.Reading{}, ErrInvalidData
			}
			reset := ""
			if w.remains != nil {
				if *w.remains < 0 || *w.remains > math.MaxInt64/int64(time.Millisecond) {
					return quota.Reading{}, ErrInvalidData
				}
				// Zero does not identify a future boundary. Converting it to
				// "now" would invent a new reset on every poll and keep an idle
				// source permanently refreshing at the minimum interval.
				if *w.remains > 0 {
					reset = now.Add(time.Duration(*w.remains) * time.Millisecond).UTC().Format(time.RFC3339Nano)
				}
			}
			id := m.Name + "-" + w.id
			var label string
			switch id {
			case "general-4h", "general-5h":
				w.kind = "session"
				label = "Session"
			case "general-weekly":
				label = "Weekly"
			case "video-24h":
				label = "Video 24h"
			case "video-weekly":
				label = "Video 7d"
			default:
				period := w.id
				if period == "weekly" {
					period = "Weekly"
				}
				label = string(labelName) + " · " + period
			}
			r.Windows = append(r.Windows, quota.Window{ID: id, Kind: w.kind, Label: label, UsedPercent: 100 - *w.pct, ResetsAt: reset})
			r.Boosts[id] = boost
		}
	}
	return validate(r)
}
