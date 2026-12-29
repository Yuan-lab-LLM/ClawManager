CREATE TABLE IF NOT EXISTS trial_backup_history (
  task_id CHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL PRIMARY KEY,
  placement_id CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  started_ms BIGINT NOT NULL,
  summary JSON NOT NULL,
  retry_payload MEDIUMBLOB NULL,
  INDEX trial_backup_by_time (placement_id, started_ms, task_id)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS trial_restore_checks (
  run_id CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  backup_id CHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  reviewer_id BIGINT NOT NULL,
  instance_id BIGINT NOT NULL,
  item VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  checked_ms BIGINT NOT NULL,
  PRIMARY KEY (run_id, backup_id, reviewer_id, instance_id, item)
) ENGINE=InnoDB;
