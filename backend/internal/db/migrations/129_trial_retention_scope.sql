ALTER TABLE trial_backup_retention
  ADD COLUMN backup_scope VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT 'scheduled';
