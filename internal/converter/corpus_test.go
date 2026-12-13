package converter

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"tidb-partition-manager/internal/policy"
)

// collectionCorpusDir returns the customer collection corpus without making
// the repository depend on customer DDL. CI can opt in with
// TPM_COLLECTION_DIR; a developer workstation also recognizes the agreed
// Downloads layout.
func collectionCorpusDir(t *testing.T) string {
	t.Helper()
	if dir := strings.TrimSpace(os.Getenv("TPM_COLLECTION_DIR")); dir != "" {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			return dir
		}
		t.Fatalf("TPM_COLLECTION_DIR不存在或不是目录: %s", dir)
	}
	home, err := os.UserHomeDir()
	if err == nil {
		dir := filepath.Join(home, "Downloads", "tidb_partition_manager", "collection")
		if info, statErr := os.Stat(dir); statErr == nil && info.IsDir() {
			return dir
		}
	}
	t.Skip("未配置TPM_COLLECTION_DIR，跳过客户collection语料回归")
	return ""
}

func loadCollectionCorpus(t *testing.T) (all []SourcePolicy, emptyFiles int) {
	t.Helper()
	dir := collectionCorpusDir(t)
	files, err := filepath.Glob(filepath.Join(dir, "*.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(files)
	if len(files) == 0 {
		t.Fatalf("collection目录没有.yaml文件: %s", dir)
	}
	for _, path := range files {
		info, statErr := os.Stat(path)
		if statErr != nil {
			t.Errorf("stat %s: %v", path, statErr)
			continue
		}
		if info.Size() == 0 {
			emptyFiles++
			continue
		}
		items, parseErr := ParseFile(path)
		if parseErr != nil {
			t.Errorf("解析%s失败: %v", filepath.Base(path), parseErr)
			continue
		}
		all = append(all, items...)
	}
	if len(all) == 0 {
		t.Fatal("collection语料中没有可用策略")
	}
	return all, emptyFiles
}

func TestCollectionCorpusParseRenderAndTargetPolicyValidation(t *testing.T) {
	items, emptyFiles := loadCollectionCorpus(t)
	if len(items) < 200 {
		t.Fatalf("collection语料覆盖不足: policies=%d, want >=200", len(items))
	}

	partitioned := 0
	nonPartitioned := 0
	units := map[string]int{}
	counts := map[int]int{}
	fieldTypes := map[string]int{}
	modes := map[string]int{}
	uniqueNames := map[string]struct{}{}

	for i, source := range items {
		uniqueNames[source.FullName] = struct{}{}
		fieldTypes[source.FieldType]++
		isPartitioned := source.IsPartitioned()
		if !isPartitioned {
			nonPartitioned++
		} else {
			partitioned++
			units[source.RangeType]++
			counts[source.RangeNums]++
		}

		raw, err := Render(source, Options{ManageMode: "normal", OfflineGraceDays: 1})
		if err != nil {
			t.Errorf("Render(%s): %v", source.FullName, err)
			continue
		}
		path := filepath.Join(t.TempDir(), "policy.yaml")
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		target, err := policy.ParseFile(path)
		if err != nil {
			t.Errorf("目标策略无法解析 source[%d]=%s: %v", i, source.FullName, err)
			continue
		}
		if !isPartitioned {
			if target.PartitionType != "NONE" || target.Name != source.FullName {
				t.Errorf("非分区字段映射不一致 source=%+v target=%+v", source, target)
			}
			continue
		}
		wantMode, err := targetManageMode(source.AttachMode, "normal")
		if err != nil {
			t.Errorf("manageMode(%s): %v", source.FullName, err)
			continue
		}
		modes[target.ManageMode]++
		if target.Name != source.FullName || target.Column != source.FieldName ||
			target.ColumnType != source.FieldType || target.Unit != source.RangeType ||
			target.IntervalCount != source.RangeNums || target.RetainPartitions != source.BeforeOffset ||
			target.PrecreatePartitions != source.AfterOffset || target.ManageMode != wantMode {
			t.Errorf("字段映射不一致 source=%+v target=%+v", source, target)
		}
	}

	if partitioned < 80 || nonPartitioned < 100 {
		t.Fatalf("分类覆盖不足: partitioned=%d non_partitioned=%d", partitioned, nonPartitioned)
	}
	for _, unit := range []string{"WEEK", "MONTH", "QUARTER", "YEAR"} {
		if units[unit] == 0 {
			t.Errorf("collection语料未覆盖分区单位%s", unit)
		}
	}
	for _, count := range []int{1, 2, 3, 5, 6} {
		if counts[count] == 0 {
			t.Errorf("collection语料未覆盖分区跨度count=%d", count)
		}
	}
	for _, fieldType := range []string{"DATE", "DATETIME", "DATETIME(6)", "INT", "STRING"} {
		if fieldTypes[fieldType] == 0 {
			t.Errorf("collection语料未覆盖字段类型%s", fieldType)
		}
	}
	for _, mode := range []string{"normal", "append"} {
		if modes[mode] == 0 {
			t.Errorf("collection语料未覆盖manageMode=%s", mode)
		}
	}
	t.Logf("collection corpus: occurrences=%d unique_tables=%d partitioned=%d non_partitioned=%d empty_files=%d units=%v counts=%v modes=%v field_types=%v",
		len(items), len(uniqueNames), partitioned, nonPartitioned, emptyFiles, units, counts, modes, fieldTypes)
}

func TestCollectionCorpusMappingWorkbook(t *testing.T) {
	items, _ := loadCollectionCorpus(t)
	path := filepath.Join(t.TempDir(), "partition-policy-mapping.xlsx")
	if err := WriteMappingXLSX(items, Options{ManageMode: "normal", OfflineGraceDays: 1}, path, true); err != nil {
		t.Fatal(err)
	}
	rows, err := readMappingXLSX(path)
	if err != nil {
		t.Fatal(err)
	}
	unique := map[string]struct{}{}
	for _, item := range items {
		unique[item.FullName] = struct{}{}
	}
	if len(rows) != len(unique) {
		t.Fatalf("Excel去重行数错误: rows=%d unique_tables=%d", len(rows), len(unique))
	}
	partitionedRows := 0
	nonPartitionedRows := 0
	for _, row := range rows {
		if row.SDBUnit == "不分区" {
			nonPartitionedRows++
			if row.TiDBUnit != "" || row.TiDBCount != nil {
				t.Errorf("非分区表不应包含TiDB分区单位: %+v", row)
			}
		} else {
			partitionedRows++
			if row.TiDBUnit == "" || row.TiDBCount == nil || row.TiDBField == "" {
				t.Errorf("分区表Excel映射不完整: %+v", row)
			}
		}
	}
	if partitionedRows == 0 || nonPartitionedRows == 0 {
		t.Fatalf("Excel未同时覆盖分区和非分区表: partitioned=%d non_partitioned=%d", partitionedRows, nonPartitionedRows)
	}
}
