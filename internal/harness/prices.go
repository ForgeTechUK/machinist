package harness

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// PricesEnv holds the model prices of a harness that reports tokens but no
// cost (agy), as JSON on a runner's `env` list: an object keyed by model name,
// each with the dollars per million input, cached-input and output tokens,
//
//	{"gemini-4-neon": {"input": 1.25, "cached_input": 0.31, "output": 10}}
//
// A model's effort suffix (-low, -medium, -high, -xhigh) is not part of its key.
const PricesEnv = "MACHINIST_PRICES"

// Price is what a model costs per million tokens, in dollars.
type Price struct {
	Input       float64 `json:"input"`
	CachedInput float64 `json:"cached_input"`
	Output      float64 `json:"output"`
}

// Prices maps a model name, effort suffix stripped, to its price.
type Prices map[string]Price

// ParsePrices reads the JSON of PricesEnv. Empty text is no prices.
func ParsePrices(text string) (Prices, error) {
	if strings.TrimSpace(text) == "" {
		return nil, nil
	}
	var prices Prices
	if err := json.Unmarshal([]byte(text), &prices); err != nil {
		return nil, fmt.Errorf("%s: %w", PricesEnv, err)
	}
	for model, price := range prices {
		if price.Input < 0 || price.CachedInput < 0 || price.Output < 0 {
			return nil, fmt.Errorf("%s: %s has a negative price", PricesEnv, model)
		}
	}
	return prices, nil
}

var effortSuffixes = []string{"-xhigh", "-high", "-medium", "-low"}

// BaseModel is a model name without its effort suffix.
func BaseModel(model string) string {
	for _, suffix := range effortSuffixes {
		if trimmed, ok := strings.CutSuffix(model, suffix); ok {
			return trimmed
		}
	}
	return model
}

// Cost is what tokens cost on model, and whether the model has a price.
// Tokens are counted apart: input excludes the cached ones.
func (p Prices) Cost(model string, input, cached, output int64) (float64, bool) {
	price, ok := p[BaseModel(model)]
	if !ok {
		return 0, false
	}
	return (float64(input)*price.Input + float64(cached)*price.CachedInput + float64(output)*price.Output) / 1e6, true
}

// pricesFromEnv reads PricesEnv; a malformed value is no prices, and the
// error is for the step's log.
func pricesFromEnv() (Prices, error) { return ParsePrices(os.Getenv(PricesEnv)) }
