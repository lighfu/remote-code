package host

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"path/filepath"
	"sync"
	"time"
)

const fxEndpoint = "https://open.er-api.com/v6/latest/USD"
const fxLifetime = 12 * time.Hour

type fxQuote struct {
	Rate  float64            `json:"rate"`
	Rates map[string]float64 `json:"rates,omitempty"`
	At    time.Time          `json:"at"`
}

type fxRates struct {
	mu    sync.RWMutex
	quote fxQuote
}

func fxValidRate(rate float64) bool {
	return rate > 0 && !math.IsInf(rate, 0)
}

func (f *fxRates) restore(data string) {
	saved, err := readJSONFile[fxQuote](filepath.Join(data, "fx-usdjpy.json"))
	if err == nil && fxValidRate(saved.Rate) && !saved.At.IsZero() && !saved.At.After(time.Now()) {
		f.quote = saved
	}
}

// Read the legacy JPY number and the rates table from the same quote.
func (f *fxRates) usdSnapshot(fallback float64) (float64, map[string]float64) {
	f.mu.RLock()
	quote := f.quote
	f.mu.RUnlock()
	if quote.Rate > 0 {
		fallback = quote.Rate
	}
	if len(quote.Rates) != 0 {
		return fallback, quote.Rates
	}
	// Older caches contain only a JPY quote.
	rates := map[string]float64{"USD": 1}
	if fxValidRate(quote.Rate) {
		rates["JPY"] = quote.Rate
	}
	return fallback, rates
}

func (f *fxRates) refreshLoop(ctx context.Context, data string) {
	for ctx.Err() == nil {
		delay := time.Until(f.quote.At.Add(fxLifetime))
		if delay <= 0 || len(f.quote.Rates) == 0 {
			probe, cancel := context.WithTimeout(ctx, 10*time.Second)
			rates, err := fetchUSDRates(probe, fxEndpoint)
			cancel()
			delay = 5 * time.Minute
			if err == nil {
				quote := fxQuote{Rate: rates["JPY"], Rates: rates, At: time.Now()}
				f.mu.Lock()
				f.quote = quote
				f.mu.Unlock()
				_ = atomicJSON(filepath.Join(data, "fx-usdjpy.json"), quote)
				delay = fxLifetime
			}
		}
		if !waitForRetry(ctx, delay) {
			return
		}
	}
}

func fetchUSDRates(ctx context.Context, endpoint string) (map[string]float64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var payload struct {
		Base  string `json:"base_code"`
		Rates map[string]float64
	}
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&payload) != nil ||
		(payload.Base != "" && payload.Base != "USD") || !fxValidRate(payload.Rates["JPY"]) {
		return nil, errors.New("USD exchange rates unavailable")
	}
	for code, rate := range payload.Rates {
		if len(code) != 3 || !fxValidRate(rate) {
			delete(payload.Rates, code)
		}
	}
	payload.Rates["USD"] = 1
	return payload.Rates, nil
}
