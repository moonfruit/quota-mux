package collect

import (
	"cmp"
	"quota-mux/internal/quota"
	"slices"
)

func parseAntigravity(b []byte) (quota.Reading, error) {
	var v struct {
		Status  string `json:"status"`
		Command struct {
			Name string `json:"name"`
			Data struct {
				Groups []struct {
					Name    string `json:"name"`
					Buckets []struct {
						ID        string   `json:"id"`
						Name      string   `json:"name"`
						Window    string   `json:"window"`
						Remaining *float64 `json:"remaining_fraction"`
						Reset     string   `json:"reset_time"`
					} `json:"buckets"`
				} `json:"groups"`
			} `json:"data"`
		} `json:"command"`
	}
	if err := decode(b, &v); err != nil {
		return quota.Reading{}, err
	}
	if v.Status != "SUCCESS" || v.Command.Name != "usage" {
		return quota.Reading{}, ErrBusiness
	}
	r := quota.Reading{}
	for _, g := range v.Command.Data.Groups {
		if !validText(g.Name) || len(g.Buckets) == 0 {
			return quota.Reading{}, ErrInvalidData
		}
		for _, b := range g.Buckets {
			if b.Remaining == nil || *b.Remaining < 0 || *b.Remaining > 1 || !validText(b.Name) {
				return quota.Reading{}, ErrInvalidData
			}
			reset, err := resetString(b.Reset)
			if err != nil {
				return quota.Reading{}, err
			}
			kind := "other"
			switch b.Window {
			case "weekly":
				kind = "weekly"
			case "5h":
				kind = "session"
			case "monthly":
				kind = "monthly"
			}
			r.Windows = append(r.Windows, quota.Window{ID: b.ID, Kind: kind, Label: g.Name + " · " + b.Name, UsedPercent: (1 - *b.Remaining) * 100, ResetsAt: reset})
		}
	}
	ids := []string{"gemini-5h", "gemini-weekly", "3p-5h", "3p-weekly"}
	labels := []string{"Gemini · 5h", "Gemini · Weekly", "Claude · 5h", "Claude · Weekly"}
	for i := range r.Windows {
		if rank := slices.Index(ids, r.Windows[i].ID); rank >= 0 {
			r.Windows[i].Label = labels[rank]
		}
	}
	rank := func(id string) int {
		if i := slices.Index(ids, id); i >= 0 {
			return i
		}
		return len(ids)
	}
	slices.SortStableFunc(r.Windows, func(a, b quota.Window) int { return cmp.Compare(rank(a.ID), rank(b.ID)) })
	return validate(r)
}
