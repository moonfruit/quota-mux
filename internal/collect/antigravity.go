package collect

import "quota-mux/internal/quota"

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
	return validate(r)
}
