package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"unicode/utf8"

	"agentflow/internal/domain"
)

func reviewNode(w domain.WorkflowDefinition, id string) domain.WorkflowNode {
	for _, n := range w.Nodes {
		if n.ID == id {
			return n
		}
	}
	return domain.WorkflowNode{}
}

func reviewPath(kind, name string) bool {
	return domain.ValidReviewPath(kind, name)
}

func reviewComplete(kind string, noChange bool, files []domain.Artifact) error {
	roles := map[string]bool{}
	for _, a := range files {
		name := strings.TrimPrefix(a.Path, "delivery/confirmed/")
		if a.Path == name || !reviewPath(kind, name) || a.SHA256 != sha256Hex([]byte(a.Content)) || strings.TrimSpace(a.Content) == "" {
			return errors.New("审核文件缺失、超出范围或内容已改变")
		}
		role, _, _ := strings.Cut(name, "/")
		if role == "sql" && strings.Contains(a.Content, "```") {
			return errors.New("请提交 SQL 文本原件，不要提交 Markdown 代码块")
		}
		roles[role] = true
	}
	switch kind {
	case "product":
		if !roles["requirements"] || !roles["prototypes"] {
			return errors.New("至少保留一份需求说明和一份交互原型")
		}
	case "technical":
		if noChange == roles["sql"] {
			return errors.New("数据库变更需要对应的 SQL 原件；无变更必须明确声明")
		}
	case "cases":
		if !roles["cases"] {
			return errors.New("至少保留一份测试用例")
		}
	default:
		return errors.New("未知审核类型")
	}
	return nil
}

// The transport is one bounded, run-owned envelope. Each member receives its
// own storage identity. A rejected member fails the entire collection.
func readReviewBatch(run domain.Run, n domain.WorkflowNode, outputs nodeOutputs) ([]domain.Artifact, *domain.ReviewBatch, string, error) {
	if len(n.ArtifactOutputs) != 1 || n.Type != "script" {
		return nil, nil, "", errors.New("审核收件配置错误")
	}
	rel := n.ArtifactOutputs[0].Path
	raw, err := outputs.readFile(rel)
	if err != nil {
		return nil, nil, "", err
	}
	var data struct {
		Run              string
		Kind             string
		NoDatabaseChange *bool
		Files            []struct{ Path, Content, SHA256 string }
	}
	if len(raw) > domain.MaxSOPArtifactBytes || !utf8.Valid(raw) || json.Unmarshal(raw, &data) != nil || data.Run != run.ID || data.Kind != n.ReviewKind || data.Files == nil || data.Kind == "technical" && data.NoDatabaseChange == nil {
		return nil, nil, "", errors.New("送审清单不完整或运行不匹配")
	}
	batch := &domain.ReviewBatch{Kind: data.Kind, Digest: sha256Hex(raw), Files: []domain.ReviewFile{}, NoDatabaseChange: data.NoDatabaseChange != nil && *data.NoDatabaseChange}
	var transfer string
	if reported, ok := outputs.(*reportedOutputs); ok {
		blob, exists := reported.artifactBlob(rel)
		if !exists || blob.SHA256 != batch.Digest || blob.Size != int64(len(raw)) {
			return nil, nil, "", errors.New("审核需要支持完整文件传输的 Runner")
		}
		transfer = blob.ID
	}
	var arts []domain.Artifact
	seen := map[string]bool{}
	for _, f := range data.Files {
		key := strings.ToLower(f.Path)
		switch {
		case !reviewPath(data.Kind, f.Path):
			return nil, nil, "", fmt.Errorf("%s 送审路径不符合目录或扩展名约定 %.450q", data.Kind, f.Path)
		case seen[key]:
			return nil, nil, "", fmt.Errorf("送审路径重复 %q", f.Path)
		case f.SHA256 != sha256Hex([]byte(f.Content)):
			return nil, nil, "", fmt.Errorf("送审文件摘要不匹配 %q", f.Path)
		case strings.ContainsRune(f.Content, 0):
			return nil, nil, "", fmt.Errorf("送审文件含空字节 %q", f.Path)
		}
		seen[key] = true
		media := map[string]string{".md": "text/markdown", ".html": "text/html", ".sql": "text/plain"}[path.Ext(f.Path)]
		a := newArtifact(run.ID, n.ID, run.Nodes[n.ID].Attempt, "review-"+sha256Hex([]byte(f.Path)), "delivery/confirmed/"+f.Path, media, []byte(f.Content))
		arts = append(arts, a)
		batch.Files = append(batch.Files, domain.ReviewFile{ID: a.ID, SHA256: a.SHA256})
	}
	if data.Kind == "cases" && managedDelivery(run.WorkflowSnapshot) {
		if err := bindReviewedCriteria(&domain.DeliveryVerification{}, arts); err != nil {
			return nil, nil, "", err
		}
	}
	return arts, batch, transfer, reviewComplete(data.Kind, batch.NoDatabaseChange, arts)
}

func checkReviewReceipt(r domain.Run, source string) ([]domain.Artifact, error) {
	n := r.Nodes[source]
	if n == nil || n.Status != "succeeded" || n.ReviewBatch == nil {
		return nil, errors.New("未收到完整审核清单")
	}
	batch := n.ReviewBatch
	files := map[string]domain.Artifact{}
	for _, a := range r.Artifacts {
		if a.NodeID == source && a.Attempt == n.Attempt {
			files[a.ID] = a
		}
	}
	if len(batch.Files) != len(files) {
		return nil, errors.New("审核件数量已改变")
	}
	var list []domain.Artifact
	for _, ref := range batch.Files {
		a, ok := files[ref.ID]
		if !ok || a.SHA256 != ref.SHA256 || a.RepositoryDir != "" || a.Name != "review-"+sha256Hex([]byte(strings.TrimPrefix(a.Path, "delivery/confirmed/"))) {
			return nil, errors.New("请刷新本轮审核文件")
		}
		delete(files, ref.ID)
		list = append(list, a)
	}
	return list, reviewComplete(batch.Kind, batch.NoDatabaseChange, list)
}

func decideReview(r *domain.Run, source string, choice *domain.ReviewChoice) error {
	files, err := checkReviewReceipt(*r, source)
	if err != nil {
		return err
	}
	batch := r.Nodes[source].ReviewBatch
	if batch.Accepted || choice == nil || choice.Files == nil || choice.Digest != batch.Digest {
		return errors.New("请在审核页确认本轮文件清单")
	}
	chosen := map[string]string{}
	for _, ref := range choice.Files {
		chosen[ref.ID] = ref.SHA256
	}
	if len(chosen) != len(choice.Files) {
		return errors.New("审核文件重复")
	}
	var keep []domain.Artifact
	var drop []string
	for _, a := range files {
		if sha, ok := chosen[a.ID]; ok && sha == a.SHA256 {
			keep = append(keep, a)
		} else {
			drop = append(drop, a.ID)
		}
	}
	if len(keep) != len(chosen) {
		return fmt.Errorf("文件不是本轮原件或版本已改变")
	}
	if batch.Kind == "cases" && managedDelivery(r.WorkflowSnapshot) {
		if err := bindReviewedCriteria(&domain.DeliveryVerification{}, keep); err != nil {
			return err
		}
	}
	if err = reviewComplete(batch.Kind, batch.NoDatabaseChange, keep); err != nil {
		return err
	}
	batch.Files = choice.Files
	batch.Accepted = true
	r.DiscardReviewIDs = append(r.DiscardReviewIDs, drop...)
	return nil
}

func managedDelivery(w domain.WorkflowDefinition) bool {
	for _, tag := range w.Tags {
		if tag == "delivery-review-v1" {
			return true
		}
	}
	return false
}
func reviewPackagePath(runID, kind string) string {
	return "delivery/.lf-review/" + runID + "/" + kind + ".json"
}
func discardReviewDrafts(r *domain.Run, affected map[string]bool) error {
	for id, n := range r.Nodes {
		if n == nil || n.ReviewBatch == nil || !affected[id] {
			continue
		}
		if n.ReviewBatch.Kind == configuredReviewKind || n.ReviewBatch.Kind == productOriginals || n.ReviewBatch.Kind == caseKind || n.ReviewBatch.Kind == technicalKind || n.ReviewBatch.Kind == caseOriginalKind {
			// A new attempt invalidates the receipt, never the original run history.
			n.ReviewBatch = nil
			continue
		}
		if n.ReviewBatch.Accepted {
			return errors.New("已确认原件不能覆盖，请发起新的审核版本")
		}
		for _, ref := range n.ReviewBatch.Files {
			r.DiscardReviewIDs = append(r.DiscardReviewIDs, ref.ID)
		}
		n.ReviewBatch = nil
	}
	return nil
}

func reviewInputPath(name string) bool {
	return strings.HasPrefix(name, "delivery/confirmed/") || name == "delivery/commits.md" || name == "delivery/build.md" || name == "delivery/development.json" || name == "delivery/results.json" || name == "delivery/routing.json"
}

// Validate accepted batches as a whole. A child receives new artifact IDs for
// inherited originals. Its delivery-input copies have no local review batch.
func validateConfirmedInputs(run domain.Run) error {
	checked := map[string]bool{}
	for id, n := range run.Nodes {
		if n == nil || n.ReviewBatch == nil || !n.ReviewBatch.Accepted {
			continue
		}
		if _, err := checkReviewReceipt(run, id); err != nil {
			return err
		}
		checked[id] = true
	}
	seen := map[string]bool{}
	for _, a := range currentNodeArtifacts(run) {
		if !strings.HasPrefix(a.Path, "delivery/confirmed/") {
			continue
		}
		// Completed SOP nodes publish copies of the child's approved originals.
		step := reviewNode(run.WorkflowSnapshot, a.NodeID)
		fromChild := step.Type == "sop" && run.Nodes[a.NodeID] != nil && run.Nodes[a.NodeID].ChildRunID != ""
		if a.NodeID != deliveryInputNode && !fromChild && !checked[a.NodeID] || a.ID == "" || a.RepositoryDir != "" || seen[a.Path] || a.SHA256 != sha256Hex([]byte(a.Content)) || strings.TrimSpace(a.Content) == "" {
			return errors.New("已确认原件的来源、路径或正文不符")
		}
		seen[a.Path] = true
	}
	return nil
}
