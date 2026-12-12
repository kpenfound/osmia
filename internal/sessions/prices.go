package sessions

import (
	"math"
	"sync"

	"charm.land/catwalk/v3/pkg/catwalk"
	"charm.land/catwalk/v3/pkg/embedded"
	"github.com/kpenfound/agentcore/agent"
)

var codexPrices = sync.OnceValue(func() map[string]agent.TokenPrice {
	return openAIPrices(embedded.GetAll())
})

func openAIPrices(providers []catwalk.Provider) map[string]agent.TokenPrice {
	prices := make(map[string]agent.TokenPrice)
	for _, provider := range providers {
		if provider.ID != catwalk.InferenceProviderOpenAI {
			continue
		}
		for _, model := range provider.Models {
			rate := model.Pricing
			if model.ID == "" || !validRate(rate.Input) || !validRate(rate.CacheHit) || !validRate(rate.Output) {
				continue
			}
			prices[model.ID] = agent.TokenPrice{Input: rate.Input, CachedInput: rate.CacheHit, Output: rate.Output}
		}
	}
	return prices
}

func validRate(rate float64) bool {
	return rate > 0 && rate <= math.MaxFloat64
}
