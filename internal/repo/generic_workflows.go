package repo

import (
	"slices"

	"agentflow/internal/domain"
)

const (
	GenericFullDeliveryWorkflowID = "generic-full-delivery"
	DeliveryProductID             = GenericFullDeliveryWorkflowID + "-product"
	DeliveryArchitectureID        = GenericFullDeliveryWorkflowID + "-architecture"
	DeliveryDevelopmentID         = GenericFullDeliveryWorkflowID + "-development"
	DeliveryTestingTemplateID     = GenericFullDeliveryWorkflowID + "-testing"
	DeliveryAcceptanceID          = GenericFullDeliveryWorkflowID + "-delivery"
)

func IsFullDelivery(w domain.WorkflowDefinition) bool {
	return w.Generic && w.ID == GenericFullDeliveryWorkflowID || slices.Contains(w.Tags, "generic-source:"+GenericFullDeliveryWorkflowID)
}

func IsDeliveryStage(id string) bool {
	switch id {
	case DeliveryProductID, DeliveryArchitectureID, DeliveryDevelopmentID, DeliveryTestingTemplateID, DeliveryAcceptanceID:
		return true
	}
	return false
}

func isLegacyDelivery(id string) bool {
	switch id {
	case GenericBackendDeliveryWorkflowID, GenericProductDeliveryWorkflowID, GenericFrontendDeliveryWorkflowID, issueFixWorkflowID:
		return true
	}
	return false
}

// GenericBackendDeliveryWorkflowID is the stable identifier of the platform
// backend delivery LOOP stored in generic_templates.
const GenericBackendDeliveryWorkflowID = "generic-backend-delivery"

// GenericDockerSandboxID is the platform docker sandbox the generic backend
// LOOP binds to. It is a catalog row (not part of the template blob), seeded
// by migrations/seed/001_public_catalog.sql.
const GenericDockerSandboxID = "generic-docker"

// Role identifiers used by the stored LoopForge backend template. Cloning a
// generic template copies these roles into the target project.
const (
	GenericAgentRequirement = "loopforge-requirement"
	GenericAgentDesign      = "loopforge-design"
	GenericAgentImplement   = "loopforge-implement"
	GenericAgentReview      = "loopforge-review"
	GenericAgentTest        = "loopforge-test"
	GenericAgentMR          = "loopforge-mr"
	GenericAgentSummary     = "loopforge-summary"
)

// Requirement keys a generic template may declare. Studio maps them onto live
// checks (personal credentials, project MCP installs) so users learn about the
// dependency before the first run.
const (
	RequirementGongfengGitToken = "gongfeng-git-token"
	RequirementGongfengMCP      = "gongfeng-mcp"
	RequirementTAPDMCP          = "tapd-mcp"
)

// Product and frontend harness templates share the same generic_templates
// table as the LoopForge backend LOOP.
const (
	GenericProductDeliveryWorkflowID  = "generic-product-delivery"
	GenericFrontendDeliveryWorkflowID = "generic-frontend-delivery"
)

const (
	GenericAgentProductPRD        = "product-prd"
	GenericAgentProductDemo       = "product-demo"
	GenericAgentProductHandoff    = "product-handoff"
	GenericAgentProductAcceptance = "product-acceptance"
	GenericAgentProductTAPD       = "product-tapd"
	GenericAgentProductSummary    = "product-summary"

	GenericAgentFrontendShape   = "frontend-shape"
	GenericAgentFrontendDesign  = "frontend-design"
	GenericAgentFrontendBuild   = "frontend-build"
	GenericAgentFrontendReview  = "frontend-review"
	GenericAgentFrontendVerify  = "frontend-verify"
	GenericAgentFrontendMR      = "frontend-mr"
	GenericAgentFrontendArchive = "frontend-archive"
)

// Template-owned rule ids. These are cloned into the adopting project and
// referenced by the template roles.
const (
	GenericRuleCore           = "loopforge-core"
	GenericRuleBackendProfile = "loopforge-backend-profile"
)

// Template-owned skill ids, one per LoopForge stage capability.
const (
	GenericSkillClarifyRequirements = "loopforge-clarify-requirements"
	GenericSkillBrainstorming       = "loopforge-brainstorming"
	GenericSkillTechDesign          = "loopforge-tech-design"
	GenericSkillWritingPlans        = "loopforge-writing-plans"
	GenericSkillKnowledgeDistill    = "loopforge-knowledge-distillation"
)

// GenericTemplate bundles a project-independent LOOP with the roles it needs.
// Rows live in generic_templates; the engine resolves them through the same
// Workflow/Agent catalog lookups as a custom LOOP. The Generic flag on the
// workflow payload is only a marker for listing and clone/edit policy.
type GenericTemplate struct {
	// SkillFiles keeps the complete template-owned binary snapshot. Older
	// templates omit it and retain their existing text-only copy behavior.
	SkillFiles map[string][]SkillFileInput `json:",omitempty"`
	Workflow   domain.WorkflowDefinition
	Agents     []domain.AgentDefinition
	Rules      []domain.RuleDefinition
	Skills     []domain.SkillDefinition
	// Sandboxes are template-owned recipes, copied with the same dependency
	// closure as roles and skills rather than installed into a project by ID.
	Sandboxes []domain.SandboxProfile `json:",omitempty"`
	// VerdictGateSeedVersion is retained so stored blobs keep decoding.
	VerdictGateSeedVersion int
	// PlaybookSeedVersion is retained so stored blobs keep decoding.
	PlaybookSeedVersion int
}
