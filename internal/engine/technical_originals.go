package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"agentflow/internal/domain"
)

const technicalGate = "technical-approval"
const technicalKind = "technical-originals"
const caseOriginalKind = "case-originals-v2"

var errTechnical = errors.New("本轮技术原件、产品依据或审核版本不一致")

func technicalOriginals(w domain.WorkflowDefinition) bool {
	return slices.Contains(w.Tags, "technical-originals-v1")
}

func technicalConsumer(w domain.WorkflowDefinition) string {
	return workflowTag(w, "approved-technical-v1:")
}

func originalCasesV2(w domain.WorkflowDefinition) bool {
	return slices.Contains(w.Tags, "cases-originals-v2")
}

// Input artifacts are frozen by admission, including their source digest.
func originalInput(r domain.Run, name string) (domain.Artifact, error) {
	var found domain.Artifact
	for _, a := range r.Artifacts {
		if a.NodeID != deliveryInputNode || a.Name != name {
			continue
		}
		if found.ID != "" || a.ID == "" || a.RunID != r.ID || a.Attempt != 0 || a.Stale || a.RepositoryDir != "" || a.Size != int64(len(a.Content)) || sha256Hex([]byte(a.Content)) != a.SHA256 {
			return found, errTechnical
		}
		found = a
	}
	if found.ID == "" {
		return found, errTechnical
	}
	return found, nil
}

// The canonical digest matches the JSON used by the original producer.
func canonicalJSON(v any) []byte {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&value) != nil {
		return nil
	}
	var b bytes.Buffer
	var write func(any)
	write = func(value any) {
		switch item := value.(type) {
		case map[string]any:
			keys := make([]string, 0, len(item))
			for key := range item {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			b.WriteByte('{')
			for i, key := range keys {
				if i > 0 {
					b.WriteByte(',')
				}
				write(key)
				b.WriteByte(':')
				write(item[key])
			}
			b.WriteByte('}')
		case []any:
			b.WriteByte('[')
			for i, child := range item {
				if i > 0 {
					b.WriteByte(',')
				}
				write(child)
			}
			b.WriteByte(']')
		case string:
			b.WriteByte('"')
			for _, r := range item {
				switch r {
				case '"', '\\':
					b.WriteByte('\\')
					b.WriteRune(r)
				case '\b':
					b.WriteString(`\b`)
				case '\f':
					b.WriteString(`\f`)
				case '\n':
					b.WriteString(`\n`)
				case '\r':
					b.WriteString(`\r`)
				case '\t':
					b.WriteString(`\t`)
				default:
					if r < 32 {
						fmt.Fprintf(&b, `\u%04x`, r)
					} else {
						b.WriteRune(r)
					}
				}
			}
			b.WriteByte('"')
		case json.Number:
			text := item.String()
			if strings.ContainsAny(text, ".eE") {
				number, _ := item.Float64()
				format := byte('f')
				if abs := math.Abs(number); abs != 0 && (abs < 1e-4 || abs >= 1e16) {
					format = 'e'
				}
				text = strconv.FormatFloat(number, format, -1, 64)
				if !strings.ContainsAny(text, ".e") {
					text += ".0"
				}
			}
			b.WriteString(text)
		default:
			encoded, _ := json.Marshal(item)
			b.Write(encoded)
		}
	}
	write(value)
	return b.Bytes()
}

func originalEvidence(a domain.Artifact) (map[string]any, error) {
	var value map[string]any
	decoder := json.NewDecoder(strings.NewReader(a.Content))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil || value == nil {
		return nil, errTechnical
	}
	// Reject trailing JSON just as json.Unmarshal does.
	if !json.Valid([]byte(a.Content)) {
		return nil, errTechnical
	}
	return value, nil
}

func nonemptyText(value any) bool {
	text, ok := value.(string)
	return ok && strings.TrimSpace(text) != ""
}

func evidenceStrings(value any, allowEmpty bool) ([]string, bool) {
	items, ok := value.([]any)
	if !ok || !allowEmpty && len(items) == 0 {
		return nil, false
	}
	result := make([]string, 0, len(items))
	for _, item := range items {
		if !nonemptyText(item) {
			return nil, false
		}
		result = append(result, item.(string))
	}
	return result, true
}

func reviewedStageBatch(r domain.Run, gate, kind string, files []domain.Artifact) (*domain.ReviewBatch, error) {
	n := r.Nodes[gate]
	if n == nil || n.Attempt < 1 || reviewNode(r.WorkflowSnapshot, gate).Type != "approval" || r.ID == "" || r.IsWorkspace() || alignOnlyRun(r) || r.ExecutionContext.IsEvolutionReplay() {
		return nil, errTechnical
	}
	b := &domain.ReviewBatch{Kind: kind}
	keys := []any{r.ID, r.WorkflowID, r.WorkflowSnapshot.ProjectID, r.ExecutionContext.ProjectID, r.ExecutionContext.IssueID, r.ExecutionContext.ParentRunID, workspaceRunID(r), n.Attempt, r.ExecutionContext.ProductRunID, r.ExecutionContext.ProductReviewDigest}
	definition := reviewNode(r.WorkflowSnapshot, gate)
	if len(definition.ReviewDocuments) > 0 {
		outputs, err := domain.ReviewDocumentOutputs(r.WorkflowSnapshot, definition)
		if err != nil {
			return nil, errTechnical
		}
		// Preserve existing approved digests when the optional field is absent.
		keys = append(keys, definition.ReviewDocuments, outputs)
	}
	for _, a := range files {
		b.Files = append(b.Files, domain.ReviewFile{ID: a.ID, SHA256: a.SHA256})
		keys = append(keys, a.NodeID, a.Attempt, a.ID, a.SHA256)
	}
	b.Digest = sha256Hex(canonicalJSON(keys))
	return b, nil
}

func technicalReceipt(r domain.Run) ([]domain.Artifact, *domain.ReviewBatch, error) {
	w := r.WorkflowSnapshot
	if !technicalOriginals(w) || w.Generic || w.Shared || w.ID != r.WorkflowID || w.ProjectID == "" || w.ProjectID != r.ExecutionContext.ProjectID || reviewNode(w, technicalGate).ReviewSource != "technical" || !ancestors(w, technicalGate)["technical"] || !ancestors(w, "technical")["database"] {
		return nil, nil, errTechnical
	}
	design, err := currentFile(r, "database", "database-design", ".loopforge-delivery/draft/dba/表设计.md", "text/markdown")
	if err != nil || strings.TrimSpace(design.Content) == "" {
		return nil, nil, errTechnical
	}
	db, err := currentFile(r, "database", "database-evidence", ".loopforge-delivery/draft/dba/evidence.json", "application/json")
	if err != nil {
		return nil, nil, errTechnical
	}
	technical, err := currentFile(r, "technical", "technical-evidence", ".loopforge-delivery/draft/tech/evidence.json", "application/json")
	if err != nil {
		return nil, nil, errTechnical
	}
	d, err := originalEvidence(db)
	if err != nil {
		return nil, nil, err
	}
	t, err := originalEvidence(technical)
	if err != nil {
		return nil, nil, err
	}
	flow, err := originalInput(r, "flow")
	if err != nil {
		return nil, nil, err
	}
	f, err := originalEvidence(flow)
	if err != nil || !nonemptyText(f["flowId"]) {
		return nil, nil, errTechnical
	}
	product, err := originalInput(r, "product")
	if err != nil || r.ExecutionContext.ProductRunID == "" || r.ExecutionContext.ProductReviewDigest == "" {
		return nil, nil, errTechnical
	}
	changes, ok := d["changesRequired"].(bool)
	if !ok || d["flowId"] != f["flowId"] || t["flowId"] != f["flowId"] || d["status"] != "ready" || t["status"] != "ready" || d["productDigest"] != product.SHA256 || t["productDigest"] != product.SHA256 {
		return nil, nil, errTechnical
	}
	files := []domain.Artifact{design}
	documents := map[string]any{"database-design": design.Content}
	if changes {
		for _, key := range []string{"engine", "version", "design", "rollback"} {
			if !nonemptyText(d[key]) {
				return nil, nil, errTechnical
			}
		}
		ddl, err := currentFile(r, "database", "database-ddl", ".loopforge-delivery/draft/dba/建表.sql", "text/plain")
		if err != nil || strings.TrimSpace(ddl.Content) == "" || strings.Contains(ddl.Content, "```") {
			return nil, nil, errTechnical
		}
		documents["database-ddl"] = ddl.Content
		files = append(files, ddl)
	} else {
		if !nonemptyText(d["reason"]) {
			return nil, nil, errTechnical
		}
		for _, a := range r.Artifacts {
			if a.NodeID == "database" && a.Name == "database-ddl" && a.Attempt == r.Nodes["database"].Attempt && !a.Stale {
				return nil, nil, errTechnical
			}
		}
	}
	digest := sha256Hex(canonicalJSON(map[string]any{"evidence": d, "documents": documents}))
	productEvidence, err := originalInput(r, "product-evidence")
	if err != nil {
		return nil, nil, errTechnical
	}
	approvedProduct, err := originalEvidence(productEvidence)
	if err != nil || t["databaseDigest"] != digest || validateTechnicalEvidenceForMode(t, r.ExecutionContext.DeliveryMode) != nil || validateTechnicalCoverage(t, approvedProduct) != nil {
		return nil, nil, errTechnical
	}
	files = append(files, db, technical)
	files, err = stageDocumentFiles(r, technicalGate, files, !changes)
	if err != nil {
		return nil, nil, err
	}
	batch, err := reviewedStageBatch(r, technicalGate, technicalKind, files)
	if batch != nil {
		batch.NoDatabaseChange = !changes
	}
	return files, batch, err
}

// The complete evidence manifest stays authoritative. Display selections add
// original bytes to that same receipt, without creating a second package.
func stageDocumentSpecs(r domain.Run, gate string, specs []productFile, noDatabaseChange bool) ([]productFile, error) {
	n := reviewNode(r.WorkflowSnapshot, gate)
	outputs, err := domain.ReviewDocumentOutputs(r.WorkflowSnapshot, n)
	if err != nil {
		return nil, errTechnical
	}
	selected := 0
	for i, output := range outputs {
		ref := n.ReviewDocuments[i]
		if noDatabaseChange && gate == technicalGate && ref.NodeID == "database" && ref.Name == "database-ddl" {
			continue
		}
		selected++
		spec := productFile{ref.NodeID, ref.Name, output.Path, output.MediaType}
		found := false
		for _, old := range specs {
			if old.node != spec.node && (old.name == spec.name || old.path == spec.path) {
				return nil, errTechnical
			}
			if old.node == spec.node && old.name == spec.name {
				if old != spec {
					return nil, errTechnical
				}
				found = true
			}
		}
		if !found {
			specs = append(specs, spec)
		}
	}
	if len(outputs) > 0 && selected == 0 {
		return nil, errTechnical
	}
	return specs, nil
}

func stageDocumentFiles(r domain.Run, gate string, files []domain.Artifact, noDatabaseChange bool) ([]domain.Artifact, error) {
	specs := make([]productFile, 0, len(files))
	for _, a := range files {
		specs = append(specs, productFile{a.NodeID, a.Name, a.Path, a.MediaType})
	}
	specs, err := stageDocumentSpecs(r, gate, specs, noDatabaseChange)
	if err != nil {
		return nil, err
	}
	for _, spec := range specs[len(files):] {
		a, err := currentFile(r, spec.node, spec.name, spec.path, spec.media)
		if err != nil || len(a.Content) > domain.MaxSOPArtifactBytes || !utf8.ValidString(a.Content) || strings.TrimSpace(a.Content) == "" {
			return nil, errTechnical
		}
		for _, old := range files {
			if old.ID == a.ID {
				return nil, errTechnical
			}
		}
		files = append(files, a)
	}
	if len(reviewNode(r.WorkflowSnapshot, gate).ReviewDocuments) > 0 {
		for _, a := range files {
			count := 0
			for _, other := range r.Artifacts {
				if other.ID == a.ID {
					count++
				}
			}
			if count != 1 {
				return nil, errTechnical
			}
		}
	}
	return files, nil
}

func validateTechnicalEvidence(t map[string]any) error {
	return validateTechnicalEvidenceForMode(t, "")
}

func validateTechnicalEvidenceForMode(t map[string]any, mode string) error {
	workspace := mode == workspaceDeliveryMode
	if workspace != (t["deliveryMode"] == workspaceDeliveryMode) {
		return errTechnical
	}
	missing, ok := evidenceStrings(t["missing"], true)
	if !ok {
		return errTechnical
	}
	if limits, exists := t["verificationLimits"]; exists {
		if _, ok := evidenceStrings(limits, true); !ok {
			return errTechnical
		}
	}
	if len(missing) > 0 {
		impact, _ := t["missingImpact"].(map[string]any)
		if impact["technicalStageBlocked"] != false || impact["codeOnlyDevelopmentBlocked"] != false {
			return errTechnical
		}
	}
	repos, ok := t["repositories"].([]any)
	if !ok || !workspace && len(repos) == 0 || workspace && len(repos) != 0 {
		return errTechnical
	}
	if workspace {
		w, _ := t["workspace"].(map[string]any)
		paths, ok := evidenceStrings(w["sourcePaths"], false)
		if w["root"] != "app" || !ok || len(paths) == 0 {
			return errTechnical
		}
		seen := map[string]bool{}
		for _, value := range paths {
			p, err := deliveryRepositoryPath(value)
			if err != nil || p != value || seen[p] || !validWorkspaceSourcePath(value) {
				return errTechnical
			}
			seen[p] = true
		}
	}
	roots, access := map[string]bool{}, map[string]string{}
	for _, entry := range repos {
		r, ok := entry.(map[string]any)
		if !ok || !nonemptyText(r["id"]) || !nonemptyText(r["repoPath"]) || !nonemptyText(r["baseSha"]) {
			return errTechnical
		}
		id, dir, sha := r["id"].(string), r["repoPath"].(string), r["baseSha"].(string)
		if access[id] != "" || path.IsAbs(dir) || strings.Contains(dir, "\\") || path.Clean(dir) != dir || dir == ".." || strings.HasPrefix(dir, "../") || roots[dir] || len(sha) != 40 || strings.Trim(sha, "0123456789abcdefABCDEF") != "" {
			return errTechnical
		}
		for root := range roots {
			if strings.HasPrefix(dir, root+"/") || strings.HasPrefix(root, dir+"/") {
				return errTechnical
			}
		}
		mode, _ := r["access"].(string)
		if mode != "change" && mode != "read_only" {
			return errTechnical
		}
		if mode == "change" && (!nonemptyText(r["workBranch"]) || slices.Contains([]any{"main", "master", "2.0"}, r["workBranch"])) {
			return errTechnical
		}
		access[id], roots[dir] = mode, true
	}
	services, ok := t["services"].([]any)
	if !ok || len(services) == 0 {
		return errTechnical
	}
	seen, changed := map[string]bool{}, map[string]bool{}
	for _, entry := range services {
		s, ok := entry.(map[string]any)
		if !ok || !nonemptyText(s["id"]) || !slices.Contains([]any{"frontend", "backend", "fullstack", "worker", "library", "shell", "microfrontend"}, s["kind"]) || seen[s["id"].(string)] {
			return errTechnical
		}
		seen[s["id"].(string)] = true
		repoID, _ := s["repoId"].(string)
		change, ok := s["changeRequired"].(bool)
		units, unitsOK := s["deployableIds"].([]any)
		if !ok || !unitsOK || len(units) != 0 || repoID != "" && (access[repoID] == "" || !nonemptyText(s["path"])) {
			return errTechnical
		}
		if change {
			if !workspace && access[repoID] != "change" || !nonemptyText(s["buildCommand"]) || !nonemptyText(s["testCommand"]) {
				return errTechnical
			}
			changed[repoID] = true
		}
		if workspace {
			value, _ := s["path"].(string)
			p, err := deliveryRepositoryPath(value)
			if repoID != "" || err != nil || p != s["path"] || !nonemptyText(s["buildCommand"]) || !nonemptyText(s["testCommand"]) {
				return errTechnical
			}
		}
	}
	for id, mode := range access {
		if mode == "change" && !changed[id] {
			return errTechnical
		}
	}
	deployables, ok := t["deployables"].([]any)
	policy, _ := t["deliveryPolicy"].(map[string]any)
	expectedScope := "code_only"
	if workspace {
		expectedScope = "workspace"
	}
	if !ok || len(deployables) != 0 || policy["scope"] != expectedScope {
		return errTechnical
	}
	return nil
}

func validateTechnicalCoverage(technical, product map[string]any) error {
	acceptance, ok := product["acceptance"].([]any)
	if !ok || len(acceptance) == 0 {
		return errTechnical
	}
	aids, services := map[string]bool{}, map[string]bool{}
	for _, entry := range acceptance {
		a, ok := entry.(map[string]any)
		if !ok || !nonemptyText(a["id"]) || aids[a["id"].(string)] {
			return errTechnical
		}
		aids[a["id"].(string)] = true
	}
	for _, entry := range technical["services"].([]any) {
		s := entry.(map[string]any)
		services[s["id"].(string)] = true
	}
	check := func(id string, value any) error {
		ids, ok := evidenceStrings(value, false)
		if !ok || !aids[id] {
			return errTechnical
		}
		seen := map[string]bool{}
		for _, service := range ids {
			if !services[service] || seen[service] {
				return errTechnical
			}
			seen[service] = true
		}
		return nil
	}
	switch links := technical["acceptanceServices"].(type) {
	case nil:
		return nil
	case map[string]any:
		for id, value := range links {
			if err := check(id, value); err != nil {
				return err
			}
		}
	case []any:
		for _, entry := range links {
			link, ok := entry.(map[string]any)
			if !ok || !nonemptyText(link["acceptanceId"]) {
				return errTechnical
			}
			one, many := link["serviceId"], link["serviceIds"]
			if (one == nil) == (many == nil) {
				return errTechnical
			}
			if one != nil {
				many = []any{one}
			}
			if err := check(link["acceptanceId"].(string), many); err != nil {
				return err
			}
		}
	default:
		return errTechnical
	}
	return nil
}

func acceptedStage(r domain.Run, gate, source string, files []domain.Artifact, batch *domain.ReviewBatch) error {
	n := r.Nodes[gate]
	producer := r.Nodes[source]
	if batch == nil || n == nil || producer == nil || r.Status != "succeeded" || n.Status != "succeeded" || producer.ReviewBatch == nil {
		return errTechnical
	}
	stored := producer.ReviewBatch
	if !stored.Accepted || stored.Kind != batch.Kind || stored.Digest != batch.Digest || stored.NoDatabaseChange != batch.NoDatabaseChange || !slices.Equal(stored.Files, batch.Files) || len(files) == 0 {
		return errTechnical
	}
	return nil
}

func approvedTechnical(r domain.Run) ([]domain.Artifact, productRef, error) {
	files, batch, err := technicalReceipt(r)
	if err != nil || acceptedStage(r, technicalGate, "technical", files, batch) != nil {
		return nil, productRef{}, errTechnical
	}
	return files, productRef{r.ID, batch.Digest}, nil
}

func technicalReference(parentID string, node domain.WorkflowNode, attempt int, child domain.Run) ([]domain.Artifact, error) {
	_, ref, err := approvedTechnical(child)
	if err != nil || child.ExecutionContext.ParentRunID != parentID || child.ExecutionContext.ParentNodeID != node.ID || node.SOPWorkflowID != child.WorkflowID || len(node.ArtifactOutputs) != 0 {
		return nil, errTechnical
	}
	return []domain.Artifact{newArtifact(parentID, node.ID, attempt, "technical-reference", ".loopforge-delivery/technical-reference.json", "application/json", canonicalJSON(ref))}, nil
}

func stageOriginalReceipt(r domain.Run, gate string) ([]domain.Artifact, *domain.ReviewBatch, string, error) {
	if gate == technicalGate && technicalOriginals(r.WorkflowSnapshot) {
		files, batch, err := technicalReceipt(r)
		return files, batch, "technical", err
	}
	if gate == caseGate && originalCasesV2(r.WorkflowSnapshot) {
		doc, batch, err := caseReceiptV2(r)
		if err != nil {
			return nil, nil, "testplan", err
		}
		ev, err := currentFile(r, "testplan", "test-plan-evidence", ".loopforge-delivery/draft/testplan/evidence.json", "application/json")
		if err != nil {
			return nil, nil, "testplan", err
		}
		files, err := stageDocumentFiles(r, gate, []domain.Artifact{doc, ev}, false)
		return files, batch, "testplan", err
	}
	return nil, nil, "", errTechnical
}

func (e *Engine) approveStageOriginals(r domain.Run, gate string, actor int64, expected []NodeExpectation) error {
	if len(expected) != 1 || expected[0].NodeID != gate || expected[0].Review == nil || !e.originalReviewer(r, gate, actor) {
		return errTechnical
	}
	_, batch, source, err := stageOriginalReceipt(r, gate)
	if err != nil || r.Nodes[source] == nil || r.Nodes[source].ReviewBatch == nil {
		return errTechnical
	}
	stored, choice := r.Nodes[source].ReviewBatch, expected[0].Review
	if stored.Accepted || stored.Kind != batch.Kind || stored.Digest != batch.Digest || stored.NoDatabaseChange != batch.NoDatabaseChange || !slices.Equal(stored.Files, batch.Files) || choice.Digest != batch.Digest || !slices.Equal(choice.Files, batch.Files) {
		return errTechnical
	}
	stored.Accepted = true
	return nil
}

// StageReviewFiles exposes only the exact current manifest to an assigned
// reviewer. RunView intentionally omits bodies; approval revalidates bytes.
func StageReviewFiles(r domain.Run, gate string) []domain.Artifact {
	source, kind := "technical", technicalKind
	specs := []productFile{{"database", "database-design", ".loopforge-delivery/draft/dba/表设计.md", "text/markdown"}}
	if gate == technicalGate && technicalOriginals(r.WorkflowSnapshot) {
		if r.Nodes[source] == nil || r.Nodes[source].ReviewBatch == nil {
			return nil
		}
		if r.Nodes[source].ReviewBatch.NoDatabaseChange {
			for _, a := range r.Artifacts {
				if n := r.Nodes["database"]; n != nil && a.NodeID == "database" && a.Name == "database-ddl" && a.Attempt == n.Attempt && !a.Stale {
					return nil
				}
			}
		}
		if !r.Nodes[source].ReviewBatch.NoDatabaseChange {
			specs = append(specs, productFile{"database", "database-ddl", ".loopforge-delivery/draft/dba/建表.sql", "text/plain"})
		}
		specs = append(specs, productFile{"database", "database-evidence", ".loopforge-delivery/draft/dba/evidence.json", "application/json"}, productFile{"technical", "technical-evidence", ".loopforge-delivery/draft/tech/evidence.json", "application/json"})
	} else if gate == caseGate && originalCasesV2(r.WorkflowSnapshot) {
		source, kind = "testplan", caseOriginalKind
		specs = []productFile{{"testplan", "test-plan", ".loopforge-delivery/draft/testplan/测试用例.md", "text/markdown"}, {"testplan", "test-plan-evidence", ".loopforge-delivery/draft/testplan/evidence.json", "application/json"}}
	} else {
		return nil
	}
	producer := r.Nodes[source]
	if producer == nil || producer.ReviewBatch == nil || producer.ReviewBatch.Accepted || reviewNode(r.WorkflowSnapshot, gate).ReviewSource != source {
		return nil
	}
	batch := producer.ReviewBatch
	var err error
	specs, err = stageDocumentSpecs(r, gate, specs, batch.NoDatabaseChange)
	if err != nil {
		return nil
	}
	var files []domain.Artifact
	for _, spec := range specs {
		n := r.Nodes[spec.node]
		if n == nil || n.Status != "succeeded" || n.Attempt < 1 || reviewNode(r.WorkflowSnapshot, spec.node).ID == "" {
			return nil
		}
		var file domain.Artifact
		for _, a := range r.Artifacts {
			if a.NodeID != spec.node || a.Attempt != n.Attempt || a.Name != spec.name {
				continue
			}
			if file.ID != "" || a.ID == "" || a.RunID != r.ID || a.Path != spec.path || a.MediaType != spec.media || a.Stale || a.RepositoryDir != "" || a.Size < 1 || len(a.SHA256) != 64 {
				return nil
			}
			file = a
		}
		if file.ID == "" {
			return nil
		}
		if len(reviewNode(r.WorkflowSnapshot, gate).ReviewDocuments) > 0 {
			count := 0
			for _, a := range r.Artifacts {
				if a.ID == file.ID {
					count++
				}
			}
			if count != 1 {
				return nil
			}
		}
		file.Content = ""
		files = append(files, file)
	}
	expected, err := reviewedStageBatch(r, gate, kind, files)
	if err != nil || batch.Kind != kind || batch.Digest != expected.Digest || !slices.Equal(batch.Files, expected.Files) {
		return nil
	}
	return files
}
