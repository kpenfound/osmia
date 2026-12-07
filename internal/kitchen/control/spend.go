package control

import (
	"context"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/state"
)

// CostEntry retains attribution and producer time for one deduplicated observation.
type CostEntry struct {
	Order state.OrderID `json:"order"`
	Event state.EventID `json:"event"`
	At    time.Time     `json:"at"`
	Cost  state.Cost    `json:"cost"`
}

// Spend separates measured and approximate amounts from unavailable observations.
type Spend struct {
	USD            string `json:"usd"`
	KnownUSD       string `json:"known_usd"`
	ApproximateUSD string `json:"approximate_usd"`
	Unknown        int    `json:"unknown"`
	Observations   int    `json:"observations"`
}

// Sum preserves decimal dollar amounts and treats missing coverage as unavailable.
func Sum(costs []CostEntry) (Spend, error) {
	known, approximate := new(big.Rat), new(big.Rat)
	unknown := 0
	precision := 0
	for _, entry := range costs {
		c := entry.Cost
		if c.USD == nil || c.Coverage == state.Unavailable {
			unknown++
			continue
		}
		if math.IsNaN(*c.USD) || math.IsInf(*c.USD, 0) || *c.USD < 0 {
			return Spend{}, fmt.Errorf("invalid kitchen cost observation %s", entry.Event)
		}
		text := strconv.FormatFloat(*c.USD, 'f', -1, 64)
		if _, fraction, ok := strings.Cut(text, "."); ok {
			precision = max(precision, len(fraction))
		}
		amount, ok := new(big.Rat).SetString(text)
		if !ok {
			return Spend{}, fmt.Errorf("invalid kitchen cost observation %s", entry.Event)
		}
		switch c.Coverage {
		case state.Known:
			known.Add(known, amount)
		case state.Approximate:
			approximate.Add(approximate, amount)
		default:
			unknown++
		}
	}
	return Spend{USD: dollars(new(big.Rat).Add(known, approximate), precision), KnownUSD: dollars(known, precision), ApproximateUSD: dollars(approximate, precision), Unknown: unknown, Observations: len(costs)}, nil
}

func dollars(v *big.Rat, precision int) string {
	if precision == 0 {
		return v.FloatString(0)
	}
	return strings.TrimRight(strings.TrimRight(v.FloatString(precision), "0"), ".")
}

// Reached compares observed spend against an enabled decimal dollar limit.
func (s Spend) Reached(limit string) bool {
	if limit == "" {
		return false
	}
	amount, aok := new(big.Rat).SetString(s.USD)
	ceiling, cok := new(big.Rat).SetString(limit)
	return aok && cok && amount.Cmp(ceiling) >= 0
}

// DailyCosts uses the observation's source time in the service's local-day interval.
func DailyCosts(ctx context.Context, store *state.Store, start, end time.Time) ([]CostEntry, error) {
	entries, err := store.Costs(ctx)
	if err != nil {
		return nil, err
	}
	costs := []CostEntry{}
	for _, e := range entries {
		c := e.Event.Observation.Cost
		at := c.Source.ObservedAt
		if !at.Before(start) && at.Before(end) {
			costs = append(costs, CostEntry{Order: e.Order, Event: e.Event.ID, At: at, Cost: *c})
		}
	}
	return costs, nil
}
