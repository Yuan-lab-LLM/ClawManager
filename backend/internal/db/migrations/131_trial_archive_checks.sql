CREATE TABLE IF NOT EXISTS trial_archive_checks (
  placement_id CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL PRIMARY KEY,
  revision CHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  profile_sha256 CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  actor_id BIGINT NOT NULL,
  enabled BOOLEAN NOT NULL,
  clock_time CHAR(5) NOT NULL,
  weekday_no TINYINT NOT NULL,
  next_ms BIGINT NOT NULL,
  last_ms BIGINT NOT NULL DEFAULT 0,
  run_id CHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT '',
  run_actor BIGINT NOT NULL DEFAULT 0,
  run_until_ms BIGINT NOT NULL DEFAULT 0,
  last_status VARCHAR(32) NOT NULL DEFAULT '',
  verified_count INT UNSIGNED NOT NULL DEFAULT 0,
  changed_count INT UNSIGNED NOT NULL DEFAULT 0,
  unavailable_count INT UNSIGNED NOT NULL DEFAULT 0
) ENGINE=InnoDB;
