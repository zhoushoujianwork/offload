package history

const (
	agyBackend             = "agy"
	agyUsageSourcePrompt   = "agy_acp_prompt"
	agyCostBasis           = "api_baseline"
	agyModelSourceNative   = "native_acp"
	agyGemini4NeonModel    = "gemini-4-neon"
	agyPricingTierStandard = "standard"
	agyGemini4NeonSource   = "https://aistudio.google.com/docs/pricing#gemini-4-neon"
	agyGemini4NeonDate     = "2026-12-11"
	agyGemini4NeonAssump   = "API-equivalent standard-tier baseline assuming selected gemini-4-neon rates apply to aggregate turn tokens (output includes thought tokens; explicit caching unsupported); underlying model mix, tool surcharges, and subscription charges are not established."
)

// EstimateAgyCost applies the documented Gemini 4 Neon standard-tier API-equivalent
// baseline to an Antigravity ACP run record. It never represents an actual subscription
// or tool charge.
func EstimateAgyCost(r *Record) {
	if r == nil || r.Backend != agyBackend {
		return
	}
	if r.Salvaged || r.Status != "ok" {
		r.CostUnavailable = firstCostReason(r.CostUnavailable, "reference rates require a completed ok Antigravity run")
		return
	}
	if r.UsageSource != agyUsageSourcePrompt || r.UsageScope != "run" {
		r.CostUnavailable = firstCostReason(r.CostUnavailable, "reference rates require run-scoped agy_acp_prompt usage")
		return
	}
	if r.Usage == nil || !r.Usage.Valid() {
		r.CostUnavailable = firstCostReason(r.CostUnavailable, "reference rates require valid token usage")
		return
	}
	if r.Usage.CacheWrite != 0 {
		r.CostUnavailable = firstCostReason(r.CostUnavailable, "explicit cache write pricing is unsupported for gemini-4-neon")
		return
	}
	if r.ModelSource != agyModelSourceNative || r.ModelUnavailable != "" || r.ObservedModel != agyGemini4NeonModel || r.Model != agyGemini4NeonModel {
		r.CostUnavailable = firstCostReason(r.CostUnavailable, "reference rates require native-observed gemini-4-neon model")
		return
	}
	if r.ServiceTier != "" && r.ServiceTier != agyPricingTierStandard {
		r.CostUnavailable = firstCostReason(r.CostUnavailable, "reference rates support only standard tier for gemini-4-neon")
		return
	}
	p := &PricingSnapshot{
		Model:       agyGemini4NeonModel,
		Tier:        agyPricingTierStandard,
		Currency:    "USD",
		PerTokens:   1000000,
		Input:       3,
		Cached:      0.15,
		CacheWrite:  0,
		Output:      15,
		Source:      agyGemini4NeonSource,
		Date:        agyGemini4NeonDate,
		Assumptions: agyGemini4NeonAssump,
	}
	u := r.Usage
	cost := (float64(u.Input-u.Cached)*p.Input + float64(u.Cached)*p.Cached + float64(u.Output)*p.Output) / float64(p.PerTokens)
	if !ValidCost(cost) {
		return
	}
	r.Pricing, r.CostUSD, r.CostIsEstimate = p, &cost, true
	r.CostBasis = agyCostBasis
	r.CostUnavailable, r.CostNote = "", ""
}

func trustedAgyCost(r Record) bool {
	if r.Backend != agyBackend || r.UsageSource != agyUsageSourcePrompt || r.UsageScope != "run" || r.CostBasis != agyCostBasis {
		return false
	}
	p := r.Pricing
	if p == nil || r.Model == "" || p.Model != r.Model || p.Tier == "" || p.Currency != "USD" || p.PerTokens <= 0 ||
		p.Source == "" || p.Date == "" || p.Assumptions == "" {
		return false
	}
	return ValidCost(p.Input) && ValidCost(p.Cached) && ValidCost(p.CacheWrite) && ValidCost(p.Output)
}
