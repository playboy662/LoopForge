-- Optional upgrade for an existing stock six-stage catalog on MySQL 8.4.
-- Fresh installs use migrations/seed/001_public_catalog.sql instead.
-- Pin the complete old catalog (including role definitions and prompts).
-- Reject partial/custom installations and leave project workflows untouched.
-- Execute as an independent batch without --force.
SET NAMES utf8mb4;
SET SESSION group_concat_max_len=65536;
START TRANSACTION;
SELECT id FROM generic_templates WHERE id IN ('generic-full-delivery','generic-full-delivery-architecture','generic-full-delivery-delivery','generic-full-delivery-development','generic-full-delivery-product','generic-full-delivery-testing') FOR UPDATE;
CREATE TEMPORARY TABLE delivery_check (ok TINYINT NOT NULL CHECK(ok=1));
SET @catalog=(SELECT SHA2(COALESCE(GROUP_CONCAT(SHA2(CONCAT_WS(CHAR(0),id,name,payload),256) ORDER BY BINARY id SEPARATOR ''),''),256) FROM generic_templates WHERE id IN ('generic-full-delivery','generic-full-delivery-architecture','generic-full-delivery-delivery','generic-full-delivery-development','generic-full-delivery-product','generic-full-delivery-testing'));
SET @apply=@catalog IN ('dfbbd79ef1319b8f285e4247c50bcea11eb92cc3cd699ad9d6ab26ad0a6d6161', '6ffc04aee685707f6cf27715cee3f3f5bfcba5922f43ebb9550a603a624a8f0c');
INSERT INTO delivery_check VALUES (IF(@apply OR @catalog='11156839237ad2d9c0d0075fffab7884fdc63f1c504e37598612cdc20db4b54a',1,0));

UPDATE generic_templates SET payload=JSON_SET(payload,
  '$.Workflow.version', 2,
  '$.Workflow.revision', 2,
  '$.Workflow.publishedRevision', 2,
  '$.Agents', CAST('[{"id":"generic-full-delivery-product-owner","name":"产品设计","version":2,"prompt":"需求及上游交接：{{input}}。仅处理本节点任务。使用本次项目授权的工作区和工具，交接目录为运行根下的 delivery。不得修改既有评审结论、输出凭据、操作未选仓库或绕过审批。缺少前置、权限或真实证据时明确阻塞，不得模拟成功。梳理目标、边界、用户路径、例外、权限和可验证验收标准。","rules":["delivery-std-boundaries"]},{"id":"generic-full-delivery-prototype","name":"原型设计","version":2,"prompt":"需求及上游交接：{{input}}。仅处理本节点任务。使用本次项目授权的工作区和工具，交接目录为运行根下的 delivery。不得修改既有评审结论、输出凭据、操作未选仓库或绕过审批。缺少前置、权限或真实证据时明确阻塞，不得模拟成功。以 PRD 为准，制作能在浏览器中本地交互的独立页面，验证主要操作、失败与空状态。涉及界面时读取随附的界面核验技能，按本节点职责提供证据。","rules":["delivery-std-boundaries"],"skills":["delivery-std-interface-review"]}]' AS JSON),
  '$.Rules', CAST('[{"id":"delivery-std-boundaries","name":"交付边界与人审","description":"限定项目、变更、验证与交接范围","priority":100,"updatedAt":"2026-12-25T00:00:00Z","content":"只处理当前需求和已授权项目。先读项目约定与构建入口，保留已有改动。只使用本次确认的输入与交接，核对需求、轮次、版本和测试结果。按流程保留产品、数据库、用例和最终验收的人审，不代审。测试只读被测实现。未获授权不得部署、合并或修改外部系统。证据必须可复核，缺权限或前置则报告阻塞，不猜测配置，不输出凭据。"}]' AS JSON),
  '$.Skills', CAST('[{"id":"delivery-std-interface-review","name":"界面交付核验","description":"有界面变更时对照项目现有组件、设计与样例验收","updatedAt":"2026-12-25T00:00:00Z","content":"先读取目标项目的界面规范及随附参考；有样板时从其工作副本开始。原型在独立预览和嵌入预览中分别验证。实现沿用现有技术栈、组件及数据契约。逐条执行 references/review.md，在本节点报告中附上可复核证据。","files":{"references/review.md":"# 界面核验\\n按需求覆盖关键路径。对查询和编辑分别核查加载、空结果、失败重试、输入保留、重复提交防护与成功反馈。没有相关业务的操作标记不适用。\\n在 1280 和 1600 像素宽度记录实际视口、首屏截图、可操作区域和长字段遮挡。记录操作、期望、实测、截图相对路径与未验证项，供人工复核。"}}]' AS JSON),
  '$.Workflow.nodes[5].taskPrompt', '对照验收条件核对 PRD 与可操作原型。需修改时退回产品设计。涉及界面时，对照两种宽度的截图及实际交互记录人审。'),
  updated_at=UTC_TIMESTAMP(3)
WHERE @apply AND id='generic-full-delivery-product';

UPDATE generic_templates SET payload=JSON_SET(payload,
  '$.Workflow.version', 2,
  '$.Workflow.revision', 2,
  '$.Workflow.publishedRevision', 2,
  '$.Agents', CAST('[{"id":"generic-full-delivery-database","name":"数据库设计","version":2,"prompt":"需求及上游交接：{{input}}。仅处理本节点任务。使用本次项目授权的工作区和工具，交接目录为运行根下的 delivery。不得修改既有评审结论、输出凭据、操作未选仓库或绕过审批。缺少前置、权限或真实证据时明确阻塞，不得模拟成功。核对数据模型、迁移、索引、兼容与回退。无变更时说明根据。","rules":["delivery-std-boundaries"]},{"id":"generic-full-delivery-architect","name":"架构设计","version":2,"prompt":"需求及上游交接：{{input}}。仅处理本节点任务。使用本次项目授权的工作区和工具，交接目录为运行根下的 delivery。不得修改既有评审结论、输出凭据、操作未选仓库或绕过审批。缺少前置、权限或真实证据时明确阻塞，不得模拟成功。基于产品结论、已审数据库设计与现有仓库，给出接口契约、前后端改动边界、权限、发布与回退计划。涉及界面时读取随附的界面核验技能，按本节点职责提供证据。","rules":["delivery-std-boundaries"],"skills":["delivery-std-interface-review"]},{"id":"generic-full-delivery-case-design","name":"测试设计","version":2,"prompt":"需求及上游交接：{{input}}。仅处理本节点任务。使用本次项目授权的工作区和工具，交接目录为运行根下的 delivery。不得修改既有评审结论、输出凭据、操作未选仓库或绕过审批。缺少前置、权限或真实证据时明确阻塞，不得模拟成功。独立从需求反推成功和失败用例、操作数据、预期、回归范围及阻断标准。","rules":["delivery-std-boundaries"]}]' AS JSON),
  '$.Workflow.nodes[0].script', 'from pathlib import Path
import json, os
D=Path("delivery")
if D.is_symlink(): raise SystemExit("交接目录不能是链接")
files=[''requirement.md''] if os.getenv(''AGENTFLOW_CONFIRMED_REQUIREMENT'')==''1'' else [''product.md'', ''approved.json'', ''prd.md'', ''prototype.html'']
for f in files:
 p=D/f
 if p.is_symlink() or not p.is_file() or not p.read_bytes().strip(): raise SystemExit("缺少有效交接材料："+f)
print("交接检查通过",files)',
  '$.Workflow.nodes[5].script', 'from pathlib import Path
import json, os
D=Path("delivery")
if D.is_symlink(): raise SystemExit("交接目录不能是链接")
files=[''architecture.md'', ''schema.md'', ''requirement.md'' if os.getenv(''AGENTFLOW_CONFIRMED_REQUIREMENT'')==''1'' else ''prd.md'']
for f in files:
 p=D/f
 if p.is_symlink() or not p.is_file() or not p.read_bytes().strip(): raise SystemExit("缺少有效交接材料："+f)
(D/"design-pack.md").write_text("\\n".join(files))',
  '$.Workflow.nodes[6].nodePrompt', '基于 prd.md（独立发起且没有产品评审时以已确认的 requirement.md 为准，禁止伪造产品审批）和 architecture.md 编写 cases.md，列出可复现步骤与验收条件。'),
  updated_at=UTC_TIMESTAMP(3)
WHERE @apply AND id='generic-full-delivery-architecture';

UPDATE generic_templates SET payload=JSON_SET(payload,
  '$.Workflow.version', 2,
  '$.Workflow.revision', 2,
  '$.Workflow.publishedRevision', 2,
  '$.Agents', CAST('[{"id":"generic-full-delivery-developer","name":"全栈开发","version":2,"prompt":"需求及上游交接：{{input}}。仅处理本节点任务。使用本次项目授权的工作区和工具，交接目录为运行根下的 delivery。不得修改既有评审结论、输出凭据、操作未选仓库或绕过审批。缺少前置、权限或真实证据时明确阻塞，不得模拟成功。按已审设计、用例和返工反馈逐仓核对任务。只在本次可写仓的工作分支实现、提交并推送已授权改动。禁止改动目标分支或强推。遵循项目自己的构建、测试和凭据管理约定。涉及界面时读取随附的界面核验技能，按本节点职责提供证据。","rules":["delivery-std-boundaries"],"skills":["delivery-std-interface-review"]}]' AS JSON),
  '$.Workflow.nodes[2].nodePrompt', '读取 iteration.json、prd.md（没有时使用已确认的 requirement.md）、architecture.md 和已有的缺陷与验收反馈。实现功能并核对差异，只暂存本轮改动。记录 implementation.md 和 decision.json（ready 布尔值及 reason，设计阻塞时为 false）。'),
  updated_at=UTC_TIMESTAMP(3)
WHERE @apply AND id='generic-full-delivery-development';

UPDATE generic_templates SET payload=JSON_SET(payload,
  '$.Workflow.version', 2,
  '$.Workflow.revision', 2,
  '$.Workflow.publishedRevision', 2,
  '$.Agents', CAST('[{"id":"generic-full-delivery-tester","name":"独立验证","version":2,"prompt":"需求及上游交接：{{input}}。仅处理本节点任务。使用本次项目授权的工作区和工具，交接目录为运行根下的 delivery。不得修改既有评审结论、输出凭据、操作未选仓库或绕过审批。缺少前置、权限或真实证据时明确阻塞，不得模拟成功。独立启动并测试已构建的版本，依据用例记录实际操作、失败复现、严重程度与证据。不修改实现，不跳过失败。验收前保留可复核环境。涉及界面时读取随附的界面核验技能，按本节点职责提供证据。","rules":["delivery-std-boundaries"],"skills":["delivery-std-interface-review"]}]' AS JSON)),
  updated_at=UTC_TIMESTAMP(3)
WHERE @apply AND id='generic-full-delivery-testing';

UPDATE generic_templates SET payload=JSON_SET(payload,
  '$.Workflow.version', 2,
  '$.Workflow.revision', 2,
  '$.Workflow.publishedRevision', 2,
  '$.Agents', CAST('[{"id":"generic-full-delivery-mr","name":"交付执行","version":2,"prompt":"需求及上游交接：{{input}}。仅处理本节点任务。使用本次项目授权的工作区和工具，交接目录为运行根下的 delivery。不得修改既有评审结论、输出凭据、操作未选仓库或绕过审批。缺少前置、权限或真实证据时明确阻塞，不得模拟成功。仅在项目 Owner 验收通过后，按目标项目权限更新或发起合并请求，已有关联：{{existingMR}}。工作分支必须与受测的 SHA 相符。按项目审核规定完成合并，不得规避保护或强推。使用 Git 自身的凭据管理（git credential fill 的输出不得展示、记录或写入产物）。没有合并权限时交由人员处理。","loop":{"enabled":true,"maxIterations":2,"exitCondition":"all_gates_pass","onExhausted":"human"},"verification":[{"id":"mr-pushed","name":"改动已提交并推送","mode":"command","stage":"after_execution","commands":["fail=0\\ntab=\\"$(printf ''\\\\t'')\\"\\nwhile IFS=\\"$tab\\" read -r d work base; do\\n  [ -n \\"$d\\" ] || continue\\n  dirty=\\"$(git -C \\"$d\\" status --porcelain --untracked-files=all -- . \\":(exclude).agentflow\\" \\":(exclude,glob)**/node_modules/**\\")\\" || { printf \\"%s 不是可用的 Git 检出目录\\\\n\\" \\"$d\\"; fail=1; continue; }\\n  if [ -n \\"$dirty\\" ]; then printf \\"%s 有未提交的改动：\\\\n%s\\\\n\\" \\"$d\\" \\"$dirty\\"; fail=1; continue; fi\\n  refs=HEAD\\n  if git -C \\"$d\\" rev-parse -q --verify \\"refs/heads/$work\\" >/dev/null; then refs=\\"HEAD refs/heads/$work\\"; fi\\n  ahead=\\"$(git -C \\"$d\\" rev-list --count $refs --not \\"refs/remotes/origin/$base\\")\\" || { printf \\"%s 找不到目标分支 origin/%s\\\\n\\" \\"$d\\" \\"$base\\"; fail=1; continue; }\\n  [ \\"$ahead\\" != 0 ] || continue\\n  branch=\\"$(git -C \\"$d\\" branch --show-current)\\"\\n  if [ \\"$branch\\" != \\"$work\\" ]; then printf \\"%s 当前在 %s，不在本轮工作分支 %s\\\\n\\" \\"$d\\" \\"${branch:-分离的 HEAD}\\" \\"$work\\"; fail=1; continue; fi\\n  head=\\"$(git -C \\"$d\\" rev-parse HEAD)\\"\\n  pushed=\\"$(git -C \\"$d\\" ls-remote origin \\"refs/heads/$work\\")\\" || { printf \\"%s 无法读取远端 origin\\\\n\\" \\"$d\\"; fail=1; continue; }\\n  if [ \\"${pushed%%\\"$tab\\"*}\\" != \\"$head\\" ]; then printf \\"%s 的工作分支 %s 在 origin 上不是 %s，本轮提交还没推送\\\\n\\" \\"$d\\" \\"$work\\" \\"$head\\"; fail=1; fi\\ndone <<EOF\\n$AGENTFLOW_WORK_BRANCHES\\nEOF\\nexit \\"$fail\\""],"required":true,"onFailure":"loop","executionScope":"run"},{"id":"mr-opened","name":"MR 已创建","mode":"mr","stage":"after_execution","required":true,"onFailure":"loop"}],"rules":["delivery-std-boundaries"]}]' AS JSON),
  '$.Workflow.nodes[2].taskPrompt', '核对真实环境、受测版本和遗留问题。批准后按仓库规则发起合并；退回时请说明复现步骤。涉及界面时，对照两种宽度的截图及实际交互记录人审。',
  '$.Workflow.nodes[5].script', 'from pathlib import Path
import json, os
D=Path("delivery")
if D.is_symlink(): raise SystemExit("交接目录不能是链接")
files=[''merged.md'', ''tests.md'', ''requirement.md'' if os.getenv(''AGENTFLOW_CONFIRMED_REQUIREMENT'')==''1'' else ''product.md'', ''design.md'']
for f in files:
 p=D/f
 if p.is_symlink() or not p.is_file() or not p.read_bytes().strip(): raise SystemExit("缺少有效交接材料："+f)
(D/"summary.md").write_text("\\n".join(files))'),
  updated_at=UTC_TIMESTAMP(3)
WHERE @apply AND id='generic-full-delivery-delivery';

UPDATE generic_templates SET payload=JSON_SET(payload,
  '$.Workflow.version', 2,
  '$.Workflow.revision', 2,
  '$.Workflow.publishedRevision', 2),
  updated_at=UTC_TIMESTAMP(3)
WHERE @apply AND id='generic-full-delivery';

INSERT INTO delivery_check VALUES (IF((SELECT SHA2(COALESCE(GROUP_CONCAT(SHA2(CONCAT_WS(CHAR(0),id,name,payload),256) ORDER BY BINARY id SEPARATOR ''),''),256) FROM generic_templates WHERE id IN ('generic-full-delivery','generic-full-delivery-architecture','generic-full-delivery-delivery','generic-full-delivery-development','generic-full-delivery-product','generic-full-delivery-testing'))='11156839237ad2d9c0d0075fffab7884fdc63f1c504e37598612cdc20db4b54a',1,0));
DROP TEMPORARY TABLE delivery_check;
COMMIT;
