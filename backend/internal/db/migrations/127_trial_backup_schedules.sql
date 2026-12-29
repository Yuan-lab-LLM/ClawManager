CREATE TABLE IF NOT EXISTS trial_backup_schedules (
  placement_id CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL PRIMARY KEY,
  revision CHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  profile_sha256 CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  actor_id BIGINT NOT NULL,
  enabled BOOLEAN NOT NULL,
  clock_time CHAR(5) NOT NULL,
  weekday_no TINYINT NOT NULL,
  next_ms BIGINT NOT NULL,
  last_ms BIGINT NOT NULL DEFAULT 0,
  last_task_id CHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT '',
  last_skip VARCHAR(32) NOT NULL DEFAULT ''
) ENGINE=InnoDB;
