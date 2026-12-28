-- Optional additive migration for installations managing DDL separately.
CREATE TABLE IF NOT EXISTS assistant_run_alerts (
  user_id BIGINT NOT NULL DEFAULT 0 COMMENT '关闭提醒的账号 ID',
  session_id VARCHAR(64) NOT NULL DEFAULT '' COMMENT '会话 ID',
  alert_key VARCHAR(320) NOT NULL DEFAULT '' COMMENT '运行、节点、尝试、返工和状态组成的提醒实例',
  dismissed_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP COMMENT '关闭时间',
  PRIMARY KEY (user_id, session_id, alert_key),
  INDEX idx_assistant_run_alerts_session (session_id)
) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin COMMENT='会话运行提醒的个人关闭记录';
