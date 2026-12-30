package repo

import (
	"crypto/sha256"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"agentflow/internal/domain"
	"gorm.io/gorm"
)

const DualRepoBundle = "2d1a0c6de38de15c9faf2a03b8777be92e18f580bef0a2dc32d4dc2f0875ed44"
const DualRepoFull = "generic-dualrepo-full"

// This is an explicit administrator installation, never a startup seed. The
// release contains exactly the reviewed bundle; requests cannot supply code,
// URLs, credentials or alternative manifests.
//
//go:embed dualrepo_bundle
var dualRepoFiles embed.FS

type dualRepoPackage struct {
	Templates []GenericTemplate
	Sandboxes []domain.SandboxProfile
}

func IsDualRepo(w domain.WorkflowDefinition) bool {
	return w.BuiltinOrigin != nil && w.BuiltinOrigin.Bundle == DualRepoBundle
}

// ReleasedDualRepoWorkflow returns the byte-verified release definition for
// installation and inspection. Execution reads the published workflow fields.
func ReleasedDualRepoWorkflow(id string) (domain.WorkflowDefinition, error) {
	p, err := releasedDualRepoPackage()
	if err != nil {
		return domain.WorkflowDefinition{}, err
	}
	for _, t := range p.Templates {
		if t.Workflow.ID == id {
			return t.Workflow, nil
		}
	}
	return domain.WorkflowDefinition{}, errors.New("未找到已校验的发布模板")
}

func loadDualRepoPackage(files fs.FS) (dualRepoPackage, error) {
	return loadTemplatePackage(files, DualRepoBundle)
}

// The trusted digest is supplied by the installed release, never by a request.
// Manifest order and declared references determine the package shape.
func loadTemplatePackage(files fs.FS, expectedDigest string) (dualRepoPackage, error) {
	var result dualRepoPackage
	raw, err := fs.ReadFile(files, "manifest.json")
	if err != nil {
		return result, err
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != expectedDigest {
		return result, errors.New("内置包清单摘要不匹配")
	}
	var manifest struct {
		Assets []struct {
			Kind, ID, Path, SHA256 string
			Files                  []struct {
				Path, Object, SHA256 string
				ByteSize             int64
				UnixMode             uint32
			}
		}
		Order []string
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return result, err
	}
	read := func(name, digest string) ([]byte, error) {
		if err := domain.ValidateRelativeFilePath(name); err != nil {
			return nil, err
		}
		b, err := fs.ReadFile(files, name)
		if err != nil {
			return nil, err
		}
		if fmt.Sprintf("%x", sha256.Sum256(b)) != digest {
			return nil, fmt.Errorf("内置包文件 %s 摘要不匹配", name)
		}
		return b, nil
	}
	byID := map[string]GenericTemplate{}
	allFiles := map[string][]SkillFileInput{}
	seenAssets := map[string]bool{}
	for _, a := range manifest.Assets {
		key := a.Kind + "/" + a.ID
		if a.ID == "" || seenAssets[key] {
			return result, errors.New("内置资产标识为空或重复")
		}
		seenAssets[key] = true
		switch a.Kind {
		case "skills":
			var total int64
			seen := map[string]bool{}
			if len(a.Files) > domain.SkillMaxFileCount {
				return result, errors.New("内置技能文件过多")
			}
			for _, f := range a.Files {
				if err := domain.ValidateRelativeFilePath(f.Path); err != nil {
					return result, err
				}
				if seen[f.Path] || f.UnixMode & ^uint32(0777) != 0 {
					return result, errors.New("内置技能路径重复或文件模式无效")
				}
				seen[f.Path] = true
				b, err := read(f.Object, f.SHA256)
				if err != nil {
					return result, err
				}
				if int64(len(b)) != f.ByteSize || f.ByteSize > domain.SkillFileMaxBytes {
					return result, errors.New("内置技能文件大小无效")
				}
				total += int64(len(b))
				if total > domain.SkillTotalMaxBytes {
					return result, errors.New("内置技能过大")
				}
				allFiles[a.ID] = append(allFiles[a.ID], SkillFileInput{Path: f.Path, Content: b, Mode: f.UnixMode})
			}
		case "sandboxes", "workflows":
			b, err := read(a.Path, a.SHA256)
			if err != nil {
				return result, err
			}
			if a.Kind == "sandboxes" {
				var sandbox domain.SandboxProfile
				if err := json.Unmarshal(b, &sandbox); err != nil {
					return result, err
				}
				if sandbox.ID != a.ID {
					return result, errors.New("内置沙箱标识不匹配")
				}
				if err := domain.ValidateSandboxAssets(sandbox); err != nil {
					return result, err
				}
				result.Sandboxes = append(result.Sandboxes, sandbox)
				continue
			}
			var t GenericTemplate
			if err := json.Unmarshal(b, &t); err != nil {
				return result, err
			}
			if t.Workflow.ID != a.ID {
				return result, errors.New("内置流程标识不匹配")
			}
			t.Workflow.BuiltinOrigin = &domain.BuiltinOrigin{Bundle: expectedDigest, Source: a.ID}
			byID[a.ID] = t
		default:
			return result, errors.New("不支持的内置资产类型")
		}
	}
	if len(byID) == 0 || len(manifest.Order) != len(byID) {
		return result, errors.New("内置包不完整")
	}
	ordered := map[string]bool{}
	for _, id := range manifest.Order {
		t, ok := byID[id]
		if !ok || ordered[id] {
			return result, errors.New("内置包顺序无效")
		}
		ordered[id] = true
		t.Sandboxes = append([]domain.SandboxProfile(nil), result.Sandboxes...)
		t.SkillFiles = map[string][]SkillFileInput{}
		for _, s := range t.Skills {
			ff, ok := allFiles[s.ID]
			if !ok {
				return result, fmt.Errorf("缺少技能 %s 文件", s.ID)
			}
			t.SkillFiles[s.ID] = ff
		}
		result.Templates = append(result.Templates, t)
	}
	return result, nil
}

func releasedDualRepoPackage() (dualRepoPackage, error) {
	f, err := fs.Sub(dualRepoFiles, "dualrepo_bundle")
	if err != nil {
		return dualRepoPackage{}, err
	}
	return loadDualRepoPackage(f)
}

// InstallDualRepoTemplates is additive and idempotent. Any pre-existing ID
// outside this exact installation aborts the whole transaction. Admin edits
// of an installed template are never overwritten by a repeated install.
func (r *CatalogRepo) InstallDualRepoTemplates() (int, error) {
	p, err := releasedDualRepoPackage()
	if err != nil {
		return 0, err
	}
	if err := r.installDualRepoTemplates(p); err != nil {
		return 0, err
	}
	return len(p.Templates), nil
}

func (r *CatalogRepo) installDualRepoTemplates(p dualRepoPackage) error {
	return r.DB.Transaction(func(tx *gorm.DB) error {
		catalog := *r
		catalog.deps = &deps{DB: tx}
		for _, t := range p.Templates {
			if _, exists := catalog.storedWorkflow(t.Workflow.ID); exists {
				return fmt.Errorf("内置ID已被项目流程占用：%s", t.Workflow.ID)
			}
			if old, ok := catalog.GenericTemplateByWorkflow(t.Workflow.ID); ok {
				if old.Workflow.BuiltinOrigin == nil || t.Workflow.BuiltinOrigin == nil || *old.Workflow.BuiltinOrigin != *t.Workflow.BuiltinOrigin {
					return fmt.Errorf("内置ID冲突：%s", t.Workflow.ID)
				}
				continue
			}
			// Insert, never upsert: a concurrent installation either wins in
			// full or rolls back without overwriting a later edit.
			t.Workflow.Disabled = true
			t.Workflow.Status = "draft"
			t.Workflow.Revision = 1
			t.Workflow.Version = 1
			t.Workflow.CreatedAt = time.Now().UTC()
			t.Workflow.UpdatedAt = t.Workflow.CreatedAt
			if err := domain.ValidateWorkflowDAG(t.Workflow); err != nil {
				return err
			}
			row := genericTemplateRow{ID: t.Workflow.ID, Name: t.Workflow.Name, Payload: mustJSON(t), Updated: timePtr(t.Workflow.UpdatedAt)}
			if err := tx.Create(&row).Error; err != nil {
				return err
			}
		}
		return nil
	})
}
