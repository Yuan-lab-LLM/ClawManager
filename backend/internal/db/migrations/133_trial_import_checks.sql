CREATE TABLE IF NOT EXISTS trial_import_checks (
  placement_id CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  backup_id CHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  revision CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  checked_ms BIGINT NOT NULL,
  verified BOOLEAN NOT NULL,
  PRIMARY KEY (placement_id,backup_id)
) ENGINE=InnoDB;
