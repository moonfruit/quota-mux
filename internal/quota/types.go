// Package quota defines T3 Code's HTTP quota protocol, version 1.
package quota

import (
	"context"
	"quota-mux/internal/config"
)

type Window struct {
	ID          string  `json:"id"`
	Kind        string  `json:"kind"`
	Label       string  `json:"label"`
	UsedPercent float64 `json:"usedPercent"`
	ResetsAt    string  `json:"resetsAt,omitempty"`
}
type Account struct {
	ID                 string   `json:"id"`
	Label              string   `json:"label"`
	ProviderInstanceID string   `json:"providerInstanceId,omitempty"`
	Windows            []Window `json:"windows"`
}
type Response struct {
	Version  int       `json:"version"`
	Accounts []Account `json:"accounts"`
}
type Reading struct {
	Windows []Window
	Boosts  map[string]float64
}
type Collector interface {
	Collect(context.Context, config.Source) (Reading, error)
}
