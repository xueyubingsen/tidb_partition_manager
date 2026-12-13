package app

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"tidb-partition-manager/internal/converter"
	"tidb-partition-manager/internal/policy"
	"tidb-partition-manager/internal/timewindow"
)

func corpusPath(t *testing.T, envName, leaf string) string {
	t.Helper()
	if dir := strings.TrimSpace(os.Getenv(envName)); dir != "" {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			return dir
		}
		t.Fatalf("%s不存在或不是目录: %s", envName, dir)
	}
	home, err := os.UserHomeDir()
	if err == nil {
		dir := filepath.Join(home, "Downloads", "tidb_partition_manager", leaf)
		if info, statErr := os.Stat(dir); statErr == nil && info.IsDir() {
			return dir
		}
	}
	t.Skipf("未配置%s，跳过客户%s语料回归", envName, leaf)
	return ""
}

func splitCorpusFullName(t *testing.T, fullName string) (string, string) {
	t.Helper()
	parts := strings.Split(fullName, ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		t.Fatalf("非法语料文件名: %s", fullName)
	}
	return parts[0], parts[1]
}

func TestTableDDLCorpusAllFilesAreSingleCreateStatements(t *testing.T) {
	dir := corpusPath(t, "TPM_TABLE_DDL_DIR", "table_ddl")
	files, err := filepath.Glob(filepath.Join(dir, "*.sql"))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(files)
	if len(files) < 300 {
		t.Fatalf("DDL语料覆盖不足: files=%d, want >=300", len(files))
	}
	engineConversions := 0
	for _, path := range files {
		fullName := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		schemaName, tableName := splitCorpusFullName(t, fullName)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("读取%s: %v", filepath.Base(path), err)
			continue
		}
		p := policy.Policy{Name: fullName, Schema: schemaName, Table: tableName, PartitionType: "NONE"}
		summary, err := buildCreateTableSQL(string(raw), schemaName, tableName, p, "2026-01-01", 8190)
		if err != nil {
			t.Errorf("非分区DDL转换%s失败: %v", fullName, err)
			continue
		}
		upper := strings.ToUpper(summary.SQL)
		if strings.Contains(upper, "PARTITION BY") {
			t.Errorf("原始DDL不应包含分区定义: %s", fullName)
		}
		if strings.Contains(upper, "ENGINE=SEQUOIADB") {
			t.Errorf("源引擎未转换: %s", fullName)
		}
		if strings.Contains(upper, "ENGINE=INNODB") {
			engineConversions++
		}
		if !strings.Contains(summary.SQL, "`"+schemaName+"`.`"+tableName+"`") {
			t.Errorf("DDL目标未重写为全名: %s", fullName)
		}
	}
	if engineConversions < 300 {
		t.Fatalf("InnoDB DDL覆盖不足: %d", engineConversions)
	}
	t.Logf("DDL corpus: files=%d innodb=%d", len(files), engineConversions)
}

func TestMatchedPartitionPolicyAndDDLCorpusCanBuildTiDBDDL(t *testing.T) {
	collectionDir := corpusPath(t, "TPM_COLLECTION_DIR", "collection")
	ddlDir := corpusPath(t, "TPM_TABLE_DDL_DIR", "table_ddl")
	collectionFiles, err := filepath.Glob(filepath.Join(collectionDir, "*.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(collectionFiles)
	// Files are dated snapshots. Later files deliberately replace earlier
	// definitions of the same table.
	latest := map[string]converter.SourcePolicy{}
	for _, path := range collectionFiles {
		info, statErr := os.Stat(path)
		if statErr != nil || info.Size() == 0 {
			continue
		}
		items, parseErr := converter.ParseFile(path)
		if parseErr != nil {
			t.Errorf("解析%s失败: %v", filepath.Base(path), parseErr)
			continue
		}
		for _, item := range items {
			latest[item.FullName] = item
		}
	}

	matched := 0
	built := 0
	units := map[string]int{}
	types := map[string]int{}
	counts := map[int]int{}
	modes := map[string]int{}
	for fullName, source := range latest {
		if !source.IsPartitioned() {
			continue
		}
		path := filepath.Join(ddlDir, fullName+".sql")
		raw, readErr := os.ReadFile(path)
		if os.IsNotExist(readErr) {
			continue
		}
		if readErr != nil {
			t.Errorf("读取%s: %v", path, readErr)
			continue
		}
		matched++
		schemaName, tableName := splitCorpusFullName(t, fullName)
		manageMode := "normal"
		switch strings.ToLower(source.AttachMode) {
		case "attach":
			manageMode = "append"
		case "detach":
			manageMode = "remove"
		}
		p := policy.Policy{
			Name: fullName, Enabled: true, ManageMode: manageMode,
			Schema: schemaName, Table: tableName, PartitionType: "RANGE_COLUMNS",
			Column: source.FieldName, ColumnType: source.FieldType,
			Timezone: "Asia/Shanghai", Unit: source.RangeType,
			IntervalCount: source.RangeNums, WeekStart: "MONDAY",
			RetainPartitions: source.BeforeOffset, PrecreatePartitions: source.AfterOffset,
			OfflineGraceDays: 1, ArchiveSchema: schemaName + "_archive",
			ArchiveTablePattern: "${table}__${partition}",
			PMinDataAction:      "BLOCK_AND_ALERT", PMaxDataAction: "BLOCK_AND_ALERT",
		}
		start := "2026-01-01"
		if source.RangeType == "WEEK" {
			start = "2025-12-29"
		}
		p.StartDate = start
		summary, buildErr := buildCreateTableSQL(string(raw), schemaName, tableName, p, start, 8190)
		if buildErr != nil {
			t.Errorf("分区DDL生成%s失败: %v", fullName, buildErr)
			continue
		}
		built++
		units[p.Unit]++
		types[p.ColumnType]++
		counts[p.IntervalCount]++
		modes[p.ManageMode]++
		if summary.PartitionCount < 1 || summary.FirstPartition == "" || summary.LastPartition == "" ||
			!strings.Contains(summary.SQL, "PARTITION `pmin`") ||
			!strings.Contains(summary.SQL, "PARTITION `pmax` VALUES LESS THAN (MAXVALUE)") {
			t.Errorf("分区DDL摘要不完整 %s: %+v", fullName, summary)
		}
	}
	if matched < 70 || built != matched {
		t.Fatalf("策略与DDL匹配覆盖不足或存在失败: matched=%d built=%d", matched, built)
	}
	for _, unit := range []string{"WEEK", "MONTH", "QUARTER", "YEAR"} {
		if units[unit] == 0 {
			t.Errorf("匹配DDL未覆盖unit=%s", unit)
		}
	}
	for _, fieldType := range []string{"DATE", "DATETIME", "DATETIME(6)"} {
		if types[fieldType] == 0 {
			t.Errorf("匹配DDL未覆盖columnType=%s", fieldType)
		}
	}
	for _, count := range []int{1, 2, 3, 5, 6} {
		if counts[count] == 0 {
			t.Errorf("匹配DDL未覆盖count=%d", count)
		}
	}
	t.Logf("matched corpus: matched=%d built=%d units=%v counts=%v types=%v modes=%v", matched, built, units, counts, types, modes)
}

func TestCollectionCorpusLifecycleAlgorithms(t *testing.T) {
	collectionDir := corpusPath(t, "TPM_COLLECTION_DIR", "collection")
	files, err := filepath.Glob(filepath.Join(collectionDir, "*.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(files)
	latest := map[string]converter.SourcePolicy{}
	for _, path := range files {
		info, statErr := os.Stat(path)
		if statErr != nil || info.Size() == 0 {
			continue
		}
		items, parseErr := converter.ParseFile(path)
		if parseErr != nil {
			t.Errorf("解析%s失败: %v", filepath.Base(path), parseErr)
			continue
		}
		for _, item := range items {
			latest[item.FullName] = item
		}
	}

	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	validated := 0
	initialized := 0
	retentionChecked := 0
	for fullName, source := range latest {
		if !source.IsPartitioned() {
			continue
		}
		schemaName, tableName := splitCorpusFullName(t, fullName)
		mode := "normal"
		switch strings.ToLower(source.AttachMode) {
		case "attach":
			mode = "append"
		case "detach":
			mode = "remove"
		}
		p := policy.Policy{
			Name: fullName, Enabled: true, ManageMode: mode,
			Schema: schemaName, Table: tableName, PartitionType: "RANGE_COLUMNS",
			Column: source.FieldName, ColumnType: source.FieldType,
			Timezone: "Asia/Shanghai", Unit: source.RangeType,
			IntervalCount: source.RangeNums, WeekStart: "MONDAY",
			RetainPartitions: source.BeforeOffset, PrecreatePartitions: source.AfterOffset,
			OfflineGraceDays: 1, ArchiveSchema: schemaName + "_archive",
			ArchiveTablePattern: "${table}__${partition}",
			PMinDataAction:      "BLOCK_AND_ALERT", PMaxDataAction: "BLOCK_AND_ALERT",
		}
		if err := p.Validate(); err != nil {
			t.Errorf("策略校验%s: %v", fullName, err)
			continue
		}
		validated++

		rule := timewindow.Rule{Unit: p.Unit, Count: p.IntervalCount, WeekStart: p.WeekStart, Location: loc}
		start := time.Date(2026, 1, 1, 0, 0, 0, 0, loc)
		if p.Unit == "WEEK" {
			start = time.Date(2025, 12, 29, 0, 0, 0, 0, loc)
		}
		asOf := rule.Add(start, 2)
		initPolicy := policyForInitialization(p)
		summary, actions, initErr := buildInitializationActions(initPolicy, start, asOf, 2, 8190, false)
		if initErr != nil {
			t.Errorf("初始化动作%s: %v", fullName, initErr)
			continue
		}
		wantPartitions := 3 + initPolicy.PrecreatePartitions
		if summary.PartitionCount != wantPartitions || summary.BatchCount != len(actions) || len(actions) == 0 {
			t.Errorf("初始化摘要%s不正确: summary=%+v actions=%d want_partitions=%d", fullName, summary, len(actions), wantPartitions)
			continue
		}
		initialized++

		// Build a realistic, continuous pmin + ordinary + pmax layout and run
		// the same validator used by precheck.
		ordinaryCount := p.RetainPartitions + 4
		parts := make([]Partition, 0, ordinaryCount+2)
		parts = append(parts, Partition{Name: "pmin", Lower: "MINVALUE", Upper: start.Format("2006-01-02")})
		normal := make([]Partition, 0, ordinaryCount)
		for i := 0; i < ordinaryCount; i++ {
			lower := rule.Add(start, i)
			upper := rule.Add(start, i+1)
			part := Partition{Name: rule.Name(lower), Lower: lower.Format("2006-01-02"), Upper: upper.Format("2006-01-02")}
			parts = append(parts, part)
			normal = append(normal, part)
		}
		lastUpper := rule.Add(start, ordinaryCount)
		parts = append(parts, Partition{Name: "pmax", Lower: lastUpper.Format("2006-01-02"), Upper: "MAXVALUE", Description: "MAXVALUE"})
		if ok, message := validatePartitionLayout(p, parts); !ok {
			t.Errorf("连续分区校验%s失败: %s", fullName, message)
			continue
		}

		currentLower := rule.Add(start, p.RetainPartitions+2)
		offline, selectErr := selectOfflinePartitions(normal, currentLower, p.RetainPartitions, rule, loc)
		if selectErr != nil {
			t.Errorf("保留算法%s: %v", fullName, selectErr)
			continue
		}
		if len(offline) != 2 {
			t.Errorf("保留算法%s应下线2个历史分区，实际%d: %+v", fullName, len(offline), offline)
			continue
		}
		retentionChecked++
	}
	if validated < 80 || initialized != validated || retentionChecked != validated {
		t.Fatalf("生命周期语料覆盖不足: validated=%d initialized=%d retention_checked=%d", validated, initialized, retentionChecked)
	}
	t.Logf("lifecycle corpus: validated=%d initialized=%d layout_and_retention=%d", validated, initialized, retentionChecked)
}
