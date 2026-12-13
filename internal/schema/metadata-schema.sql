CREATE TABLE IF NOT EXISTS pm_policy (
  policy_id BIGINT NOT NULL AUTO_INCREMENT,
  policy_name VARCHAR(256) NOT NULL,
  schema_name VARCHAR(64) NOT NULL,
  table_name VARCHAR(64) NOT NULL,
  enabled TINYINT(1) NOT NULL DEFAULT 1,
  manage_mode VARCHAR(16) NOT NULL DEFAULT 'normal',
  policy_version BIGINT NOT NULL DEFAULT 1,
  partition_type VARCHAR(32) NOT NULL,
  partition_column VARCHAR(64) NOT NULL,
  column_type VARCHAR(32) NOT NULL,
  timezone_name VARCHAR(64) NOT NULL,
  interval_unit VARCHAR(16) NOT NULL,
  interval_count INT NOT NULL,
  week_start VARCHAR(16) NOT NULL,
  retain_partitions INT NOT NULL,
  precreate_partitions INT NOT NULL,
  offline_grace_days INT NOT NULL,
  archive_schema VARCHAR(64) NOT NULL,
  archive_table_pattern VARCHAR(256) NOT NULL,
  pmin_data_action VARCHAR(32) NOT NULL,
  pmax_data_action VARCHAR(32) NOT NULL,
  delete_approval_required TINYINT(1) NOT NULL DEFAULT 0,
  policy_yaml LONGTEXT NOT NULL,
  created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  updated_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6) ON UPDATE CURRENT_TIMESTAMP(6),
  PRIMARY KEY (policy_id),
  UNIQUE KEY uk_pm_policy_name (policy_name),
  UNIQUE KEY uk_pm_policy_table (schema_name, table_name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS pm_policy_version (
  policy_version_id BIGINT NOT NULL AUTO_INCREMENT,
  policy_id BIGINT NOT NULL,
  policy_version BIGINT NOT NULL,
  effective_from DATE DEFAULT NULL,
  interval_unit VARCHAR(16) NOT NULL,
  interval_count INT NOT NULL,
  week_start VARCHAR(16) NOT NULL,
  retain_partitions INT NOT NULL,
  precreate_partitions INT NOT NULL,
  offline_grace_days INT NOT NULL,
  manage_mode VARCHAR(16) NOT NULL,
  policy_yaml LONGTEXT NOT NULL,
  created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  PRIMARY KEY (policy_version_id),
  UNIQUE KEY uk_pm_policy_version (policy_id, policy_version),
  KEY idx_pm_policy_version_effective (policy_id, effective_from)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS pm_precheck_run (
  precheck_id BIGINT NOT NULL AUTO_INCREMENT,
  policy_id BIGINT NOT NULL,
  schedule_date DATE NOT NULL,
  status VARCHAR(16) NOT NULL,
  schema_fingerprint CHAR(64) DEFAULT NULL,
  started_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  finished_at DATETIME(6) DEFAULT NULL,
  PRIMARY KEY (precheck_id),
  KEY idx_pm_precheck_policy_date (policy_id, schedule_date)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS pm_precheck_item (
  item_id BIGINT NOT NULL AUTO_INCREMENT,
  precheck_id BIGINT NOT NULL,
  check_name VARCHAR(64) NOT NULL,
  status VARCHAR(16) NOT NULL,
  message TEXT NOT NULL,
  created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  PRIMARY KEY (item_id),
  KEY idx_pm_precheck_item_run (precheck_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS pm_plan (
  plan_id BIGINT NOT NULL AUTO_INCREMENT,
  policy_id BIGINT NOT NULL,
  policy_version BIGINT NOT NULL,
  schema_name VARCHAR(64) NOT NULL,
  table_name VARCHAR(64) NOT NULL,
  plan_type VARCHAR(32) NOT NULL DEFAULT 'LIFECYCLE',
  schedule_date DATE NOT NULL,
  status VARCHAR(24) NOT NULL,
  schema_fingerprint CHAR(64) NOT NULL,
  current_schema_fingerprint CHAR(64) NOT NULL,
  created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  started_at DATETIME(6) DEFAULT NULL,
  finished_at DATETIME(6) DEFAULT NULL,
  error_message TEXT DEFAULT NULL,
  PRIMARY KEY (plan_id),
  UNIQUE KEY uk_pm_plan_table_date_version_type (schema_name, table_name, schedule_date, policy_version, plan_type),
  KEY idx_pm_plan_policy (policy_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS pm_plan_action (
  action_id BIGINT NOT NULL AUTO_INCREMENT,
  plan_id BIGINT NOT NULL,
  action_seq INT NOT NULL,
  action_type VARCHAR(48) NOT NULL,
  partition_name VARCHAR(64) DEFAULT NULL,
  partition_lower_bound VARCHAR(128) DEFAULT NULL,
  partition_upper_bound VARCHAR(128) DEFAULT NULL,
  archive_schema VARCHAR(64) DEFAULT NULL,
  archive_table VARCHAR(64) DEFAULT NULL,
  ddl_sql LONGTEXT NOT NULL,
  rollback_level VARCHAR(16) NOT NULL DEFAULT 'NONE',
  status VARCHAR(24) NOT NULL DEFAULT 'PENDING',
  retry_count INT NOT NULL DEFAULT 0,
  started_at DATETIME(6) DEFAULT NULL,
  finished_at DATETIME(6) DEFAULT NULL,
  error_message TEXT DEFAULT NULL,
  PRIMARY KEY (action_id),
  UNIQUE KEY uk_pm_plan_action_seq (plan_id, action_seq),
  KEY idx_pm_plan_action_status (plan_id, status)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS pm_archive_partition (
  archive_id BIGINT NOT NULL AUTO_INCREMENT,
  policy_id BIGINT NOT NULL,
  plan_id BIGINT NOT NULL,
  schema_name VARCHAR(64) NOT NULL,
  table_name VARCHAR(64) NOT NULL,
  partition_name VARCHAR(64) NOT NULL,
  lower_bound VARCHAR(128) DEFAULT NULL,
  upper_bound VARCHAR(128) DEFAULT NULL,
  archive_schema VARCHAR(64) NOT NULL,
  archive_table VARCHAR(64) NOT NULL,
  status VARCHAR(24) NOT NULL,
  exchanged_at DATETIME(6) DEFAULT NULL,
  offline_at DATETIME(6) DEFAULT NULL,
  delete_after DATETIME(6) DEFAULT NULL,
  dropped_at DATETIME(6) DEFAULT NULL,
  created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  PRIMARY KEY (archive_id),
  UNIQUE KEY uk_pm_archive_table (archive_schema, archive_table),
  KEY idx_pm_archive_due (status, delete_after)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS pm_table_lock (
  lock_name VARCHAR(256) NOT NULL,
  owner_token VARCHAR(64) NOT NULL,
  expires_at DATETIME(6) NOT NULL,
  updated_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6) ON UPDATE CURRENT_TIMESTAMP(6),
  PRIMARY KEY (lock_name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS pm_audit_log (
  audit_id BIGINT NOT NULL AUTO_INCREMENT,
  event_type VARCHAR(64) NOT NULL,
  object_name VARCHAR(256) NOT NULL,
  detail LONGTEXT NOT NULL,
  created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  PRIMARY KEY (audit_id),
  KEY idx_pm_audit_object (object_name, created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
