CREATE TABLE IF NOT EXISTS trial_backup_audit (
  seq BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  placement_id CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  event_ms BIGINT NOT NULL,
  actor_id BIGINT NOT NULL,
  action_name VARCHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  outcome VARCHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  object_id CHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT '',
  automated BOOLEAN NOT NULL DEFAULT 0,
  details JSON NOT NULL,
  INDEX trial_audit_placement (placement_id,seq),
  INDEX trial_audit_action (placement_id,action_name,seq)
) ENGINE=InnoDB;
