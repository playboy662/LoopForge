-- 仅增量 DDL。旧记录使用空对象编号，保留原正文，不做回填或自动迁移。
CREATE TABLE IF NOT EXISTS file_objects (
  id VARCHAR(32) NOT NULL DEFAULT '' COMMENT '随机对象编号',
  target VARCHAR(32) NOT NULL DEFAULT '' COMMENT '加密存储配置版本',
  size BIGINT NOT NULL DEFAULT 0 COMMENT '正文长度',
  digest VARCHAR(64) NOT NULL DEFAULT '' COMMENT '正文 SHA256',
  refs BIGINT NOT NULL DEFAULT 0 COMMENT '引用数，零表示待清理',
  updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP COMMENT '最后变更时间',
  PRIMARY KEY (id),
  KEY idx_file_reap (refs, updated_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin COMMENT='私有文件对象及引用计数';

SET @file_ddl = IF(
  (SELECT COUNT(*) FROM information_schema.columns
   WHERE table_schema=DATABASE() AND table_name='run_artifact_blobs' AND column_name='object_id')=0,
  'ALTER TABLE run_artifact_blobs ADD COLUMN object_id VARCHAR(32) NOT NULL DEFAULT '''' COMMENT ''文件对象编号，空表示数据库正文''',
  'SELECT 1');
PREPARE file_stmt FROM @file_ddl;
EXECUTE file_stmt;
DEALLOCATE PREPARE file_stmt;

SET @file_ddl = IF(
  (SELECT COUNT(*) FROM information_schema.columns
   WHERE table_schema=DATABASE() AND table_name='run_workspace_checkpoints' AND column_name='object_id')=0,
  'ALTER TABLE run_workspace_checkpoints ADD COLUMN object_id VARCHAR(32) NOT NULL DEFAULT '''' COMMENT ''文件对象编号，空表示数据库正文''',
  'SELECT 1');
PREPARE file_stmt FROM @file_ddl;
EXECUTE file_stmt;
DEALLOCATE PREPARE file_stmt;

SET @file_ddl = IF(
  (SELECT COUNT(*) FROM information_schema.columns
   WHERE table_schema=DATABASE() AND table_name='issue_images' AND column_name='object_id')=0,
  'ALTER TABLE issue_images ADD COLUMN object_id VARCHAR(32) NOT NULL DEFAULT '''' COMMENT ''文件对象编号，空表示数据库正文''',
  'SELECT 1');
PREPARE file_stmt FROM @file_ddl;
EXECUTE file_stmt;
DEALLOCATE PREPARE file_stmt;

SET @file_ddl = IF(
  (SELECT COUNT(*) FROM information_schema.columns
   WHERE table_schema=DATABASE() AND table_name='issue_attachments' AND column_name='object_id')=0,
  'ALTER TABLE issue_attachments ADD COLUMN object_id VARCHAR(32) NOT NULL DEFAULT '''' COMMENT ''文件对象编号，空表示数据库正文''',
  'SELECT 1');
PREPARE file_stmt FROM @file_ddl;
EXECUTE file_stmt;
DEALLOCATE PREPARE file_stmt;

SET @file_ddl = IF(
  (SELECT COUNT(*) FROM information_schema.columns
   WHERE table_schema=DATABASE() AND table_name='run_issue_assets' AND column_name='object_id')=0,
  'ALTER TABLE run_issue_assets ADD COLUMN object_id VARCHAR(32) NOT NULL DEFAULT '''' COMMENT ''文件对象编号，空表示数据库正文''',
  'SELECT 1');
PREPARE file_stmt FROM @file_ddl;
EXECUTE file_stmt;
DEALLOCATE PREPARE file_stmt;

SET @file_ddl = IF(
  (SELECT COUNT(*) FROM information_schema.columns
   WHERE table_schema=DATABASE() AND table_name='run_artifacts' AND column_name='mr_links')=0,
  'ALTER TABLE run_artifacts ADD COLUMN mr_links MEDIUMTEXT NOT NULL DEFAULT ('''') COMMENT ''外置交付物的规范化合并请求链接''',
  'SELECT 1');
PREPARE file_stmt FROM @file_ddl;
EXECUTE file_stmt;
DEALLOCATE PREPARE file_stmt;
