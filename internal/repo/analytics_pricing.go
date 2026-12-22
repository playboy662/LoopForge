package repo

import (
	"agentflow/internal/domain"
)

// AnalyticsPricedRun prices a copy for analytics; raw adapter amounts and persisted Run/Node rows
// remain intact. Missing model/token splits make fallback estimates incomplete.
func AnalyticsPricedRun(run domain.Run) domain.Run {
	if run.IsWorkspace() {
		// Conversation workspaces have no nodes; AddConversationRunUsage
		// prices each turn with its model when it is recorded.
		run.Usage.NativeCosts = run.Usage.CostBreakdown()
		run.Usage.CostUSD = run.Usage.NativeCosts.USD
		if run.Usage.NativeCosts.ConvertedUSD > 0 {
			run.Usage.CostStatus = "unknown"
		}
		return run
	}
	nodes := make(map[string]*domain.NodeRun, len(run.Nodes))
	var input, output, read, write, total int64

	var native domain.NativeCosts
	known, reported := true, true
	for id, original := range run.Nodes {
		if original == nil {
			continue
		}
		node := *original
		// Existing CodeBuddy rows also carry its hardcoded USD-zero placeholder.
		if node.Provider == "codebuddy" && node.Usage.CostStatus == "reported" && node.Usage.CostUSD == 0 {
			node.Usage.CostStatus = ""
		}
		node.Usage = domain.AnalyticsPricedUsage(node.Model, node.Usage, domain.UsageInputIncludesCache(node.Provider, node.Model))
		nodes[id] = &node
		input += node.Usage.InputTokens
		output += node.Usage.OutputTokens
		read += node.Usage.CacheReadTokens
		write += node.Usage.CacheWriteTokens
		total += node.Usage.TotalTokens
		native.Add(node.Usage.CostBreakdown())
		known = known && usageCostKnown(node.Usage)
		reported = reported && node.Usage.CostStatus == "reported"
	}
	u := run.Usage
	if len(nodes) == 0 {
		// A run-level bill remains usable without per-node attribution.
		// Missing attribution prevents estimation, not recognition of a bill.
		if priced := domain.AnalyticsPricedUsage("", u, false); priced.CostStatus == "reported" || u.CostPricingVersion != "" {
			run.Nodes, run.Usage = nodes, priced
			return run
		}
	}
	if input != u.InputTokens || output != u.OutputTokens || read != u.CacheReadTokens || write != u.CacheWriteTokens || total != u.TotalTokens {
		known = false
	}
	if len(nodes) == 0 && (u.CostUSD != 0 || u.ReasoningTokens != 0) {
		known = false
	}
	run.Nodes = nodes
	run.Usage.NativeCosts = native
	run.Usage.CostUSD, run.Usage.CostStatus = native.USD, "unknown"
	run.Usage.CostPricingVersion = domain.AnalyticsPricingVersion
	if known {
		run.Usage.CostStatus = "estimated"
		if reported && len(nodes) > 0 {
			run.Usage.CostStatus = "reported"
		}
	}
	return run
}

func analyticsInsightPricedUsage(u domain.InsightUsage) domain.TokenUsage {
	usage := domain.TokenUsage{InputTokens: u.InputTokens, OutputTokens: u.OutputTokens, TotalTokens: u.InputTokens + u.OutputTokens, CacheReadTokens: u.CacheReadTokens, CacheWriteTokens: u.CacheWriteTokens, ReasoningTokens: u.ReasoningTokens, CostStatus: u.CostStatus}
	if u.CostCNY != nil {
		usage.NativeCosts = domain.NativeCosts{CNY: *u.CostCNY, ReportedCNY: u.CostStatus == "reported", Estimated: u.CostStatus == "estimated"}
		usage.CostPricingVersion = domain.AnalyticsPricingVersion
		return usage
	}
	if u.CostUSD != nil {
		usage.CostUSD = *u.CostUSD
		if u.CostStatus == "estimated" {
			usage.NativeCosts = domain.NativeCosts{USD: *u.CostUSD, Estimated: true}
			usage.CostPricingVersion = domain.AnalyticsPricingVersion
		}
	}
	return domain.AnalyticsPricedUsage(u.Model, usage, true)
}

// Keep the legacy scalar fields currency-specific, including in partial views.
func finalizeNativeCosts(out *domain.AnalyticsSnapshot) {
	s := &out.Summary
	s.CostPricingVersion = domain.AnalyticsPricingVersion
	switch {
	case (s.NativeCosts.CNY > 0 || s.NativeCosts.ReportedCNY) && (s.NativeCosts.USD > 0 || s.NativeCosts.Reported):
		s.CostCurrency = "mixed"
	case s.NativeCosts.CNY > 0 || s.NativeCosts.ReportedCNY:
		s.CostCurrency = "CNY"
	case s.NativeCosts.USD > 0 || s.NativeCosts.Reported:
		s.CostCurrency = "USD"
	default:
		s.CostCurrency = "unknown"
	}
	s.TotalCostUSD, s.TotalCostCNY = s.NativeCosts.USD, s.NativeCosts.CNY
	s.ConversationCostUSD, s.ConversationCostCNY = s.ConversationNativeCosts.USD, s.ConversationNativeCosts.CNY
	s.CostReportedCNY = s.TotalCostCNY
	for i := range out.Trend {
		p := &out.Trend[i]
		p.CostCNY = p.NativeCosts.CNY
		p.ConversationCostCNY = p.ConversationNativeCosts.CNY
	}
	for _, list := range [][]domain.AnalyticsBreakdown{out.Workflows, out.Agents, out.Executors, out.Models, out.Nodes, out.IssueSources, out.Categories} {
		for i := range list {
			b := &list[i]
			b.CostCNY = b.NativeCosts.CNY
			if s.TotalCostUSD > 0 {
				b.CostSharePctUSD = b.CostUSD * 100 / s.TotalCostUSD
			}
			if s.TotalCostCNY > 0 {
				b.CostSharePctCNY = b.CostCNY * 100 / s.TotalCostCNY
			}
			if s.CostCurrency == "mixed" {
				b.CostSharePct = 0
			} else if s.CostCurrency == "CNY" {
				b.CostSharePct = b.CostSharePctCNY
			}
		}
	}
	for i := range out.WeekHour {
		row := &out.WeekHour[i]
		row.CostCNY = row.NativeCosts.CNY
	}
	for i := range out.Deliveries {
		row := &out.Deliveries[i]
		row.CostCNY = row.NativeCosts.CNY
	}
	for i := range out.WorkflowVersions {
		row := &out.WorkflowVersions[i]
		row.CostCNY = row.NativeCosts.CNY
	}
	for i := range out.UserUsage {
		row := &out.UserUsage[i]
		row.CostCNY = row.NativeCosts.CNY
	}
	for i := range out.ProjectUsage {
		row := &out.ProjectUsage[i]
		row.CostCNY = row.NativeCosts.CNY
	}
	for i := range out.RunTraces {
		row := &out.RunTraces[i]
		row.CostCNY = row.NativeCosts.CNY
	}
}
