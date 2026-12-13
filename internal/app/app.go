package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"time"

	"tidb-partition-manager/internal/config"
	"tidb-partition-manager/internal/mysqlcli"
	"tidb-partition-manager/internal/policy"
	"tidb-partition-manager/internal/schema"
	"tidb-partition-manager/internal/timewindow"
)

type App struct {
	Meta              mysqlcli.Client
	Target            mysqlcli.Client
	Log               *log.Logger
	InitBatchSize     int
	MaxInitPartitions int
}

type Check struct {
	Name    string
	OK      bool
	Message string
}

type Partition struct {
	Name        string
	Ordinal     int
	Lower       string
	Upper       string
	Description string
}

type Action struct {
	Seq           int
	Type          string
	Partition     string
	Lower         string
	Upper         string
	ArchiveSchema string
	ArchiveTable  string
	SQL           string
	Rollback      string
}

type InitSummary struct {
	StartDate      string
	AsOfDate       string
	EndDate        string
	PartitionCount int
	BatchCount     int
	FirstPartition string
	LastPartition  string
}

type PolicyChange struct {
	Field string
	Old   string
	New   string
}

type PolicyUpdateSummary struct {
	PolicyName       string
	OldVersion       int64
	NewVersion       int64
	EffectiveFrom    string
	InvalidatedPlans int
	Changes          []PolicyChange
}

func New(cfg config.Config, logger *log.Logger) *App {
	return &App{
		Meta:              mysqlcli.Client{DB: cfg.Metadata},
		Target:            mysqlcli.Client{DB: cfg.Target},
		Log:               logger,
		InitBatchSize:     cfg.Partition.InitBatchSize,
		MaxInitPartitions: cfg.Partition.MaxInitPartitions,
	}
}

func (a *App) Init(ctx context.Context) error {
	a.Log.Printf("[INFO] 初始化元数据库表")
	if err := a.Meta.Exec(ctx, schema.MetadataSQL); err != nil {
		return err
	}
	return a.upgradeMetadata(ctx)
}

func (a *App) upgradeMetadata(ctx context.Context) error {
	columnRaw, err := a.Meta.Run(ctx, "SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='pm_plan' AND COLUMN_NAME='plan_type'")
	if err != nil {
		return err
	}
	if strings.TrimSpace(columnRaw) == "0" {
		a.Log.Printf("[INFO] 元数据库升级：pm_plan增加plan_type")
		if err := a.Meta.Exec(ctx, "ALTER TABLE pm_plan ADD COLUMN plan_type VARCHAR(32) NOT NULL DEFAULT 'LIFECYCLE' AFTER table_name"); err != nil {
			return err
		}
	}
	oldIndexRaw, err := a.Meta.Run(ctx, "SELECT COUNT(*) FROM information_schema.STATISTICS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='pm_plan' AND INDEX_NAME='uk_pm_plan_table_date_version'")
	if err != nil {
		return err
	}
	if strings.TrimSpace(oldIndexRaw) != "0" {
		a.Log.Printf("[INFO] 元数据库升级：替换旧计划唯一索引")
		if err := a.Meta.Exec(ctx, "ALTER TABLE pm_plan DROP INDEX uk_pm_plan_table_date_version"); err != nil {
			return err
		}
	}
	newIndexRaw, err := a.Meta.Run(ctx, "SELECT COUNT(*) FROM information_schema.STATISTICS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='pm_plan' AND INDEX_NAME='uk_pm_plan_table_date_version_type'")
	if err != nil {
		return err
	}
	if strings.TrimSpace(newIndexRaw) == "0" {
		a.Log.Printf("[INFO] 元数据库升级：增加计划类型唯一索引")
		if err := a.Meta.Exec(ctx, "ALTER TABLE pm_plan ADD UNIQUE INDEX uk_pm_plan_table_date_version_type(schema_name,table_name,schedule_date,policy_version,plan_type)"); err != nil {
			return err
		}
	}
	manageModeRaw, err := a.Meta.Run(ctx, "SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='pm_policy' AND COLUMN_NAME='manage_mode'")
	if err != nil {
		return err
	}
	if strings.TrimSpace(manageModeRaw) == "0" {
		a.Log.Printf("[INFO] 元数据库升级：pm_policy增加manage_mode")
		if err := a.Meta.Exec(ctx, "ALTER TABLE pm_policy ADD COLUMN manage_mode VARCHAR(16) NOT NULL DEFAULT 'normal' AFTER enabled"); err != nil {
			return err
		}
	}
	// MetadataSQL creates this table for new installations. The statement is
	// repeated here so upgrades from releases that predate policy history are
	// also safe when Init is called against an existing metadata database.
	if err := a.Meta.Exec(ctx, `CREATE TABLE IF NOT EXISTS pm_policy_version (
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
UNIQUE KEY uk_pm_policy_version (policy_id,policy_version),
KEY idx_pm_policy_version_effective (policy_id,effective_from)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`); err != nil {
		return err
	}
	// Existing policies become the baseline rule. effective_from=NULL means
	// the rule applies to every historical partition before later transitions.
	if err := a.Meta.Exec(ctx, `INSERT IGNORE INTO pm_policy_version
(policy_id,policy_version,effective_from,interval_unit,interval_count,week_start,retain_partitions,precreate_partitions,offline_grace_days,manage_mode,policy_yaml)
SELECT policy_id,policy_version,NULL,interval_unit,interval_count,week_start,retain_partitions,precreate_partitions,offline_grace_days,manage_mode,policy_yaml FROM pm_policy`); err != nil {
		return err
	}
	return nil
}

func (a *App) requirePlanTypeMetadata(ctx context.Context) error {
	raw, err := a.Meta.Run(ctx, "SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='pm_plan' AND COLUMN_NAME='plan_type'")
	if err != nil {
		return fmt.Errorf("检查元数据版本失败: %w", err)
	}
	if strings.TrimSpace(raw) == "0" {
		return fmt.Errorf("元数据库尚未升级：pm_plan缺少plan_type列；请先执行 tidb-partition-manager init --config <配置文件>")
	}
	return nil
}

func (a *App) requireManageModeMetadata(ctx context.Context) error {
	raw, err := a.Meta.Run(ctx, "SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='pm_policy' AND COLUMN_NAME='manage_mode'")
	if err != nil {
		return fmt.Errorf("检查元数据版本失败: %w", err)
	}
	if strings.TrimSpace(raw) == "0" {
		return fmt.Errorf("元数据库尚未升级：pm_policy缺少manage_mode列；请先执行 tidb-partition-manager init --config <配置文件>")
	}
	return nil
}

func (a *App) requirePolicyVersionMetadata(ctx context.Context) error {
	raw, err := a.Meta.Run(ctx, "SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='pm_policy_version'")
	if err != nil {
		return fmt.Errorf("检查元数据版本失败: %w", err)
	}
	if strings.TrimSpace(raw) == "0" {
		return fmt.Errorf("元数据库尚未升级：缺少pm_policy_version；请先执行 tidb-partition-manager init --config <配置文件>")
	}
	return nil
}

func (a *App) SavePolicy(ctx context.Context, p policy.Policy) error {
	if err := a.requireManageModeMetadata(ctx); err != nil {
		return err
	}
	if err := a.requirePolicyVersionMetadata(ctx); err != nil {
		return err
	}
	enabled := 0
	if p.Enabled {
		enabled = 1
	}
	approval := 0
	if p.DeleteApprovalRequired {
		approval = 1
	}
	q := fmt.Sprintf(`START TRANSACTION;
INSERT INTO pm_policy
(policy_name,schema_name,table_name,enabled,manage_mode,partition_type,partition_column,column_type,timezone_name,interval_unit,interval_count,week_start,retain_partitions,precreate_partitions,offline_grace_days,archive_schema,archive_table_pattern,pmin_data_action,pmax_data_action,delete_approval_required,policy_yaml)
VALUES (%s,%s,%s,%d,%s,%s,%s,%s,%s,%s,%d,%s,%d,%d,%d,%s,%s,%s,%s,%d,%s)
;
INSERT INTO pm_policy_version
(policy_id,policy_version,effective_from,interval_unit,interval_count,week_start,retain_partitions,precreate_partitions,offline_grace_days,manage_mode,policy_yaml)
SELECT policy_id,policy_version,NULL,interval_unit,interval_count,week_start,retain_partitions,precreate_partitions,offline_grace_days,manage_mode,policy_yaml
FROM pm_policy WHERE policy_name=%s;
COMMIT;`,
		mysqlcli.Quote(p.Name), mysqlcli.Quote(p.Schema), mysqlcli.Quote(p.Table), enabled, mysqlcli.Quote(p.ManageMode), mysqlcli.Quote(p.PartitionType), mysqlcli.Quote(p.Column), mysqlcli.Quote(p.ColumnType), mysqlcli.Quote(p.Timezone), mysqlcli.Quote(p.Unit), p.IntervalCount, mysqlcli.Quote(p.WeekStart), p.RetainPartitions, p.PrecreatePartitions, p.OfflineGraceDays, mysqlcli.Quote(p.ArchiveSchema), mysqlcli.Quote(p.ArchiveTablePattern), mysqlcli.Quote(p.PMinDataAction), mysqlcli.Quote(p.PMaxDataAction), approval, mysqlcli.Quote(p.Raw), mysqlcli.Quote(p.Name))
	a.Log.Printf("[INFO] 创建策略 policy=%s table=%s.%s", p.Name, p.Schema, p.Table)
	if err := a.Meta.Exec(ctx, q); err != nil {
		return err
	}
	return a.audit(ctx, "POLICY_CREATE", p.Name, "策略已创建")
}

func mutablePolicyChanges(old, next policy.Policy) []PolicyChange {
	values := []struct {
		name string
		old  string
		new  string
	}{
		{"unit", old.Unit, next.Unit},
		{"count", strconv.Itoa(old.IntervalCount), strconv.Itoa(next.IntervalCount)},
		{"retainPartitions", strconv.Itoa(old.RetainPartitions), strconv.Itoa(next.RetainPartitions)},
		{"precreatePartitions", strconv.Itoa(old.PrecreatePartitions), strconv.Itoa(next.PrecreatePartitions)},
		{"offlineGraceDays", strconv.Itoa(old.OfflineGraceDays), strconv.Itoa(next.OfflineGraceDays)},
		{"manageMode", old.ManageMode, next.ManageMode},
	}
	out := make([]PolicyChange, 0, len(values))
	for _, item := range values {
		if item.old != item.new {
			out = append(out, PolicyChange{Field: item.name, Old: item.old, New: item.new})
		}
	}
	return out
}

func immutablePolicyDifference(old, next policy.Policy) string {
	values := []struct {
		name string
		old  string
		new  string
	}{
		{"metadata.name", old.Name, next.Name},
		{"enabled", strconv.FormatBool(old.Enabled), strconv.FormatBool(next.Enabled)},
		{"table.schema", old.Schema, next.Schema},
		{"table.name", old.Table, next.Table},
		{"partition.type", old.PartitionType, next.PartitionType},
		{"partition.column", old.Column, next.Column},
		{"partition.columnType", old.ColumnType, next.ColumnType},
		{"partition.timezone", old.Timezone, next.Timezone},
		{"partition.interval.weekStart", old.WeekStart, next.WeekStart},
		{"lifecycle.startDate", old.StartDate, next.StartDate},
		{"archive.schema", old.ArchiveSchema, next.ArchiveSchema},
		{"archive.tablePattern", old.ArchiveTablePattern, next.ArchiveTablePattern},
		{"pminDataAction", old.PMinDataAction, next.PMinDataAction},
		{"pmaxDataAction", old.PMaxDataAction, next.PMaxDataAction},
		{"deleteApprovalRequired", strconv.FormatBool(old.DeleteApprovalRequired), strconv.FormatBool(next.DeleteApprovalRequired)},
	}
	for _, item := range values {
		if item.old != item.new {
			return fmt.Sprintf("字段%s不允许通过policy update修改：old=%q new=%q", item.name, item.old, item.new)
		}
	}
	return ""
}

// UpdatePolicy updates only the explicitly supported lifecycle fields. A
// unit/count transition starts at the current pmax lower bound so no existing
// data partition needs to be split or rewritten.
func (a *App) UpdatePolicy(ctx context.Context, next policy.Policy, effectiveFrom string, dryRun bool) (PolicyUpdateSummary, error) {
	policyID, oldVersion, old, err := a.LoadPolicy(ctx, next.Name)
	if err != nil {
		return PolicyUpdateSummary{}, err
	}
	summary := PolicyUpdateSummary{PolicyName: old.Name, OldVersion: oldVersion, NewVersion: oldVersion + 1, Changes: mutablePolicyChanges(old, next)}
	if difference := immutablePolicyDifference(old, next); difference != "" {
		return summary, fmt.Errorf("%s；本命令仅允许修改unit、count、retainPartitions、precreatePartitions、offlineGraceDays、manageMode", difference)
	}
	if len(summary.Changes) == 0 {
		return summary, fmt.Errorf("策略内容未发生变化")
	}
	ruleChanged := old.Unit != next.Unit || old.IntervalCount != next.IntervalCount
	if ruleChanged && effectiveFrom == "" {
		return summary, fmt.Errorf("修改unit或count必须指定--effective-from YYYY-MM-DD")
	}
	if !ruleChanged && effectiveFrom != "" {
		return summary, fmt.Errorf("未修改unit/count时不应指定--effective-from")
	}
	activeRaw, err := a.Meta.Run(ctx, fmt.Sprintf("SELECT COALESCE(SUM(status IN ('RUNNING','PARTIAL_FAILED')),0),COALESCE(SUM(status='VALIDATED'),0) FROM pm_plan WHERE policy_id=%d", policyID))
	if err != nil {
		return summary, err
	}
	activeRows := mysqlcli.Rows(activeRaw)
	if len(activeRows) != 1 || len(activeRows[0]) < 2 {
		return summary, fmt.Errorf("读取当前计划状态失败")
	}
	blocking, _ := strconv.Atoi(activeRows[0][0])
	summary.InvalidatedPlans, _ = strconv.Atoi(activeRows[0][1])
	if blocking > 0 {
		return summary, fmt.Errorf("存在%d个RUNNING或PARTIAL_FAILED计划，禁止更新策略", blocking)
	}
	if ruleChanged {
		loc, err := time.LoadLocation(next.Timezone)
		if err != nil {
			return summary, err
		}
		boundary, err := time.ParseInLocation("2006-01-02", effectiveFrom, loc)
		if err != nil {
			return summary, fmt.Errorf("--effective-from必须是YYYY-MM-DD")
		}
		parts, err := a.partitions(ctx, old)
		if err != nil {
			return summary, err
		}
		if ok, message := validatePartitionLayout(old, parts); !ok {
			return summary, fmt.Errorf("更新前分区布局校验失败: %s", message)
		}
		normal := make([]Partition, 0)
		for _, part := range parts {
			if part.Name != "pmin" && part.Name != "pmax" {
				normal = append(normal, part)
			}
		}
		if len(normal) == 0 {
			return summary, fmt.Errorf("没有普通分区，无法确定策略切换边界")
		}
		want := normalizeBoundary(normal[len(normal)-1].Upper)
		if normalizeBoundary(effectiveFrom) != want {
			return summary, fmt.Errorf("--effective-from %s必须等于当前最大普通分区上界%s，不允许拆分已有分区", effectiveFrom, want)
		}
		newRule := timewindow.Rule{Unit: next.Unit, Count: next.IntervalCount, WeekStart: next.WeekStart, Location: loc}
		if !boundary.Equal(newRule.Floor(boundary)) {
			return summary, fmt.Errorf("生效边界%s未对齐新策略%s/%d的自然周期", effectiveFrom, next.Unit, next.IntervalCount)
		}
		summary.EffectiveFrom = boundary.Format("2006-01-02")
	}
	if dryRun {
		return summary, nil
	}
	effectiveSQL := "NULL"
	if summary.EffectiveFrom != "" {
		effectiveSQL = mysqlcli.Quote(summary.EffectiveFrom)
	}
	q := fmt.Sprintf(`START TRANSACTION;
UPDATE pm_policy SET policy_version=policy_version+1,manage_mode=%s,interval_unit=%s,interval_count=%d,retain_partitions=%d,precreate_partitions=%d,offline_grace_days=%d,policy_yaml=%s WHERE policy_id=%d AND policy_version=%d;
INSERT INTO pm_policy_version(policy_id,policy_version,effective_from,interval_unit,interval_count,week_start,retain_partitions,precreate_partitions,offline_grace_days,manage_mode,policy_yaml)
VALUES(%d,%d,%s,%s,%d,%s,%d,%d,%d,%s,%s);
COMMIT;`, mysqlcli.Quote(next.ManageMode), mysqlcli.Quote(next.Unit), next.IntervalCount, next.RetainPartitions, next.PrecreatePartitions, next.OfflineGraceDays, mysqlcli.Quote(next.Raw), policyID, oldVersion,
		policyID, oldVersion+1, effectiveSQL, mysqlcli.Quote(next.Unit), next.IntervalCount, mysqlcli.Quote(next.WeekStart), next.RetainPartitions, next.PrecreatePartitions, next.OfflineGraceDays, mysqlcli.Quote(next.ManageMode), mysqlcli.Quote(next.Raw))
	if err := a.Meta.Exec(ctx, q); err != nil {
		return summary, err
	}
	detail := fmt.Sprintf("version=%d->%d effective_from=%s invalidated_validated_plans=%d", oldVersion, oldVersion+1, summary.EffectiveFrom, summary.InvalidatedPlans)
	if err := a.audit(ctx, "POLICY_UPDATE", old.Name, detail); err != nil {
		return summary, err
	}
	return summary, nil
}

func (a *App) LoadPolicy(ctx context.Context, name string) (int64, int64, policy.Policy, error) {
	if err := a.requireManageModeMetadata(ctx); err != nil {
		return 0, 0, policy.Policy{}, err
	}
	if err := a.requirePolicyVersionMetadata(ctx); err != nil {
		return 0, 0, policy.Policy{}, err
	}
	// mysql is invoked with --batch --raw. Selecting a multi-line LONGTEXT in
	// the same row would therefore emit the embedded YAML newlines verbatim,
	// and mysqlcli.Rows would mistake them for additional database rows. HEX
	// keeps the value on one tab-separated line without changing its bytes.
	q := fmt.Sprintf(`SELECT policy_id,policy_version,policy_name,schema_name,table_name,enabled,partition_type,partition_column,column_type,timezone_name,interval_unit,interval_count,week_start,retain_partitions,precreate_partitions,offline_grace_days,archive_schema,archive_table_pattern,pmin_data_action,pmax_data_action,delete_approval_required,manage_mode,HEX(policy_yaml) FROM pm_policy WHERE policy_name=%s OR CONCAT(schema_name,'.',table_name)=%s LIMIT 1`, mysqlcli.Quote(name), mysqlcli.Quote(name))
	raw, err := a.Meta.Run(ctx, q)
	if err != nil {
		return 0, 0, policy.Policy{}, err
	}
	rows := mysqlcli.Rows(raw)
	if len(rows) != 1 || len(rows[0]) < 23 {
		return 0, 0, policy.Policy{}, fmt.Errorf("策略不存在: %s", name)
	}
	r := rows[0]
	id, _ := strconv.ParseInt(r[0], 10, 64)
	version, _ := strconv.ParseInt(r[1], 10, 64)
	intv, _ := strconv.Atoi(r[11])
	retain, _ := strconv.Atoi(r[13])
	pre, _ := strconv.Atoi(r[14])
	grace, _ := strconv.Atoi(r[15])
	policyYAML, decodeErr := decodeStoredPolicyYAML(r[22])
	if decodeErr != nil {
		return 0, 0, policy.Policy{}, fmt.Errorf("已保存策略%s的YAML读取失败: %w", name, decodeErr)
	}
	p := policy.Policy{Name: r[2], Schema: r[3], Table: r[4], Enabled: r[5] == "1", PartitionType: r[6], Column: r[7], ColumnType: r[8], Timezone: r[9], Unit: r[10], IntervalCount: intv, WeekStart: r[12], RetainPartitions: retain, PrecreatePartitions: pre, OfflineGraceDays: grace, ArchiveSchema: r[16], ArchiveTablePattern: r[17], PMinDataAction: r[18], PMaxDataAction: r[19], DeleteApprovalRequired: r[20] == "1", ManageMode: r[21], Raw: policyYAML}
	parsed, parseErr := policy.Parse(p.Raw)
	if parseErr != nil {
		return 0, 0, policy.Policy{}, fmt.Errorf("已保存策略%s的YAML无法解析: %w", name, parseErr)
	}
	p.StartDate = parsed.StartDate
	if p.WeekStart == "" {
		p.WeekStart = "MONDAY"
	}
	historyRaw, err := a.Meta.Run(ctx, fmt.Sprintf(`SELECT policy_version,COALESCE(DATE_FORMAT(effective_from,'%%Y-%%m-%%d'),''),interval_unit,interval_count,week_start FROM pm_policy_version WHERE policy_id=%d ORDER BY policy_version`, id))
	if err != nil {
		return 0, 0, policy.Policy{}, err
	}
	for _, h := range mysqlcli.Rows(historyRaw) {
		if len(h) < 5 {
			continue
		}
		hv, _ := strconv.ParseInt(h[0], 10, 64)
		hc, _ := strconv.Atoi(h[3])
		p.RuleVersions = append(p.RuleVersions, policy.RuleVersion{Version: hv, EffectiveFrom: h[1], Unit: h[2], IntervalCount: hc, WeekStart: h[4]})
	}
	return id, version, p, nil
}

func decodeStoredPolicyYAML(encoded string) (string, error) {
	raw, err := hex.DecodeString(encoded)
	if err != nil {
		return "", fmt.Errorf("非法的HEX编码: %w", err)
	}
	return string(raw), nil
}

func (a *App) ShowPolicy(ctx context.Context, name string) (string, error) {
	q := fmt.Sprintf("SELECT policy_yaml FROM pm_policy WHERE policy_name=%s OR CONCAT(schema_name,'.',table_name)=%s LIMIT 1", mysqlcli.Quote(name), mysqlcli.Quote(name))
	return a.Meta.Run(ctx, q)
}

func (a *App) ListPolicies(ctx context.Context) (string, error) {
	if err := a.requireManageModeMetadata(ctx); err != nil {
		return "", err
	}
	return a.Meta.Run(ctx, "SELECT policy_name,schema_name,table_name,enabled,manage_mode,policy_version,interval_unit,interval_count,retain_partitions,precreate_partitions FROM pm_policy ORDER BY policy_name")
}

func (a *App) SetPolicyEnabled(ctx context.Context, name string, enabled bool) error {
	v := 0
	event := "POLICY_DISABLE"
	if enabled {
		v = 1
		event = "POLICY_ENABLE"
	}
	q := fmt.Sprintf("UPDATE pm_policy SET enabled=%d,policy_version=policy_version+1 WHERE policy_name=%s OR CONCAT(schema_name,'.',table_name)=%s", v, mysqlcli.Quote(name), mysqlcli.Quote(name))
	if err := a.Meta.Exec(ctx, q); err != nil {
		return err
	}
	return a.audit(ctx, event, name, "")
}

func (a *App) DeletePolicy(ctx context.Context, name string) error {
	policyID, _, _, err := a.LoadPolicy(ctx, name)
	if err != nil {
		return err
	}
	checkSQL := fmt.Sprintf(`SELECT
  (SELECT COUNT(*) FROM pm_plan WHERE policy_id=%d AND status IN ('VALIDATED','RUNNING','PARTIAL_FAILED')),
  (SELECT COUNT(*) FROM pm_archive_partition WHERE policy_id=%d AND status<>'DROPPED')`, policyID, policyID)
	raw, err := a.Meta.Run(ctx, checkSQL)
	if err != nil {
		return err
	}
	rows := mysqlcli.Rows(raw)
	if len(rows) == 1 && len(rows[0]) == 2 && (rows[0][0] != "0" || rows[0][1] != "0") {
		return fmt.Errorf("策略仍有活动计划或未删除归档，禁止删除；可以先disable")
	}
	q := fmt.Sprintf("DELETE FROM pm_policy WHERE policy_name=%s OR CONCAT(schema_name,'.',table_name)=%s", mysqlcli.Quote(name), mysqlcli.Quote(name))
	if err := a.Meta.Exec(ctx, q); err != nil {
		return err
	}
	return a.audit(ctx, "POLICY_DELETE", name, "")
}

func (a *App) fingerprint(ctx context.Context, p policy.Policy) (string, error) {
	q := fmt.Sprintf("SHOW CREATE TABLE %s.%s", mysqlcli.Ident(p.Schema), mysqlcli.Ident(p.Table))
	raw, err := a.Target.Run(ctx, q)
	if err != nil {
		return "", err
	}
	s := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(s[:]), nil
}

func (a *App) Precheck(ctx context.Context, policyName, asOf string, persist bool) ([]Check, string, error) {
	return a.precheck(ctx, policyName, asOf, persist, false)
}

func (a *App) precheck(ctx context.Context, policyName, asOf string, persist, initialization bool) ([]Check, string, error) {
	policyID, _, p, err := a.LoadPolicy(ctx, policyName)
	if err != nil {
		return nil, "", err
	}
	if p.PartitionType == "NONE" {
		return nil, "", fmt.Errorf("策略%s为非分区表（partition.type=NONE），不支持precheck、plan create或partition init", policyName)
	}
	checks := []Check{}
	add := func(name string, ok bool, msg string) {
		checks = append(checks, Check{Name: name, OK: ok, Message: msg})
	}

	version, err := a.Target.Run(ctx, "SELECT VERSION()")
	add("tidb_version", err == nil && supportedTiDBVersion(version), version+"，要求TiDB 8.5及以上，或企业版8.0.11-TiDB-v7.1.9-*")
	if err != nil {
		return checks, "", err
	}

	partSQL := fmt.Sprintf(`SELECT COALESCE(PARTITION_METHOD,''),COALESCE(PARTITION_EXPRESSION,'') FROM information_schema.PARTITIONS WHERE TABLE_SCHEMA=%s AND TABLE_NAME=%s AND PARTITION_NAME IS NOT NULL ORDER BY PARTITION_ORDINAL_POSITION LIMIT 1`, mysqlcli.Quote(p.Schema), mysqlcli.Quote(p.Table))
	partRaw, partErr := a.Target.Run(ctx, partSQL)
	partRows := mysqlcli.Rows(partRaw)
	partOK := partErr == nil && len(partRows) == 1 && strings.EqualFold(partRows[0][0], "RANGE COLUMNS") && strings.EqualFold(strings.Trim(partRows[0][1], "`"), p.Column)
	add("partition_definition", partOK, partRaw)

	columnSQL := fmt.Sprintf(`SELECT UPPER(COLUMN_TYPE) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=%s AND TABLE_NAME=%s AND COLUMN_NAME=%s`, mysqlcli.Quote(p.Schema), mysqlcli.Quote(p.Table), mysqlcli.Quote(p.Column))
	columnRaw, columnErr := a.Target.Run(ctx, columnSQL)
	columnOK := columnErr == nil && columnCompatible(p.ColumnType, columnRaw)
	add("partition_column_type", columnOK, columnRaw)

	parts, partsErr := a.partitions(ctx, p)
	singlePMinSkeleton := isSinglePMinSkeleton(parts)
	singlePMin := initialization && singlePMinSkeleton
	hasMin, hasMax := false, false
	for _, part := range parts {
		if part.Name == "pmin" {
			hasMin = true
		}
		if part.Name == "pmax" && strings.EqualFold(part.Description, "MAXVALUE") {
			hasMax = true
		}
	}
	add("pmin_exists", partsErr == nil && hasMin, "要求存在pmin")
	pmaxMessage := "要求存在pmax VALUES LESS THAN (MAXVALUE)"
	if singlePMin {
		pmaxMessage = "初始化骨架为单pmin VALUES LESS THAN (MAXVALUE)，执行时创建pmax"
	} else if singlePMinSkeleton {
		pmaxMessage = "当前是单pmin MAXVALUE初始骨架；请先运行 partition init，普通precheck应在初始化后执行"
	}
	add("pmax_exists", partsErr == nil && (hasMax || singlePMin), pmaxMessage)
	layoutOK, layoutMessage := validatePartitionLayout(p, parts)
	if singlePMin {
		layoutOK = true
		layoutMessage = "单pmin MAXVALUE初始化骨架符合要求"
	} else if singlePMinSkeleton {
		layoutMessage = "单pmin MAXVALUE尚未初始化；请先运行 partition init"
	}
	add("partition_layout", partsErr == nil && layoutOK, layoutMessage)

	globalSQL := fmt.Sprintf(`SELECT COUNT(*) FROM information_schema.TIDB_INDEXES WHERE TABLE_SCHEMA=%s AND TABLE_NAME=%s AND IS_GLOBAL=1`, mysqlcli.Quote(p.Schema), mysqlcli.Quote(p.Table))
	globalRaw, globalErr := a.Target.Run(ctx, globalSQL)
	add("global_index", globalErr == nil && strings.TrimSpace(globalRaw) == "0", "global_index_count="+globalRaw)

	sentinels := []string{"pmin", "pmax"}
	if singlePMinSkeleton {
		sentinels = []string{"pmin"}
	}
	for _, sentinel := range sentinels {
		countSQL := fmt.Sprintf("SELECT COUNT(*) FROM %s.%s PARTITION (%s)", mysqlcli.Ident(p.Schema), mysqlcli.Ident(p.Table), mysqlcli.Ident(sentinel))
		countRaw, countErr := a.Target.Run(ctx, countSQL)
		add(sentinel+"_empty", countErr == nil && strings.TrimSpace(countRaw) == "0", "row_count="+countRaw)
	}
	if singlePMinSkeleton {
		if initialization {
			add("pmax_empty", true, "单pmin初始化骨架中尚无pmax，无需检查")
		} else {
			add("pmax_empty", false, "pmax尚未创建；请先运行 partition init")
		}
	}

	if p.MaintainsRetention() {
		archiveSQL := fmt.Sprintf("SELECT COUNT(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME=%s", mysqlcli.Quote(p.ArchiveSchema))
		archiveRaw, archiveErr := a.Target.Run(ctx, archiveSQL)
		add("archive_schema", archiveErr == nil && strings.TrimSpace(archiveRaw) == "1", "schema="+p.ArchiveSchema)
	} else {
		add("archive_schema", true, "manageMode=append不执行归档与清理，无需检查归档库")
	}

	fp, fpErr := a.fingerprint(ctx, p)
	add("schema_fingerprint", fpErr == nil, fp)
	status := "PASSED"
	for _, c := range checks {
		checkStatus := "PASS"
		if !c.OK {
			checkStatus = "FAIL"
			status = "FAILED"
		}
		a.Log.Printf("[PRECHECK] status=%s item=%s result=%s", checkStatus, c.Name, c.Message)
	}
	if persist {
		idRaw, e := a.Meta.Run(ctx, fmt.Sprintf("INSERT INTO pm_precheck_run(policy_id,schedule_date,status,schema_fingerprint,finished_at) VALUES(%d,%s,%s,%s,NOW(6)); SELECT LAST_INSERT_ID();", policyID, mysqlcli.Quote(asOf), mysqlcli.Quote(status), mysqlcli.Quote(fp)))
		if e != nil {
			return checks, fp, e
		}
		idRows := mysqlcli.Rows(idRaw)
		if len(idRows) == 0 {
			return checks, fp, fmt.Errorf("未取得precheck_id")
		}
		preID := idRows[len(idRows)-1][0]
		for _, c := range checks {
			st := "PASSED"
			if !c.OK {
				st = "FAILED"
			}
			_ = a.Meta.Exec(ctx, fmt.Sprintf("INSERT INTO pm_precheck_item(precheck_id,check_name,status,message) VALUES(%s,%s,%s,%s)", preID, mysqlcli.Quote(c.Name), mysqlcli.Quote(st), mysqlcli.Quote(c.Message)))
		}
	}
	if status != "PASSED" {
		return checks, fp, fmt.Errorf("预检查失败：%s", failedCheckSummary(checks))
	}
	return checks, fp, nil
}

func failedCheckSummary(checks []Check) string {
	failed := make([]string, 0)
	for _, c := range checks {
		if !c.OK {
			message := strings.TrimSpace(c.Message)
			if message == "" {
				message = "无详细信息"
			}
			failed = append(failed, fmt.Sprintf("%s=%s", c.Name, message))
		}
	}
	if len(failed) == 0 {
		return "未识别到失败项，请查看PRECHECK日志"
	}
	return strings.Join(failed, "; ")
}

func columnCompatible(expected, actual string) bool {
	e := strings.ToUpper(strings.TrimSpace(expected))
	a := strings.ToUpper(strings.TrimSpace(actual))
	if e == "DATETIME" {
		return a == "DATETIME" || a == "DATETIME(0)"
	}
	return e == a
}

func (a *App) partitions(ctx context.Context, p policy.Policy) ([]Partition, error) {
	q := fmt.Sprintf(`SELECT PARTITION_NAME,PARTITION_ORDINAL_POSITION,PARTITION_DESCRIPTION FROM information_schema.PARTITIONS WHERE TABLE_SCHEMA=%s AND TABLE_NAME=%s AND PARTITION_NAME IS NOT NULL ORDER BY PARTITION_ORDINAL_POSITION`, mysqlcli.Quote(p.Schema), mysqlcli.Quote(p.Table))
	raw, err := a.Target.Run(ctx, q)
	if err != nil {
		return nil, err
	}
	rows := mysqlcli.Rows(raw)
	out := make([]Partition, 0, len(rows))
	prev := "MINVALUE"
	for _, r := range rows {
		if len(r) < 3 {
			continue
		}
		ord, _ := strconv.Atoi(r[1])
		desc := strings.TrimSpace(r[2])
		upper := strings.Trim(desc, "'\"")
		out = append(out, Partition{Name: r[0], Ordinal: ord, Lower: prev, Upper: upper, Description: upper})
		prev = upper
	}
	return out, nil
}

func (a *App) Plan(ctx context.Context, policyName, asOf string, dryRun bool) (int64, []Action, error) {
	policyID, version, p, err := a.LoadPolicy(ctx, policyName)
	if err != nil {
		return 0, nil, err
	}
	if !p.Enabled {
		return 0, nil, fmt.Errorf("策略未启用")
	}
	if p.PartitionType == "NONE" {
		return 0, nil, fmt.Errorf("策略%s为非分区表（partition.type=NONE），无需生成生命周期计划", policyName)
	}
	a.Log.Printf("[INFO] 生命周期计划模式 manageMode=%s retention=%t precreation=%t", p.ManageMode, p.MaintainsRetention(), p.MaintainsPrecreation())
	if !dryRun {
		if err := a.requirePlanTypeMetadata(ctx); err != nil {
			return 0, nil, err
		}
	}
	checks, fp, err := a.Precheck(ctx, policyName, asOf, !dryRun)
	_ = checks
	if err != nil {
		return 0, nil, err
	}
	if !dryRun {
		if err := a.ensureNoActivePlan(ctx, p); err != nil {
			return 0, nil, err
		}
	}
	loc, err := time.LoadLocation(p.Timezone)
	if err != nil {
		return 0, nil, err
	}
	asOfTime, err := time.ParseInLocation("2006-01-02", asOf, loc)
	if err != nil {
		return 0, nil, fmt.Errorf("--as-of必须是YYYY-MM-DD")
	}
	rule, err := partitionRuleAt(p, asOfTime, loc)
	if err != nil {
		return 0, nil, err
	}
	parts, err := a.partitions(ctx, p)
	if err != nil {
		return 0, nil, err
	}
	normal := []Partition{}
	for _, pt := range parts {
		if pt.Name != "pmin" && pt.Name != "pmax" {
			normal = append(normal, pt)
		}
	}
	currentLower, err := locateCurrentPartitionLowerByPolicy(asOfTime, normal, p, loc)
	if err != nil {
		return 0, nil, err
	}
	currentUpper, err := nextPolicyBoundary(p, currentLower, loc)
	if err != nil {
		return 0, nil, err
	}
	a.Log.Printf("[INFO] 调度日期%s使用生效规则%s/%d，周期[%s,%s)", asOf, rule.Unit, rule.Count, currentLower.Format("2006-01-02"), currentUpper.Format("2006-01-02"))
	lastManagedUpper := ""
	if p.MaintainsPrecreation() {
		lastManagedUpper, err = ensurePlanContinuityByPolicy(parts, normal, currentLower, p, loc, asOf)
		if err != nil {
			return 0, nil, err
		}
	}
	offline := []Partition{}
	if p.MaintainsRetention() {
		offline, err = selectOfflinePartitions(normal, currentLower, p.RetainPartitions, rule, loc)
		if err != nil {
			return 0, nil, err
		}
	}
	actions := []Action{}
	seq := 0
	add := func(ac Action) { seq++; ac.Seq = seq; actions = append(actions, ac) }
	for _, pt := range offline {
		archive := p.ArchiveTable(pt.Name)
		add(Action{Type: "CREATE_ARCHIVE_TABLE", Partition: pt.Name, Lower: pt.Lower, Upper: pt.Upper, ArchiveSchema: p.ArchiveSchema, ArchiveTable: archive, SQL: fmt.Sprintf("CREATE TABLE %s.%s LIKE %s.%s", mysqlcli.Ident(p.ArchiveSchema), mysqlcli.Ident(archive), mysqlcli.Ident(p.Schema), mysqlcli.Ident(p.Table)), Rollback: "FULL"})
		add(Action{Type: "REMOVE_ARCHIVE_PARTITIONING", Partition: pt.Name, Lower: pt.Lower, Upper: pt.Upper, ArchiveSchema: p.ArchiveSchema, ArchiveTable: archive, SQL: fmt.Sprintf("ALTER TABLE %s.%s REMOVE PARTITIONING", mysqlcli.Ident(p.ArchiveSchema), mysqlcli.Ident(archive)), Rollback: "FULL"})
		add(Action{Type: "EXCHANGE_PARTITION", Partition: pt.Name, Lower: pt.Lower, Upper: pt.Upper, ArchiveSchema: p.ArchiveSchema, ArchiveTable: archive, SQL: fmt.Sprintf("ALTER TABLE %s.%s EXCHANGE PARTITION %s WITH TABLE %s.%s", mysqlcli.Ident(p.Schema), mysqlcli.Ident(p.Table), mysqlcli.Ident(pt.Name), mysqlcli.Ident(p.ArchiveSchema), mysqlcli.Ident(archive)), Rollback: "PARTIAL"})
		add(Action{Type: "ADVANCE_PMIN", Partition: pt.Name, Lower: pt.Lower, Upper: pt.Upper, ArchiveSchema: p.ArchiveSchema, ArchiveTable: archive, SQL: fmt.Sprintf("ALTER TABLE %s.%s REORGANIZE PARTITION %s,%s INTO (PARTITION %s VALUES LESS THAN (%s))", mysqlcli.Ident(p.Schema), mysqlcli.Ident(p.Table), mysqlcli.Ident("pmin"), mysqlcli.Ident(pt.Name), mysqlcli.Ident("pmin"), mysqlcli.Quote(pt.Upper)), Rollback: "PARTIAL"})
	}
	if p.MaintainsPrecreation() {
		// 保障当前分区以及其后的N个预建分区存在。pmax存在时只能通过REORGANIZE追加。
		existingUpper := map[string]bool{}
		lastUpper := lastManagedUpper
		for _, pt := range normal {
			existingUpper[normalizeBoundary(pt.Upper)] = true
		}
		defs := []string{}
		lower := currentLower
		for i := 0; i <= p.PrecreatePartitions; i++ {
			periodRule, e := partitionRuleAt(p, lower, loc)
			if e != nil {
				return 0, nil, e
			}
			upper, e := nextPolicyBoundary(p, lower, loc)
			if e != nil {
				return 0, nil, e
			}
			// 日期周期统一输出YYYY-MM-DD，避免DATETIME边界出现无意义的时分秒。
			upperS := upper.Format("2006-01-02")
			if existingUpper[normalizeBoundary(upperS)] {
				lower = upper
				continue
			}
			if lastUpper != "" {
				lu, e := timewindow.ParseDate(lastUpper, loc)
				if e == nil && !upper.After(lu) {
					return 0, nil, fmt.Errorf("缺失分区%s位于现有最大普通分区之前，拒绝自动修复", periodRule.Name(lower))
				}
			}
			defs = append(defs, fmt.Sprintf("PARTITION %s VALUES LESS THAN (%s)", mysqlcli.Ident(periodRule.Name(lower)), mysqlcli.Quote(upperS)))
			lower = upper
		}
		if len(defs) > 0 {
			defs = append(defs, fmt.Sprintf("PARTITION %s VALUES LESS THAN (MAXVALUE)", mysqlcli.Ident("pmax")))
			add(Action{Type: "PRECREATE_PARTITIONS", Partition: "pmax", SQL: fmt.Sprintf("ALTER TABLE %s.%s REORGANIZE PARTITION %s INTO (%s)", mysqlcli.Ident(p.Schema), mysqlcli.Ident(p.Table), mysqlcli.Ident("pmax"), strings.Join(defs, ",")), Rollback: "PARTIAL"})
		}
	}
	if p.MaintainsRetention() {
		// 已超过宽限期的归档表进入物理删除计划。
		dueSQL := fmt.Sprintf(`SELECT archive_schema,archive_table,partition_name,COALESCE(lower_bound,''),COALESCE(upper_bound,'') FROM pm_archive_partition WHERE policy_id=%d AND status='OFFLINE' AND delete_after<=%s`, policyID, mysqlcli.Quote(asOf+" 23:59:59"))
		dueRaw, e := a.Meta.Run(ctx, dueSQL)
		if e != nil {
			return 0, nil, e
		}
		for _, r := range mysqlcli.Rows(dueRaw) {
			if len(r) < 5 {
				continue
			}
			add(Action{Type: "DROP_ARCHIVE_TABLE", Partition: r[2], Lower: r[3], Upper: r[4], ArchiveSchema: r[0], ArchiveTable: r[1], SQL: fmt.Sprintf("DROP TABLE IF EXISTS %s.%s", mysqlcli.Ident(r[0]), mysqlcli.Ident(r[1])), Rollback: "NONE"})
		}
	}
	if dryRun {
		return 0, actions, nil
	}
	planID, err := a.persistPlan(ctx, policyID, version, p, "LIFECYCLE", asOf, fp, actions)
	if err != nil {
		return planID, actions, err
	}
	_ = a.audit(ctx, "PLAN_CREATE", fmt.Sprint(planID), fmt.Sprintf("%s actions=%d", policyName, len(actions)))
	return planID, actions, nil
}

func (a *App) persistPlan(ctx context.Context, policyID, version int64, p policy.Policy, planType, asOf, fingerprint string, actions []Action) (int64, error) {
	planRaw, err := a.Meta.Run(ctx, fmt.Sprintf("INSERT INTO pm_plan(policy_id,policy_version,schema_name,table_name,plan_type,schedule_date,status,schema_fingerprint,current_schema_fingerprint) VALUES(%d,%d,%s,%s,%s,%s,'VALIDATED',%s,%s);SELECT LAST_INSERT_ID();", policyID, version, mysqlcli.Quote(p.Schema), mysqlcli.Quote(p.Table), mysqlcli.Quote(planType), mysqlcli.Quote(asOf), mysqlcli.Quote(fingerprint), mysqlcli.Quote(fingerprint)))
	if err != nil {
		return 0, err
	}
	rows := mysqlcli.Rows(planRaw)
	if len(rows) == 0 {
		return 0, fmt.Errorf("未取得plan_id")
	}
	planID, _ := strconv.ParseInt(rows[len(rows)-1][0], 10, 64)
	for _, ac := range actions {
		q := fmt.Sprintf(`INSERT INTO pm_plan_action(plan_id,action_seq,action_type,partition_name,partition_lower_bound,partition_upper_bound,archive_schema,archive_table,ddl_sql,rollback_level) VALUES(%d,%d,%s,%s,%s,%s,%s,%s,%s,%s)`, planID, ac.Seq, mysqlcli.Quote(ac.Type), mysqlcli.Quote(ac.Partition), mysqlcli.Quote(ac.Lower), mysqlcli.Quote(ac.Upper), mysqlcli.Quote(ac.ArchiveSchema), mysqlcli.Quote(ac.ArchiveTable), mysqlcli.Quote(ac.SQL), mysqlcli.Quote(ac.Rollback))
		if err := a.Meta.Exec(ctx, q); err != nil {
			return planID, err
		}
	}
	return planID, nil
}

func (a *App) InitPartitions(ctx context.Context, policyName, startDate, asOf string, dryRun bool) (int64, InitSummary, []Action, error) {
	policyID, version, p, err := a.LoadPolicy(ctx, policyName)
	if err != nil {
		return 0, InitSummary{}, nil, err
	}
	if !p.Enabled {
		return 0, InitSummary{}, nil, fmt.Errorf("策略未启用")
	}
	if p.PartitionType == "NONE" {
		return 0, InitSummary{}, nil, fmt.Errorf("策略%s为非分区表（partition.type=NONE），不支持partition init", policyName)
	}
	a.Log.Printf("[INFO] 分区初始化模式 manageMode=%s precreation=%t", p.ManageMode, p.MaintainsPrecreation())
	if !dryRun {
		if err := a.requirePlanTypeMetadata(ctx); err != nil {
			return 0, InitSummary{}, nil, err
		}
	}
	a.Log.Printf("[INFO] partition init使用初始化专用预检查，支持单pmin MAXVALUE和pmin+pmax骨架")
	_, fingerprint, err := a.precheck(ctx, policyName, asOf, !dryRun, true)
	if err != nil {
		return 0, InitSummary{}, nil, err
	}
	parts, err := a.partitions(ctx, p)
	if err != nil {
		return 0, InitSummary{}, nil, err
	}
	for _, part := range parts {
		a.Log.Printf("[INFO] 初始化分区现状 name=%q ordinal=%d lower=%q upper=%q description=%q", part.Name, part.Ordinal, part.Lower, part.Upper, part.Description)
	}
	singlePMin := isSinglePMinSkeleton(parts)
	dualSentinels := len(parts) == 2 && parts[0].Name == "pmin" && parts[1].Name == "pmax" && strings.EqualFold(parts[1].Description, "MAXVALUE")
	if !singlePMin && !dualSentinels {
		return 0, InitSummary{}, nil, fmt.Errorf("初始化要求二选一：单个pmin VALUES LESS THAN (MAXVALUE)，或空的pmin+pmax；当前分区数=%d", len(parts))
	}
	if singlePMin {
		a.Log.Printf("[INFO] 识别到单pmin MAXVALUE骨架，首批将执行 REORGANIZE PARTITION pmin")
	} else {
		a.Log.Printf("[INFO] 识别到pmin+pmax骨架，首批将执行 REORGANIZE PARTITION pmin,pmax")
	}
	if !dryRun {
		if err := a.ensureNoActivePlan(ctx, p); err != nil {
			return 0, InitSummary{}, nil, err
		}
	}
	loc, err := time.LoadLocation(p.Timezone)
	if err != nil {
		return 0, InitSummary{}, nil, err
	}
	start, err := time.ParseInLocation("2006-01-02", startDate, loc)
	if err != nil {
		return 0, InitSummary{}, nil, fmt.Errorf("--start-date必须是YYYY-MM-DD")
	}
	asOfTime, err := time.ParseInLocation("2006-01-02", asOf, loc)
	if err != nil {
		return 0, InitSummary{}, nil, fmt.Errorf("--as-of必须是YYYY-MM-DD")
	}
	rule := timewindow.Rule{Unit: p.Unit, Count: p.IntervalCount, WeekStart: p.WeekStart, Location: loc}
	if !start.Equal(rule.Floor(start)) {
		return 0, InitSummary{}, nil, fmt.Errorf("start-date %s不是%s分区边界，建议使用%s", startDate, p.Unit, rule.Floor(start).Format("2006-01-02"))
	}
	initPolicy := policyForInitialization(p)
	summary, actions, err := buildInitializationActions(initPolicy, start, asOfTime, a.InitBatchSize, a.MaxInitPartitions, singlePMin)
	if err != nil {
		return 0, InitSummary{}, nil, err
	}
	if dryRun {
		return 0, summary, actions, nil
	}
	planID, err := a.persistPlan(ctx, policyID, version, p, "INITIALIZE", asOf, fingerprint, actions)
	if err != nil {
		return planID, summary, actions, err
	}
	_ = a.audit(ctx, "PARTITION_INITIALIZE_PLAN", fmt.Sprint(planID), fmt.Sprintf("%s start=%s as_of=%s partitions=%d", policyName, startDate, asOf, summary.PartitionCount))
	return planID, summary, actions, nil
}

func policyForInitialization(p policy.Policy) policy.Policy {
	if !p.MaintainsPrecreation() {
		p.PrecreatePartitions = 0
	}
	return p
}

func (a *App) ensureNoActivePlan(ctx context.Context, p policy.Policy) error {
	q := fmt.Sprintf("SELECT COUNT(*) FROM pm_plan WHERE schema_name=%s AND table_name=%s AND status IN ('VALIDATED','RUNNING','PARTIAL_FAILED')", mysqlcli.Quote(p.Schema), mysqlcli.Quote(p.Table))
	raw, err := a.Meta.Run(ctx, q)
	if err != nil {
		return err
	}
	if strings.TrimSpace(raw) != "0" {
		return fmt.Errorf("表%s.%s存在未结束计划，请先处理或删除", p.Schema, p.Table)
	}
	return nil
}

func buildInitializationActions(p policy.Policy, start, asOf time.Time, batchSize, maxPartitions int, singlePMin bool) (InitSummary, []Action, error) {
	if batchSize < 1 || maxPartitions < 1 || batchSize > maxPartitions {
		return InitSummary{}, nil, fmt.Errorf("初始化分批参数无效")
	}
	if asOf.Before(start) {
		return InitSummary{}, nil, fmt.Errorf("--as-of不能早于--start-date")
	}
	rule := timewindow.Rule{Unit: p.Unit, Count: p.IntervalCount, WeekStart: p.WeekStart, Location: start.Location()}
	starts := make([]time.Time, 0)
	for cur := start; !cur.After(asOf); cur = rule.Add(cur, 1) {
		starts = append(starts, cur)
		if len(starts) > maxPartitions {
			return InitSummary{}, nil, fmt.Errorf("初始化普通分区数超过安全上限%d，请调整start-date或partition.max_init_partitions", maxPartitions)
		}
	}
	for i := 0; i < p.PrecreatePartitions; i++ {
		starts = append(starts, rule.Add(starts[len(starts)-1], 1))
		if len(starts) > maxPartitions {
			return InitSummary{}, nil, fmt.Errorf("包含预建分区后数量超过安全上限%d", maxPartitions)
		}
	}
	actions := make([]Action, 0, (len(starts)+batchSize-1)/batchSize)
	for offset := 0; offset < len(starts); offset += batchSize {
		end := offset + batchSize
		if end > len(starts) {
			end = len(starts)
		}
		defs := make([]string, 0, end-offset+2)
		actionType := "INITIALIZE_APPEND_PARTITIONS"
		reorganize := mysqlcli.Ident("pmax")
		if offset == 0 {
			actionType = "INITIALIZE_BASE_PARTITIONS"
			if singlePMin {
				actionType = "INITIALIZE_BASE_FROM_PMIN"
				reorganize = mysqlcli.Ident("pmin")
			} else {
				reorganize = mysqlcli.Ident("pmin") + "," + mysqlcli.Ident("pmax")
			}
			defs = append(defs, fmt.Sprintf("PARTITION %s VALUES LESS THAN (%s)", mysqlcli.Ident("pmin"), mysqlcli.Quote(start.Format("2006-01-02"))))
		}
		for _, lower := range starts[offset:end] {
			upper := rule.Add(lower, 1)
			defs = append(defs, fmt.Sprintf("PARTITION %s VALUES LESS THAN (%s)", mysqlcli.Ident(rule.Name(lower)), mysqlcli.Quote(upper.Format("2006-01-02"))))
		}
		defs = append(defs, fmt.Sprintf("PARTITION %s VALUES LESS THAN (MAXVALUE)", mysqlcli.Ident("pmax")))
		batchUpper := rule.Add(starts[end-1], 1)
		actions = append(actions, Action{
			Seq:       len(actions) + 1,
			Type:      actionType,
			Partition: "pmax",
			Lower:     starts[offset].Format("2006-01-02"),
			Upper:     batchUpper.Format("2006-01-02"),
			SQL:       fmt.Sprintf("ALTER TABLE %s.%s REORGANIZE PARTITION %s INTO (%s)", mysqlcli.Ident(p.Schema), mysqlcli.Ident(p.Table), reorganize, strings.Join(defs, ",")),
			Rollback:  "PARTIAL",
		})
	}
	endBoundary := rule.Add(starts[len(starts)-1], 1)
	return InitSummary{
		StartDate:      start.Format("2006-01-02"),
		AsOfDate:       asOf.Format("2006-01-02"),
		EndDate:        endBoundary.Format("2006-01-02"),
		PartitionCount: len(starts),
		BatchCount:     len(actions),
		FirstPartition: rule.Name(starts[0]),
		LastPartition:  rule.Name(starts[len(starts)-1]),
	}, actions, nil
}

func partitionRuleAt(p policy.Policy, at time.Time, loc *time.Location) (timewindow.Rule, error) {
	selected := policy.RuleVersion{Unit: p.Unit, IntervalCount: p.IntervalCount, WeekStart: p.WeekStart}
	if len(p.RuleVersions) > 0 {
		selected = p.RuleVersions[0]
	}
	for _, item := range p.RuleVersions {
		if item.EffectiveFrom == "" {
			continue
		}
		effective, err := time.ParseInLocation("2006-01-02", item.EffectiveFrom, loc)
		if err != nil {
			return timewindow.Rule{}, fmt.Errorf("策略版本%d生效日期无效: %v", item.Version, err)
		}
		if !at.Before(effective) {
			selected = item
		}
	}
	if selected.IntervalCount < 1 || selected.Unit == "" {
		return timewindow.Rule{}, fmt.Errorf("调度日期%s未找到有效的分区规则", at.Format("2006-01-02"))
	}
	return timewindow.Rule{Unit: selected.Unit, Count: selected.IntervalCount, WeekStart: selected.WeekStart, Location: loc}, nil
}

// nextPolicyBoundary advances one period using the rule effective at lower.
// If a future transition lies inside that period, the transition itself is
// used as the boundary so a generated partition never crosses two policies.
func nextPolicyBoundary(p policy.Policy, lower time.Time, loc *time.Location) (time.Time, error) {
	rule, err := partitionRuleAt(p, lower, loc)
	if err != nil {
		return time.Time{}, err
	}
	next := rule.Add(lower, 1)
	for _, item := range p.RuleVersions {
		if item.EffectiveFrom == "" {
			continue
		}
		effective, err := time.ParseInLocation("2006-01-02", item.EffectiveFrom, loc)
		if err != nil {
			return time.Time{}, fmt.Errorf("策略版本%d生效日期无效: %v", item.Version, err)
		}
		if effective.After(lower) && effective.Before(next) {
			next = effective
		}
	}
	return next, nil
}

func locateCurrentPartitionLowerByPolicy(asOf time.Time, normal []Partition, p policy.Policy, loc *time.Location) (time.Time, error) {
	if len(normal) == 0 {
		return time.Time{}, fmt.Errorf("没有普通分区，无法定位--as-of所属周期；请先运行partition init")
	}
	firstLower, err := timewindow.ParseDate(normal[0].Lower, loc)
	if err != nil {
		return time.Time{}, fmt.Errorf("解析首个普通分区%s下界失败: %w", normal[0].Name, err)
	}
	if asOf.Before(firstLower) {
		return time.Time{}, fmt.Errorf("--as-of %s早于首个普通分区下界%s，不能生成生命周期计划", asOf.Format("2006-01-02"), firstLower.Format("2006-01-02"))
	}
	for _, pt := range normal {
		lower, err := timewindow.ParseDate(pt.Lower, loc)
		if err != nil {
			return time.Time{}, fmt.Errorf("解析分区%s下界失败: %w", pt.Name, err)
		}
		upper, err := timewindow.ParseDate(pt.Upper, loc)
		if err != nil {
			return time.Time{}, fmt.Errorf("解析分区%s上界失败: %w", pt.Name, err)
		}
		if !asOf.Before(lower) && asOf.Before(upper) {
			return lower, nil
		}
	}
	lastUpper, err := timewindow.ParseDate(normal[len(normal)-1].Upper, loc)
	if err != nil {
		return time.Time{}, fmt.Errorf("解析最后普通分区%s上界失败: %w", normal[len(normal)-1].Name, err)
	}
	current := lastUpper
	for i := 0; i < 8192; i++ {
		next, err := nextPolicyBoundary(p, current, loc)
		if err != nil {
			return time.Time{}, err
		}
		if asOf.Before(next) {
			return current, nil
		}
		current = next
	}
	return time.Time{}, fmt.Errorf("--as-of %s距离最后普通分区上界%s过远，超过8192个策略周期", asOf.Format("2006-01-02"), lastUpper.Format("2006-01-02"))
}

func ensurePlanContinuityByPolicy(parts, normal []Partition, currentLower time.Time, p policy.Policy, loc *time.Location, asOf string) (string, error) {
	if len(parts) < 2 {
		return "", fmt.Errorf("缺少pmin/pmax，无法检查分区连续性")
	}
	lastUpper := parts[0].Upper
	if len(normal) > 0 {
		lastUpper = normal[len(normal)-1].Upper
	}
	lastBoundary, err := timewindow.ParseDate(lastUpper, loc)
	if err != nil {
		return "", fmt.Errorf("无法解析最后普通分区上界%s: %w", lastUpper, err)
	}
	if lastBoundary.Before(currentLower) {
		return "", fmt.Errorf("--as-of %s会造成分区不连续：最后普通分区上界为%s，当前周期从%s开始；请先使用 --as-of %s 生成计划补齐分区", asOf, lastBoundary.Format("2006-01-02"), currentLower.Format("2006-01-02"), lastBoundary.Format("2006-01-02"))
	}
	rule, err := partitionRuleAt(p, lastBoundary, loc)
	if err != nil {
		return "", err
	}
	if !lastBoundary.Equal(rule.Floor(lastBoundary)) {
		return "", fmt.Errorf("最后普通分区上界%s未对齐当时生效的%s/%d周期，拒绝生成计划", lastBoundary.Format("2006-01-02"), rule.Unit, rule.Count)
	}
	return lastUpper, nil
}

// locateCurrentPartitionLower以表中已有普通分区为锚点定位as-of所属周期。
// 不能直接使用Rule.Floor：MONTH/6、YEAR/2、WEEK/2等多单位周期的起点
// 取决于初始化时选定的锚点，而不是自然月、自然年或自然周边界。
func locateCurrentPartitionLower(asOf time.Time, normal []Partition, rule timewindow.Rule, loc *time.Location) (time.Time, error) {
	if len(normal) == 0 {
		return time.Time{}, fmt.Errorf("没有普通分区，无法定位--as-of所属周期；请先运行partition init")
	}
	firstLower, err := timewindow.ParseDate(normal[0].Lower, loc)
	if err != nil {
		return time.Time{}, fmt.Errorf("解析首个普通分区%s下界失败: %w", normal[0].Name, err)
	}
	if asOf.Before(firstLower) {
		return time.Time{}, fmt.Errorf("--as-of %s早于首个普通分区下界%s，不能生成生命周期计划", asOf.Format("2006-01-02"), firstLower.Format("2006-01-02"))
	}

	for _, pt := range normal {
		lower, err := timewindow.ParseDate(pt.Lower, loc)
		if err != nil {
			return time.Time{}, fmt.Errorf("解析分区%s下界失败: %w", pt.Name, err)
		}
		upper, err := timewindow.ParseDate(pt.Upper, loc)
		if err != nil {
			return time.Time{}, fmt.Errorf("解析分区%s上界失败: %w", pt.Name, err)
		}
		if !asOf.Before(lower) && asOf.Before(upper) {
			return lower, nil
		}
	}

	last := normal[len(normal)-1]
	lastUpper, err := timewindow.ParseDate(last.Upper, loc)
	if err != nil {
		return time.Time{}, fmt.Errorf("解析最后普通分区%s上界失败: %w", last.Name, err)
	}
	if asOf.Before(lastUpper) {
		return time.Time{}, fmt.Errorf("--as-of %s未落入任何已有普通分区，现有分区边界可能不连续", asOf.Format("2006-01-02"))
	}

	// as-of位于当前最大普通分区之后时，从最后上界按策略步长向前推演。
	current := lastUpper
	for i := 0; i < 8192; i++ {
		next := rule.Add(current, 1)
		if asOf.Before(next) {
			return current, nil
		}
		current = next
	}
	return time.Time{}, fmt.Errorf("--as-of %s距离最后普通分区上界%s过远，超过8192个策略周期", asOf.Format("2006-01-02"), lastUpper.Format("2006-01-02"))
}

// selectOfflinePartitions按计划执行后的目标状态计算历史保留范围。
// retain只表示当前分区之前保留的历史分区数，当前分区本身不占用retain名额。
func selectOfflinePartitions(normal []Partition, currentLower time.Time, retain int, rule timewindow.Rule, loc *time.Location) ([]Partition, error) {
	earliestKeptLower := rule.Add(currentLower, -retain)
	offline := make([]Partition, 0)
	for _, pt := range normal {
		upper, err := timewindow.ParseDate(pt.Upper, loc)
		if err != nil {
			return nil, fmt.Errorf("解析分区%s上界失败: %w", pt.Name, err)
		}
		if !upper.After(earliestKeptLower) {
			offline = append(offline, pt)
		}
	}
	return offline, nil
}

// ensurePlanContinuity防止--as-of跳过尚未创建的日期周期。返回当前最后普通边界，
// 当普通分区为空时返回pmin上界，供后续REORGANIZE pmax连续追加。
func ensurePlanContinuity(parts, normal []Partition, currentLower time.Time, rule timewindow.Rule, loc *time.Location, asOf string) (string, error) {
	if len(parts) < 2 {
		return "", fmt.Errorf("缺少pmin/pmax，无法检查分区连续性")
	}
	lastUpper := parts[0].Upper
	if len(normal) > 0 {
		lastUpper = normal[len(normal)-1].Upper
	}
	lastBoundary, err := timewindow.ParseDate(lastUpper, loc)
	if err != nil {
		return "", fmt.Errorf("无法解析最后普通分区上界%s: %w", lastUpper, err)
	}
	if lastBoundary.Before(currentLower) {
		suggested := lastBoundary.Format("2006-01-02")
		return "", fmt.Errorf("--as-of %s会造成分区不连续：最后普通分区上界为%s，当前周期从%s开始；请先使用 --as-of %s 生成计划补齐分区", asOf, lastBoundary.Format("2006-01-02"), currentLower.Format("2006-01-02"), suggested)
	}
	// 最后边界必须自身落在策略周期边界上，避免从异常日期继续扩展。
	if !lastBoundary.Equal(rule.Floor(lastBoundary)) {
		return "", fmt.Errorf("最后普通分区上界%s未对齐%s周期，拒绝生成计划", lastBoundary.Format("2006-01-02"), rule.Unit)
	}
	return lastUpper, nil
}

func (a *App) Execute(ctx context.Context, planID int64, dryRun bool) error {
	q := fmt.Sprintf(`SELECT p.policy_id,p.policy_version,p.schema_name,p.table_name,p.current_schema_fingerprint,p.status,po.policy_name,po.offline_grace_days FROM pm_plan p JOIN pm_policy po ON po.policy_id=p.policy_id WHERE p.plan_id=%d`, planID)
	raw, err := a.Meta.Run(ctx, q)
	if err != nil {
		return err
	}
	rows := mysqlcli.Rows(raw)
	if len(rows) != 1 || len(rows[0]) < 8 {
		return fmt.Errorf("计划不存在")
	}
	r := rows[0]
	policyID, _ := strconv.ParseInt(r[0], 10, 64)
	planPolicyVersion, _ := strconv.ParseInt(r[1], 10, 64)
	schemaName, tableName, wantFP, status, policyName := r[2], r[3], r[4], r[5], r[6]
	grace, _ := strconv.Atoi(r[7])
	if status != "VALIDATED" && status != "PARTIAL_FAILED" {
		return fmt.Errorf("计划状态%s不允许执行", status)
	}
	_, currentPolicyVersion, p, err := a.LoadPolicy(ctx, policyName)
	if err != nil {
		return err
	}
	if planPolicyVersion != currentPolicyVersion {
		return fmt.Errorf("策略版本已变化：计划版本=%d，当前版本=%d；请取消或删除旧计划后重新生成", planPolicyVersion, currentPolicyVersion)
	}
	gotFP, err := a.fingerprint(ctx, p)
	if err != nil {
		return err
	}
	if gotFP != wantFP {
		return fmt.Errorf("表结构发生变化，计划失效")
	}
	actionRaw, err := a.Meta.Run(ctx, fmt.Sprintf(`SELECT action_id,action_seq,action_type,COALESCE(partition_name,''),COALESCE(partition_lower_bound,''),COALESCE(partition_upper_bound,''),COALESCE(archive_schema,''),COALESCE(archive_table,''),ddl_sql,status FROM pm_plan_action WHERE plan_id=%d ORDER BY action_seq`, planID))
	if err != nil {
		return err
	}
	if dryRun {
		for _, x := range mysqlcli.Rows(actionRaw) {
			if len(x) >= 10 {
				a.Log.Printf("[DRY-RUN] seq=%s type=%s status=%s sql=%s", x[1], x[2], x[9], x[8])
			}
		}
		return nil
	}
	owner, err := a.acquireLock(ctx, schemaName+"."+tableName)
	if err != nil {
		return err
	}
	defer a.releaseLock(context.Background(), schemaName+"."+tableName, owner)
	_ = a.Meta.Exec(ctx, fmt.Sprintf("UPDATE pm_plan SET status='RUNNING',started_at=COALESCE(started_at,NOW(6)) WHERE plan_id=%d", planID))
	for _, x := range mysqlcli.Rows(actionRaw) {
		if len(x) < 10 {
			continue
		}
		actionID := x[0]
		typ, part, lower, upper, arcSchema, arcTable, ddl, actionStatus := x[2], x[3], x[4], x[5], x[6], x[7], x[8], x[9]
		if actionStatus == "SUCCEEDED" {
			a.Log.Printf("[INFO] 跳过已成功动作 action_id=%s", actionID)
			continue
		}
		if err := a.renewLock(ctx, schemaName+"."+tableName, owner); err != nil {
			return err
		}
		a.Log.Printf("[DDL] plan=%d action=%s type=%s sql=%s", planID, actionID, typ, ddl)
		if err := a.Meta.Exec(ctx, fmt.Sprintf("UPDATE pm_plan_action SET status='RUNNING',retry_count=retry_count+1,started_at=NOW(6),error_message=NULL WHERE action_id=%s", actionID)); err != nil {
			return err
		}
		if err := a.beforeAction(ctx, typ, schemaName, tableName, part, arcSchema, arcTable); err != nil {
			msg := err.Error()
			_ = a.Meta.Exec(ctx, fmt.Sprintf("UPDATE pm_plan_action SET status='FAILED',finished_at=NOW(6),error_message=%s WHERE action_id=%s", mysqlcli.Quote(msg), actionID))
			_ = a.Meta.Exec(ctx, fmt.Sprintf("UPDATE pm_plan SET status='PARTIAL_FAILED',error_message=%s WHERE plan_id=%d", mysqlcli.Quote(msg), planID))
			return err
		}
		if err := a.Target.Exec(ctx, ddl); err != nil {
			msg := err.Error()
			_ = a.Meta.Exec(ctx, fmt.Sprintf("UPDATE pm_plan_action SET status='FAILED',finished_at=NOW(6),error_message=%s WHERE action_id=%s", mysqlcli.Quote(msg), actionID))
			_ = a.Meta.Exec(ctx, fmt.Sprintf("UPDATE pm_plan SET status='PARTIAL_FAILED',error_message=%s WHERE plan_id=%d", mysqlcli.Quote(msg), planID))
			return err
		}
		if err := a.afterAction(ctx, typ, schemaName, tableName, part, arcSchema, arcTable); err != nil {
			msg := err.Error()
			_ = a.Meta.Exec(ctx, fmt.Sprintf("UPDATE pm_plan_action SET status='FAILED',finished_at=NOW(6),error_message=%s WHERE action_id=%s", mysqlcli.Quote(msg), actionID))
			_ = a.Meta.Exec(ctx, fmt.Sprintf("UPDATE pm_plan SET status='PARTIAL_FAILED',error_message=%s WHERE plan_id=%d", mysqlcli.Quote(msg), planID))
			return err
		}
		if strings.HasPrefix(typ, "INITIALIZE_") {
			if err := a.verifyInitializationProgress(ctx, p, upper); err != nil {
				msg := err.Error()
				_ = a.Meta.Exec(ctx, fmt.Sprintf("UPDATE pm_plan_action SET status='FAILED',finished_at=NOW(6),error_message=%s WHERE action_id=%s", mysqlcli.Quote(msg), actionID))
				_ = a.Meta.Exec(ctx, fmt.Sprintf("UPDATE pm_plan SET status='PARTIAL_FAILED',error_message=%s WHERE plan_id=%d", mysqlcli.Quote(msg), planID))
				return err
			}
		}
		var metadataErr error
		switch typ {
		case "EXCHANGE_PARTITION":
			metadataErr = a.Meta.Exec(ctx, fmt.Sprintf(`INSERT INTO pm_archive_partition(policy_id,plan_id,schema_name,table_name,partition_name,lower_bound,upper_bound,archive_schema,archive_table,status,exchanged_at) VALUES(%d,%d,%s,%s,%s,%s,%s,%s,%s,'EXCHANGED',NOW(6)) ON DUPLICATE KEY UPDATE status='EXCHANGED',exchanged_at=NOW(6)`, policyID, planID, mysqlcli.Quote(schemaName), mysqlcli.Quote(tableName), mysqlcli.Quote(part), mysqlcli.Quote(lower), mysqlcli.Quote(upper), mysqlcli.Quote(arcSchema), mysqlcli.Quote(arcTable)))
		case "ADVANCE_PMIN":
			metadataErr = a.Meta.Exec(ctx, fmt.Sprintf("UPDATE pm_archive_partition SET status='OFFLINE',offline_at=NOW(6),delete_after=DATE_ADD(NOW(6),INTERVAL %d DAY) WHERE archive_schema=%s AND archive_table=%s", grace, mysqlcli.Quote(arcSchema), mysqlcli.Quote(arcTable)))
		case "DROP_ARCHIVE_TABLE":
			metadataErr = a.Meta.Exec(ctx, fmt.Sprintf("UPDATE pm_archive_partition SET status='DROPPED',dropped_at=NOW(6) WHERE archive_schema=%s AND archive_table=%s", mysqlcli.Quote(arcSchema), mysqlcli.Quote(arcTable)))
		}
		if metadataErr != nil {
			msg := "DDL成功但写入动作元数据失败: " + metadataErr.Error()
			_ = a.Meta.Exec(ctx, fmt.Sprintf("UPDATE pm_plan SET status='PARTIAL_FAILED',error_message=%s WHERE plan_id=%d", mysqlcli.Quote(msg), planID))
			return fmt.Errorf("%s", msg)
		}
		currentFP, fpErr := a.fingerprint(ctx, p)
		if fpErr != nil {
			return fmt.Errorf("动作完成但计算表结构指纹失败: %w", fpErr)
		}
		if err := a.Meta.Exec(ctx, fmt.Sprintf("UPDATE pm_plan SET current_schema_fingerprint=%s WHERE plan_id=%d", mysqlcli.Quote(currentFP), planID)); err != nil {
			return fmt.Errorf("动作完成但更新表结构指纹失败: %w", err)
		}
		if err := a.Meta.Exec(ctx, fmt.Sprintf("UPDATE pm_plan_action SET status='SUCCEEDED',finished_at=NOW(6) WHERE action_id=%s", actionID)); err != nil {
			return fmt.Errorf("DDL成功但更新动作状态失败: %w", err)
		}
	}
	if err := a.Meta.Exec(ctx, fmt.Sprintf("UPDATE pm_plan SET status='SUCCEEDED',finished_at=NOW(6) WHERE plan_id=%d", planID)); err != nil {
		return err
	}
	return a.audit(ctx, "PLAN_EXECUTE", fmt.Sprint(planID), "SUCCEEDED")
}

func (a *App) ShowPlan(ctx context.Context, planID int64) (string, error) {
	if err := a.requirePlanTypeMetadata(ctx); err != nil {
		return "", err
	}
	return a.Meta.Run(ctx, fmt.Sprintf(`SELECT p.plan_id,p.schema_name,p.table_name,p.plan_type,p.schedule_date,p.status,a.action_seq,a.action_type,a.partition_name,a.partition_lower_bound,a.partition_upper_bound,a.ddl_sql,a.status FROM pm_plan p LEFT JOIN pm_plan_action a ON a.plan_id=p.plan_id WHERE p.plan_id=%d ORDER BY a.action_seq`, planID))
}

func (a *App) ListPlans(ctx context.Context, fullName string) (string, error) {
	if err := a.requirePlanTypeMetadata(ctx); err != nil {
		return "", err
	}
	schemaName, tableName, err := splitFullName(fullName)
	if err != nil {
		return "", err
	}
	q := fmt.Sprintf(`SELECT
  p.plan_id,p.schema_name,p.table_name,p.plan_type,p.schedule_date,p.policy_version,p.status,
  COUNT(a.action_id),
  COALESCE(SUM(a.status='SUCCEEDED'),0),
  COALESCE(SUM(a.status='FAILED'),0),
  DATE_FORMAT(p.created_at,'%%Y-%%m-%%d %%H:%%i:%%s'),
  COALESCE(DATE_FORMAT(p.started_at,'%%Y-%%m-%%d %%H:%%i:%%s'),''),
  COALESCE(DATE_FORMAT(p.finished_at,'%%Y-%%m-%%d %%H:%%i:%%s'),''),
  COALESCE(p.error_message,'')
FROM pm_plan p
LEFT JOIN pm_plan_action a ON a.plan_id=p.plan_id
WHERE p.schema_name=%s AND p.table_name=%s
GROUP BY p.plan_id,p.schema_name,p.table_name,p.plan_type,p.schedule_date,p.policy_version,p.status,p.created_at,p.started_at,p.finished_at,p.error_message
ORDER BY p.schedule_date DESC,p.plan_id DESC`, mysqlcli.Quote(schemaName), mysqlcli.Quote(tableName))
	return a.Meta.Run(ctx, q)
}

func (a *App) DeletePlans(ctx context.Context, fullName string, force bool) (int, int, error) {
	schemaName, tableName, err := splitFullName(fullName)
	if err != nil {
		return 0, 0, err
	}
	lockName := schemaName + "." + tableName
	owner, err := a.acquireLock(ctx, lockName)
	if err != nil {
		return 0, 0, err
	}
	defer a.releaseLock(context.Background(), lockName, owner)

	checkSQL := fmt.Sprintf(`SELECT
  COALESCE(SUM(status='RUNNING'),0),
  COALESCE(SUM(status='PARTIAL_FAILED'),0),
  (SELECT COUNT(*) FROM pm_archive_partition WHERE schema_name=%s AND table_name=%s AND status<>'DROPPED'),
  COUNT(*)
FROM pm_plan WHERE schema_name=%s AND table_name=%s`,
		mysqlcli.Quote(schemaName), mysqlcli.Quote(tableName),
		mysqlcli.Quote(schemaName), mysqlcli.Quote(tableName))
	raw, err := a.Meta.Run(ctx, checkSQL)
	if err != nil {
		return 0, 0, err
	}
	rows := mysqlcli.Rows(raw)
	if len(rows) != 1 || len(rows[0]) != 4 {
		return 0, 0, fmt.Errorf("读取计划删除条件失败")
	}
	running, _ := strconv.Atoi(rows[0][0])
	partial, _ := strconv.Atoi(rows[0][1])
	activeArchives, _ := strconv.Atoi(rows[0][2])
	planCount, _ := strconv.Atoi(rows[0][3])
	if running > 0 {
		return 0, 0, fmt.Errorf("存在%d个RUNNING计划，禁止删除", running)
	}
	if !force && (partial > 0 || activeArchives > 0) {
		return 0, 0, fmt.Errorf("存在%d个PARTIAL_FAILED计划和%d条未删除归档记录；确认不再需要计划审计后使用--force", partial, activeArchives)
	}
	if planCount == 0 {
		return 0, 0, nil
	}
	actionCountRaw, err := a.Meta.Run(ctx, fmt.Sprintf(`SELECT COUNT(*) FROM pm_plan_action a JOIN pm_plan p ON p.plan_id=a.plan_id WHERE p.schema_name=%s AND p.table_name=%s`, mysqlcli.Quote(schemaName), mysqlcli.Quote(tableName)))
	if err != nil {
		return 0, 0, err
	}
	actionCount, _ := strconv.Atoi(strings.TrimSpace(actionCountRaw))
	deleteSQL := fmt.Sprintf(`START TRANSACTION;
DELETE a FROM pm_plan_action a JOIN pm_plan p ON p.plan_id=a.plan_id WHERE p.schema_name=%s AND p.table_name=%s;
DELETE FROM pm_plan WHERE schema_name=%s AND table_name=%s;
COMMIT;`, mysqlcli.Quote(schemaName), mysqlcli.Quote(tableName), mysqlcli.Quote(schemaName), mysqlcli.Quote(tableName))
	if err := a.Meta.Exec(ctx, deleteSQL); err != nil {
		return 0, 0, err
	}
	detail := fmt.Sprintf("plans=%d actions=%d force=%t", planCount, actionCount, force)
	if err := a.audit(ctx, "PLAN_DELETE_ALL", fullName, detail); err != nil {
		return planCount, actionCount, err
	}
	return planCount, actionCount, nil
}

func splitFullName(fullName string) (string, string, error) {
	schemaName, tableName, ok := strings.Cut(fullName, ".")
	if !ok || schemaName == "" || tableName == "" || strings.Contains(tableName, ".") {
		return "", "", fmt.Errorf("表名必须使用 库名.表名 格式")
	}
	return schemaName, tableName, nil
}

func (a *App) CancelPlan(ctx context.Context, planID int64) error {
	return a.Meta.Exec(ctx, fmt.Sprintf("UPDATE pm_plan SET status='CANCELLED',finished_at=NOW(6) WHERE plan_id=%d AND status='VALIDATED'", planID))
}

func (a *App) acquireLock(ctx context.Context, name string) (string, error) {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	owner := hex.EncodeToString(b)
	q := fmt.Sprintf(`INSERT INTO pm_table_lock(lock_name,owner_token,expires_at) VALUES(%s,%s,DATE_ADD(NOW(6),INTERVAL 2 HOUR)) ON DUPLICATE KEY UPDATE owner_token=IF(expires_at<NOW(6),VALUES(owner_token),owner_token),expires_at=IF(expires_at<NOW(6),VALUES(expires_at),expires_at);SELECT owner_token FROM pm_table_lock WHERE lock_name=%s`, mysqlcli.Quote(name), mysqlcli.Quote(owner), mysqlcli.Quote(name))
	raw, err := a.Meta.Run(ctx, q)
	if err != nil {
		return "", err
	}
	rows := mysqlcli.Rows(raw)
	if len(rows) == 0 || rows[len(rows)-1][0] != owner {
		return "", fmt.Errorf("表%s已被其他任务锁定", name)
	}
	return owner, nil
}

func (a *App) releaseLock(ctx context.Context, name, owner string) {
	_ = a.Meta.Exec(ctx, fmt.Sprintf("DELETE FROM pm_table_lock WHERE lock_name=%s AND owner_token=%s", mysqlcli.Quote(name), mysqlcli.Quote(owner)))
}

func (a *App) renewLock(ctx context.Context, name, owner string) error {
	q := fmt.Sprintf("UPDATE pm_table_lock SET expires_at=DATE_ADD(NOW(6),INTERVAL 2 HOUR) WHERE lock_name=%s AND owner_token=%s; SELECT ROW_COUNT()", mysqlcli.Quote(name), mysqlcli.Quote(owner))
	raw, err := a.Meta.Run(ctx, q)
	if err != nil {
		return err
	}
	rows := mysqlcli.Rows(raw)
	if len(rows) == 0 || rows[len(rows)-1][0] != "1" {
		return fmt.Errorf("表级租约锁已丢失: %s", name)
	}
	return nil
}

func (a *App) beforeAction(ctx context.Context, typ, schemaName, tableName, partition, archiveSchema, archiveTable string) error {
	switch typ {
	case "EXCHANGE_PARTITION":
		q := fmt.Sprintf("SELECT 1 FROM %s.%s LIMIT 1", mysqlcli.Ident(archiveSchema), mysqlcli.Ident(archiveTable))
		raw, err := a.Target.Run(ctx, q)
		if err != nil {
			return fmt.Errorf("检查交换空表失败: %w", err)
		}
		if strings.TrimSpace(raw) != "" {
			return fmt.Errorf("归档交换表%s.%s不是空表，拒绝EXCHANGE", archiveSchema, archiveTable)
		}
	case "ADVANCE_PMIN":
		q := fmt.Sprintf("SELECT 1 FROM %s.%s PARTITION (%s) LIMIT 1", mysqlcli.Ident(schemaName), mysqlcli.Ident(tableName), mysqlcli.Ident(partition))
		raw, err := a.Target.Run(ctx, q)
		if err != nil {
			return fmt.Errorf("检查已交换分区失败: %w", err)
		}
		if strings.TrimSpace(raw) != "" {
			return fmt.Errorf("分区%s在EXCHANGE后又写入数据，拒绝推进pmin", partition)
		}
	case "INITIALIZE_BASE_FROM_PMIN":
		q := fmt.Sprintf("SELECT 1 FROM %s.%s PARTITION (%s) LIMIT 1", mysqlcli.Ident(schemaName), mysqlcli.Ident(tableName), mysqlcli.Ident("pmin"))
		raw, err := a.Target.Run(ctx, q)
		if err != nil {
			return fmt.Errorf("初始化前检查pmin失败: %w", err)
		}
		if strings.TrimSpace(raw) != "" {
			return fmt.Errorf("pmin已有数据，拒绝初始化分区")
		}
	case "INITIALIZE_BASE_PARTITIONS":
		for _, sentinel := range []string{"pmin", "pmax"} {
			q := fmt.Sprintf("SELECT 1 FROM %s.%s PARTITION (%s) LIMIT 1", mysqlcli.Ident(schemaName), mysqlcli.Ident(tableName), mysqlcli.Ident(sentinel))
			raw, err := a.Target.Run(ctx, q)
			if err != nil {
				return fmt.Errorf("初始化前检查%s失败: %w", sentinel, err)
			}
			if strings.TrimSpace(raw) != "" {
				return fmt.Errorf("%s已有数据，拒绝初始化分区", sentinel)
			}
		}
	case "INITIALIZE_APPEND_PARTITIONS":
		q := fmt.Sprintf("SELECT 1 FROM %s.%s PARTITION (%s) LIMIT 1", mysqlcli.Ident(schemaName), mysqlcli.Ident(tableName), mysqlcli.Ident("pmax"))
		raw, err := a.Target.Run(ctx, q)
		if err != nil {
			return fmt.Errorf("追加初始化分区前检查pmax失败: %w", err)
		}
		if strings.TrimSpace(raw) != "" {
			return fmt.Errorf("pmax在初始化批次之间写入了数据，停止后续动作")
		}
	}
	return nil
}

func (a *App) verifyInitializationProgress(ctx context.Context, p policy.Policy, expectedPMaxLower string) error {
	parts, err := a.partitions(ctx, p)
	if err != nil {
		return err
	}
	ok, message := validatePartitionLayout(p, parts)
	if !ok {
		return fmt.Errorf("初始化DDL后分区连续性检查失败: %s", message)
	}
	if len(parts) < 2 || normalizeBoundary(parts[len(parts)-1].Lower) != normalizeBoundary(expectedPMaxLower) {
		return fmt.Errorf("初始化DDL后pmax下界不符合预期：expected=%s actual=%s", expectedPMaxLower, parts[len(parts)-1].Lower)
	}
	a.Log.Printf("[VERIFY] 初始化批次分区连续，pmax下界=%s", expectedPMaxLower)
	return nil
}

func (a *App) afterAction(ctx context.Context, typ, schemaName, tableName, partition, archiveSchema, archiveTable string) error {
	if typ != "EXCHANGE_PARTITION" {
		return nil
	}
	q := fmt.Sprintf("SELECT 1 FROM %s.%s PARTITION (%s) LIMIT 1", mysqlcli.Ident(schemaName), mysqlcli.Ident(tableName), mysqlcli.Ident(partition))
	raw, err := a.Target.Run(ctx, q)
	if err != nil {
		return fmt.Errorf("EXCHANGE后检查主表分区失败: %w", err)
	}
	if strings.TrimSpace(raw) != "" {
		return fmt.Errorf("EXCHANGE后主表分区%s仍有数据，停止后续动作", partition)
	}
	a.Log.Printf("[VERIFY] EXCHANGE完成，主表分区已为空 archive=%s.%s", archiveSchema, archiveTable)
	return nil
}

func normalizeBoundary(v string) string {
	v = strings.TrimSpace(strings.Trim(v, "'\""))
	if len(v) >= 10 {
		date := v[:10]
		if _, err := time.Parse("2006-01-02", date); err == nil {
			return date
		}
	}
	return strings.ToUpper(v)
}

func isSinglePMinSkeleton(parts []Partition) bool {
	// partition init的单分区骨架以拓扑为准：唯一分区必须名为pmin。
	// 不同TiDB企业版可能使用不同字符串形式返回MAXVALUE，
	// 是否为空由预检查确认，边界可否重组最终仍由TiDB DDL校验。
	return len(parts) == 1 && parts[0].Name == "pmin"
}

func supportedTiDBVersion(v string) bool {
	// 客户企业版以MySQL兼容版本开头，TiDB版本后还带企业发行后缀。
	enterprise71 := regexp.MustCompile(`(?i)^8\.0\.11-TiDB-v7\.1\.9(?:-|$)`)
	if enterprise71.MatchString(strings.TrimSpace(v)) {
		return true
	}
	re := regexp.MustCompile(`(?i)TiDB-v([0-9]+)\.([0-9]+)`)
	m := re.FindStringSubmatch(v)
	if len(m) != 3 {
		return false
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	return major > 8 || (major == 8 && minor >= 5)
}

func validatePartitionLayout(p policy.Policy, parts []Partition) (bool, string) {
	if len(parts) < 2 {
		return false, "分区数量不足"
	}
	if parts[0].Name != "pmin" || parts[len(parts)-1].Name != "pmax" {
		return false, "pmin必须是第一个分区，pmax必须是最后一个分区"
	}
	loc, err := time.LoadLocation(p.Timezone)
	if err != nil {
		return false, err.Error()
	}
	ruleFor := func(lower time.Time) (timewindow.Rule, error) {
		selected := policy.RuleVersion{Unit: p.Unit, IntervalCount: p.IntervalCount, WeekStart: p.WeekStart}
		if len(p.RuleVersions) > 0 {
			selected = p.RuleVersions[0]
		}
		for _, item := range p.RuleVersions {
			if item.EffectiveFrom == "" {
				continue
			}
			effective, err := time.ParseInLocation("2006-01-02", item.EffectiveFrom, loc)
			if err != nil {
				return timewindow.Rule{}, fmt.Errorf("策略版本%d生效日期无效: %v", item.Version, err)
			}
			if !lower.Before(effective) {
				selected = item
			}
		}
		return timewindow.Rule{Unit: selected.Unit, Count: selected.IntervalCount, WeekStart: selected.WeekStart, Location: loc}, nil
	}
	for i := 1; i < len(parts)-1; i++ {
		pt := parts[i]
		lower, err := timewindow.ParseDate(pt.Lower, loc)
		if err != nil {
			return false, fmt.Sprintf("分区%s下界无效: %v", pt.Name, err)
		}
		upper, err := timewindow.ParseDate(pt.Upper, loc)
		if err != nil {
			return false, fmt.Sprintf("分区%s上界无效: %v", pt.Name, err)
		}
		rule, err := ruleFor(lower)
		if err != nil {
			return false, err.Error()
		}
		if !lower.Equal(rule.Floor(lower)) {
			return false, fmt.Sprintf("分区%s下界%s未对齐%s周期", pt.Name, pt.Lower, rule.Unit)
		}
		wantUpper := rule.Add(lower, 1)
		if !upper.Equal(wantUpper) {
			return false, fmt.Sprintf("分区%s上界%s不符合期望%s", pt.Name, pt.Upper, wantUpper.Format("2006-01-02"))
		}
		if pt.Name != rule.Name(lower) {
			return false, fmt.Sprintf("分区名%s不符合期望%s", pt.Name, rule.Name(lower))
		}
	}
	message := fmt.Sprintf("普通分区%d个，名称和边界符合%s/%d规则", len(parts)-2, p.Unit, p.IntervalCount)
	if p.LatestRuleEffectiveFrom() != "" {
		message = fmt.Sprintf("普通分区%d个，历史分区按版本分段校验通过，当前规则%s/%d自%s生效", len(parts)-2, p.Unit, p.IntervalCount, p.LatestRuleEffectiveFrom())
	}
	return true, message
}

func (a *App) audit(ctx context.Context, event, obj, detail string) error {
	return a.Meta.Exec(ctx, fmt.Sprintf("INSERT INTO pm_audit_log(event_type,object_name,detail) VALUES(%s,%s,%s)", mysqlcli.Quote(event), mysqlcli.Quote(obj), mysqlcli.Quote(detail)))
}
