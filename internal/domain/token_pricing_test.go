package domain

import (
	"math"
	"testing"
)

func TestAnalyticsTokenPricing(t *testing.T) {
	for _, tc := range []struct {
		name, model string
		usage       TokenUsage
		inclusive   bool
		amount      float64
		known       bool
	}{
		{"Claude native excludes caches", "claude-opus-4.6-1m", TokenUsage{InputTokens: 1e6, OutputTokens: 1e6, CacheReadTokens: 1e6, CacheWriteTokens: 1e6}, false, (5 + 25 + .5 + 6.25), true},
		{"inclusive input does not double charge cache", "claude-sonnet-4-6", TokenUsage{InputTokens: 1e6, OutputTokens: 1e6, CacheReadTokens: 5e5}, true, (1.5 + .15 + 15), true},
		{"reported amount precedes public CNY price", "glm-5.3-flash-ioa", TokenUsage{InputTokens: 1e6, OutputTokens: 1e6, CostUSD: .001, CostStatus: "reported"}, false, .001, true},
		{"unreported amount uses public CNY price", "glm-5.3-flash-ioa", TokenUsage{InputTokens: 1e6, OutputTokens: 1e6, CostUSD: .001}, false, 3.6, true},
		{"reported zero stays zero", "claude-opus-4-6", TokenUsage{InputTokens: 1e6, OutputTokens: 1e6, CostStatus: "reported"}, false, 0, true},
		{"reported amount needs neither model nor tokens", "", TokenUsage{CostUSD: .5, CostStatus: "reported"}, false, .5, true},
		{"invalid reported amount falls back to public price", "glm-5.3-flash", TokenUsage{InputTokens: 1e6, OutputTokens: 1e6, CostUSD: -1, CostStatus: "reported"}, false, 3.6, true},
		{"nonfinite report cannot poison totals", "glm-5.3-flash", TokenUsage{InputTokens: 1e6, OutputTokens: 1e6, CostUSD: math.Inf(1), CostStatus: "reported"}, false, 3.6, true},
		{"adapter estimate is replaced by public fallback", "glm-5.3-flash", TokenUsage{InputTokens: 1e6, OutputTokens: 1e6, CostUSD: .001, CostStatus: "estimated"}, false, 3.6, true},
		{"DeepSeek RMB input includes cache in OpenAI shape", "deepseek-v4-pro-ioa", TokenUsage{InputTokens: 1e6, CacheReadTokens: 5e5, OutputTokens: 1e6}, true, 4.5 + .15 + 27, true},
		{"USD public price stays in dollars", "gpt-5.3-codex", TokenUsage{InputTokens: 1e6, OutputTokens: 1e6, CacheReadTokens: 5e5, ReasoningTokens: 5e5}, true, (.875 + .0875 + 14), true},
		{"HY preserves reported amount", "hy-2.0", TokenUsage{InputTokens: 1e6, CostUSD: .001, CostStatus: "reported"}, false, .001, true},
		{"HY explicit free", "hy-2.0", TokenUsage{InputTokens: 1e6, CostStatus: "reported"}, false, 0, true},
		{"HY without reported amount is free", "hy-2.0", TokenUsage{InputTokens: 1e6}, false, 0, true},
		{"unknown model with reported amount is known", "unknown-model", TokenUsage{InputTokens: 1e6, CostUSD: .001, CostStatus: "reported"}, false, .001, true},
		{"unknown model without reported amount is unknown", "unknown-model", TokenUsage{InputTokens: 1e6}, false, 0, false},
		{"total alone cannot determine input output", "glm-5.3", TokenUsage{TotalTokens: 1e6}, false, 0, false},
		{"invalid inclusive cache", "gpt-5.4", TokenUsage{InputTokens: 10, CacheReadTokens: 11}, true, 0, false},
		{"inclusive usage without a prompt count prices its cache", "gpt-5.4", TokenUsage{CacheReadTokens: 1e6}, true, .25, true},
		{"Kimi K3.1 Pro TokenHub RMB price", "kimi-k3.1-pro", TokenUsage{InputTokens: 1e6, OutputTokens: 1e6, CacheReadTokens: 1e6, CacheWriteTokens: 1e6}, false, 13 + 68 + 1.3 + 13, true},
		{"MiMo V2.6 Pro RMB price", "mimo-v2.6-pro", TokenUsage{InputTokens: 1e6, OutputTokens: 1e6, CacheReadTokens: 1e6}, false, 3 + 6 + .025, true},
		{"custom-local uses vendor public price", "custom-local:deepseek-v4-flash", TokenUsage{InputTokens: 1e6, OutputTokens: 1e6}, false, 2 + 8, true},
		{"CodeBuddy Hy3 is free", "hy3-ioa", TokenUsage{InputTokens: 1e6}, false, 0, true},
		{"CodeBuddy Hy4 is free", "hy4std", TokenUsage{InputTokens: 1e6, OutputTokens: 1e6}, false, 0, true},
		{"Hy4 preview preserves reported amount", "hy4-preview-ioa", TokenUsage{InputTokens: 1e6, CostUSD: .001, CostStatus: "reported"}, false, .001, true},
		{"no model call", "", TokenUsage{}, false, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := AnalyticsPricedUsage(tc.model, tc.usage, tc.inclusive)
			actual := got.CostUSD
			if got.NativeCosts.CNY > 0 {
				if got.CostUSD != 0 {
					t.Fatal("CNY also counted as USD")
				}
				actual = got.NativeCosts.CNY
			}
			if math.Abs(actual-tc.amount) > 1e-8 || (got.CostStatus != "unknown") != tc.known {
				t.Fatalf("priced=%+v native=%g; want %g known=%v", got, actual, tc.amount, tc.known)
			}
		})
	}
}

func TestUsageInputIncludesCacheFollowsTheCLI(t *testing.T) {
	for _, tc := range []struct {
		engine, model string
		want          bool
	}{
		{"codex", "gpt-5.5", true},
		{"openai", "o-series", true},
		{"codebuddy", "deepseek-v4.1-flash", true},
		{" CodeBuddy ", "claude-sonnet-4-6", true},
		{"claude-code", "claude-sonnet-4-6", false},
		{"claude-code", "gpt-5.5", false},
		{"opencode", "glm-5.3-flash", false},
		{"cursor", "grok-4.7", false},
		{"opencode", "gpt-5.4", true},
		{"", "gpt-5.4", true},
		{"", "claude-sonnet-4-6", false},
	} {
		if got := UsageInputIncludesCache(tc.engine, tc.model); got != tc.want {
			t.Errorf("UsageInputIncludesCache(%q, %q) = %v, want %v", tc.engine, tc.model, got, tc.want)
		}
	}
}

func TestNativeHistoryIsNeverReverseConverted(t *testing.T) {
	legacy := TokenUsage{InputTokens: 1000000, CostStatus: "estimated", CostUSD: 5, CostPricingVersion: "reported-first-2026-11-22"}
	got := AnalyticsPricedUsage("glm-5.3-flash", legacy, false)
	if got.CostUSD != 0 || got.NativeCosts.CNY != 0 || got.NativeCosts.USD != 0 || got.NativeCosts.ConvertedUSD != 5 || got.CostStatus != "unknown" || legacy.CostUSD != 5 {
		t.Fatalf("legacy bill %+v", got)
	}
	legacy.NativeCosts = NativeCosts{USD: 1.2, CNY: 3.4, Estimated: true}
	got = AnalyticsPricedUsage("glm-5.3-flash", legacy, false)
	if got.CostUSD != 1.2 || got.NativeCosts != legacy.NativeCosts {
		t.Fatalf("lost original amounts %+v", got)
	}
}
