package rates

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"time"

	"github.com/aiseeq/akit/v2/models"
)

// A provider may charge its models against the limit by prices of its own, not in proportion to the API ones. One rate
// for all its models is then wrong for each of them, and weights.tsv beside rates.tsv gives the share by model. Its
// columns: valid_from, provider, model — the exact id, or anyModel for the ones not measured —, week_pct_per_usd, and
// rough, not empty for a preliminary number. As in rates.tsv, the latest row of a model counts.
const (
	weightsFile = "weights.tsv"
	anyModel    = "*"
)

// Weight is the part of a week a model takes for its API price.
type Weight struct {
	Pct       float64 // percent of a week of a $100 plan for $1 of API prices
	Rough     bool    // measured on little data, or not at all: the weight of anyModel
	Own       bool    // the row names the model, it is not the one of anyModel
	ValidFrom time.Time
	Line      int
}

// Weights is weights.tsv; the zero value has no provider.
type Weights struct {
	Path   string
	models map[string]map[string]Weight // by provider and model
}

// WeightsPath is the file of the weights that belongs to a file of rates.
func WeightsPath(ratesPath string) string { return filepath.Join(filepath.Dir(ratesPath), weightsFile) }

// ReadWeights reads the rows of path valid at now. Every number is checked: a wrong one is an error with its place, and
// so is a provider without a row for anyModel.
func ReadWeights(path string, now time.Time) (Weights, error) {
	table, err := Read(path, now)
	if err != nil {
		return Weights{}, fmt.Errorf("weights of models: %w", err)
	}
	for _, name := range []string{"model", "week_pct_per_usd", "rough"} {
		if !table.HasColumn(name) {
			return Weights{}, fmt.Errorf("%s: header missing %s", path, name)
		}
	}
	w := Weights{Path: path, models: map[string]map[string]Weight{}}
	for i := range table.Rows {
		row := &table.Rows[i]
		model, _ := row.Cell("model")
		value, _ := row.Cell("week_pct_per_usd")
		rough, _ := row.Cell("rough")
		if model == "" {
			return Weights{}, fmt.Errorf("%s:%d:model: empty", path, row.Line)
		}
		pct, err := rateNumber(path, row.Line, "week_pct_per_usd", value)
		if err != nil {
			return Weights{}, err
		}
		of := w.models[row.Provider]
		if of == nil {
			of = map[string]Weight{}
			w.models[row.Provider] = of
		}
		if last, ok := of[model]; ok && last.ValidFrom.After(row.ValidFrom) {
			continue
		}
		of[model] = Weight{Pct: pct, Rough: rough != "" || model == anyModel, Own: model != anyModel, ValidFrom: row.ValidFrom, Line: row.Line}
	}
	for _, provider := range slices.Sorted(maps.Keys(w.models)) {
		if _, ok := w.models[provider][anyModel]; !ok {
			return Weights{}, fmt.Errorf("%s: provider %s has no row for the model %s", path, provider, anyModel)
		}
	}
	return w, nil
}

// Of is the weight of a model of the provider, its id with or without the prefix of the provider. ok is false for a
// provider without weights: its rate in rates.tsv holds for all its models.
func (w Weights) Of(provider, model string) (weight Weight, ok bool) {
	of, ok := w.models[provider]
	if !ok {
		return Weight{}, false
	}
	if own, ok := of[models.Normalize(model)]; ok {
		return own, true
	}
	return of[anyModel], true
}

// Largest is the greatest weight among the models of the provider: no call of it takes more for its price.
func (w Weights) Largest(provider string) (pct float64, ok bool) {
	of, ok := w.models[provider]
	for _, weight := range of {
		pct = max(pct, weight.Pct)
	}
	return pct, ok
}

// Measured is the date of the newest row of the provider.
func (w Weights) Measured(provider string) (date time.Time, ok bool) {
	of, ok := w.models[provider]
	for _, weight := range of {
		if weight.ValidFrom.After(date) {
			date = weight.ValidFrom
		}
	}
	return date, ok
}
