-- 只增加删除标记；旧行默认为未删除，不恢复历史硬删记录。
-- 先执行本脚本再启用新版；旧版会忽略标记，切勿混跑或回滚到旧版继续写入。
SET @issue_delete_ddl = IF(
  (SELECT COUNT(*) FROM information_schema.columns
   WHERE table_schema=DATABASE() AND table_name='issues' AND column_name='deleted')=0,
  'ALTER TABLE issues ADD COLUMN deleted TINYINT(1) NOT NULL DEFAULT 0 COMMENT ''需求逻辑删除标记，1 表示已删除''',
  'SELECT 1');
PREPARE issue_delete_stmt FROM @issue_delete_ddl;
EXECUTE issue_delete_stmt;
DEALLOCATE PREPARE issue_delete_stmt;

SET @issue_delete_ddl = IF(
  (SELECT COUNT(*) FROM information_schema.statistics
   WHERE table_schema=DATABASE() AND table_name='issues' AND index_name='idx_issues_project_deleted')=0,
  'CREATE INDEX idx_issues_project_deleted ON issues(project_id, deleted)',
  'SELECT 1');
PREPARE issue_delete_stmt FROM @issue_delete_ddl;
EXECUTE issue_delete_stmt;
DEALLOCATE PREPARE issue_delete_stmt;

-- 区分主动删除与同步移出池；已有无原因删除行不推断来源。
SET @issue_delete_ddl = IF(
  (SELECT COUNT(*) FROM information_schema.columns
   WHERE table_schema=DATABASE() AND table_name='issues' AND column_name='deleted_reason')=0,
  'ALTER TABLE issues ADD COLUMN deleted_reason VARCHAR(16) NOT NULL DEFAULT '''' COMMENT ''删除原因，manual主动删除或tracker移出池''',
  'SELECT 1');
PREPARE issue_delete_stmt FROM @issue_delete_ddl;
EXECUTE issue_delete_stmt;
DEALLOCATE PREPARE issue_delete_stmt;
