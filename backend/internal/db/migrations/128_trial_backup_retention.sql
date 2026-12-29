CREATE TABLE IF NOT EXISTS trial_backup_retention (
  placement_id CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL PRIMARY KEY,
  revision CHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  profile_sha256 CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  actor_id BIGINT NOT NULL,
  keep_count SMALLINT NOT NULL,
  warning_pct SMALLINT NOT NULL,
  automatic BOOLEAN NOT NULL,
  effective_ms BIGINT NOT NULL,
  last_ms BIGINT NOT NULL DEFAULT 0,
  last_count SMALLINT NOT NULL DEFAULT 0,
  last_result VARCHAR(32) NOT NULL DEFAULT ''
) ENGINE=InnoDB;
