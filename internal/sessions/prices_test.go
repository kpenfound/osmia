package sessions

import (
	"maps"
	"math"
	"testing"

	"charm.land/catwalk/v3/pkg/catwalk"
	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/agentcore/agent/agenttest"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

func TestOnlyCompleteOpenAIRatesPriceCodexModels(t *testing.T) {
	complete := catwalk.Pricing{Input: 2, CacheHit: 0.1, CacheCreate: 3, Output: 10}
	prices := openAIPrices([]catwalk.Provider{
		{ID: catwalk.InferenceProviderOpenAI, Models: []catwalk.Model{
			{ID: "priced", Pricing: complete},
			{Pricing: complete},
			{ID: "no cache read", Pricing: catwalk.Pricing{Input: 2, CacheCreate: 3, Output: 10}},
			{ID: "no input", Pricing: catwalk.Pricing{CacheHit: 1, Output: 10}},
			{ID: "no output", Pricing: catwalk.Pricing{Input: 2, CacheHit: 1}},
			{ID: "negative", Pricing: catwalk.Pricing{Input: -1, CacheHit: 1, Output: 10}},
			{ID: "infinite", Pricing: catwalk.Pricing{Input: 2, CacheHit: math.Inf(1), Output: 10}},
			{ID: "nan", Pricing: catwalk.Pricing{Input: 2, CacheHit: 1, Output: math.NaN()}},
		}},
		{ID: "other", Models: []catwalk.Model{{ID: "other-model", Pricing: complete}}},
	})
	want := map[string]agent.TokenPrice{"priced": {Input: 2, CachedInput: 0.1, Output: 10}}
	if !maps.Equal(prices, want) {
		t.Fatalf("prices = %v, want %v", prices, want)
	}
}

func TestCodexSessionsUseEmbeddedPricesForExactModelsWithUsage(t *testing.T) {
	spent := &agenttest.Usage{Input: 100_000, CacheRead: 200_000, Output: 50_000}
	for _, test := range []struct {
		model string
		usage *agenttest.Usage
		usd   float64
	}{
		{"gpt-6.3-astra", spent, 2.88},
		{"gpt-6.2-sol", spent, 0.72},
		{"gpt-6-luna", spent, 0.037},
		{"gpt-6.3-astra-unknown", spent, 0},
		{"", spent, 0},
		{"gpt-6.3-astra", nil, 0},
	} {
		t.Run(test.model, func(t *testing.T) {
			host := newHost(t, "codex", agenttest.Turn{ResultText: "Approved.", Usage: test.usage})
			request := host.request("codex", turns.Type{Name: "review-unit", Role: "reviewer"})
			request.Profile.Model = test.model
			result, err := host.runner.Run(t.Context(), request)
			if err != nil {
				t.Fatal(err)
			}
			want := store.Usage{Input: spent.Input, CacheRead: spent.CacheRead, Output: spent.Output, Sessions: 1}
			if test.usage == nil {
				want = store.Usage{Sessions: 1, Unreported: 1}
			}
			if result.CostUSD != test.usd || result.Usage != want {
				t.Fatalf("got %g USD and %+v, want %g USD and %+v", result.CostUSD, result.Usage, test.usd, want)
			}
		})
	}
}
