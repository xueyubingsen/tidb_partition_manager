package converter

import (
	"archive/zip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tidb-partition-manager/internal/policy"
)

const multiTableYAML = `---
fullName: "cdsp.cdsp_ulbplc_snap"
csAttribute: '{Domain:"large_domain"}'
strategies:
  - fieldName: 'stmt_date'
    fieldType: 'DATE'
    rangeType: YEAR
    rangeNums: 1
    beforeOffset: 5
    afterOffset: 2
    attachMode: 'attach'
---
fullName: "cdsp.cdsp_gcpocul_snap"
strategies:
  - fieldName: 'stmt_date'
    fieldType: 'DATE'
    rangeType: QUARTER
    rangeNums: 1
    beforeOffset: 20
    afterOffset: 2
`

const nonPartitionedYAML = `---
fullName: "cdsp.normal_table"
strategies:
  - attachMode: 'attach'
`

func TestParseMultiDocumentFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.yaml")
	if err := os.WriteFile(path, []byte(multiTableYAML), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("policies=%d", len(got))
	}
	if got[0].FullName != "cdsp.cdsp_ulbplc_snap" || got[0].RangeType != "YEAR" || got[0].BeforeOffset != 5 || got[0].AttachMode != "attach" {
		t.Fatalf("first=%+v", got[0])
	}
	if got[1].RangeType != "QUARTER" || got[1].AfterOffset != 2 {
		t.Fatalf("second=%+v", got[1])
	}
}

func TestAttachModeMapping(t *testing.T) {
	base := SourcePolicy{
		FullName: "cdsp.mode_table", FieldName: "bdate", FieldType: "DATE",
		RangeType: "DAY", RangeNums: 1, BeforeOffset: 3, AfterOffset: 2, Strategies: 1,
	}
	for _, tc := range []struct {
		source string
		want   string
	}{
		{"normal", "normal"},
		{"attach", "append"},
		{"detach", "remove"},
	} {
		source := base
		source.AttachMode = tc.source
		raw, err := Render(source, Options{ManageMode: "normal"})
		if err != nil {
			t.Fatalf("attachMode=%s: %v", tc.source, err)
		}
		if !strings.Contains(raw, "manageMode: "+tc.want) {
			t.Fatalf("attachMode=%s未映射为%s:\n%s", tc.source, tc.want, raw)
		}
	}
	base.AttachMode = ""
	raw, err := Render(base, Options{ManageMode: "remove"})
	if err != nil || !strings.Contains(raw, "manageMode: remove") {
		t.Fatalf("缺失attachMode时未使用命令行默认值: err=%v\n%s", err, raw)
	}
}

func TestRenderedPolicyIsAcceptedByManager(t *testing.T) {
	source := SourcePolicy{
		FullName:     "cdsp.cdsp_gcpocul_snap",
		FieldName:    "stmt_date",
		FieldType:    "DATE",
		RangeType:    "QUARTER",
		RangeNums:    1,
		BeforeOffset: 20,
		AfterOffset:  2,
		Strategies:   1,
	}
	raw, err := Render(source, Options{ManageMode: "normal", OfflineGraceDays: 1})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"name: 'cdsp.cdsp_gcpocul_snap'",
		"schema: 'cdsp'",
		"name: 'cdsp_gcpocul_snap'",
		"column: 'stmt_date'",
		"columnType: DATE",
		"unit: QUARTER",
		"count: 1",
		"retainPartitions: 20",
		"precreatePartitions: 2",
		"schema: 'cdsp_archive'",
	} {
		if !strings.Contains(raw, want) {
			t.Fatalf("missing %q in:\n%s", want, raw)
		}
	}
	path := filepath.Join(t.TempDir(), "converted.yaml")
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := policy.ParseFile(path)
	if err != nil {
		t.Fatalf("目标工具不能解析转换结果: %v\n%s", err, raw)
	}
	if p.Name != source.FullName || p.Unit != "QUARTER" || p.RetainPartitions != 20 || p.PrecreatePartitions != 2 {
		t.Fatalf("policy=%+v", p)
	}
}

func TestRenderedWeekPolicyDefaultsToMonday(t *testing.T) {
	source := SourcePolicy{
		FullName: "cdsp.week_table", FieldName: "bdate", FieldType: "DATE",
		RangeType: "WEEK", RangeNums: 1, BeforeOffset: 2, AfterOffset: 2, Strategies: 1,
	}
	raw, err := Render(source, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(raw, "weekStart: MONDAY") {
		t.Fatalf("default WEEK policy should use MONDAY:\n%s", raw)
	}
}

func TestRejectMultipleStrategies(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.yaml")
	raw := strings.Replace(multiTableYAML, "    fieldType: 'DATE'", "    fieldType: 'DATE'\n  - fieldName: other_date", 1)
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseFile(path); err == nil || !strings.Contains(err.Error(), "仅支持一个strategies") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestMissingPartitionFieldsIsNonPartitioned(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.yaml")
	if err := os.WriteFile(path, []byte(nonPartitionedYAML), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].IsPartitioned() {
		t.Fatalf("expected one non-partitioned table: %+v", got)
	}
	paths, err := WriteAll(got, t.TempDir(), Options{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 1 {
		t.Fatalf("非分区表应生成NONE策略YAML: %v", paths)
	}
	p, err := policy.ParseFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	if p.PartitionType != "NONE" || p.Name != "cdsp.normal_table" {
		t.Fatalf("非分区策略不正确: %+v", p)
	}
}

func TestINTAndSTRINGFieldsAreNonPartitioned(t *testing.T) {
	raw := `---
fullName: "cdsp.int_table"
strategies:
  - fieldName: id
    fieldType: INT
    rangeType: MONTH
    rangeNums: 1
    beforeOffset: 3
    afterOffset: 2
---
fullName: "cdsp.string_table"
strategies:
  - fieldName: code
    fieldType: STRING
    rangeType: DAY
    rangeNums: 1
    beforeOffset: 3
    afterOffset: 2
`
	path := filepath.Join(t.TempDir(), "source.yaml")
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].IsPartitioned() || got[1].IsPartitioned() {
		t.Fatalf("INT和STRING应识别为非分区表: %+v", got)
	}
	output := filepath.Join(t.TempDir(), "mapping.xlsx")
	if err := WriteMappingXLSX(got, Options{}, output, false); err != nil {
		t.Fatal(err)
	}
	rows, err := readMappingXLSX(output)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.SDBUnit != "不分区" || row.SDBCount != nil || row.TiDBUnit != "" || row.TiDBCount != nil {
			t.Fatalf("非日期字段的Excel内容不正确: %+v", row)
		}
	}
}

func TestMissingRangeNumsDefaultsToOne(t *testing.T) {
	raw := `---
fullName: "cdsp.cdsp_acct_account_move_msg"
strategies:
  - fieldName: create_ts
    fieldType: datetime(6)
    rangeType: MONTH
    beforeOffset: 3
    afterOffset: 2
`
	path := filepath.Join(t.TempDir(), "source.yaml")
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].RangeNums != 1 {
		t.Fatalf("缺失rangeNums应默认为1: %+v", got)
	}
	rendered, err := Render(got[0], Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rendered, "unit: MONTH\n      count: 1") {
		t.Fatalf("目标策略没有使用默认count=1:\n%s", rendered)
	}
}

func TestExplicitInvalidOffsetsReportExactField(t *testing.T) {
	source := SourcePolicy{
		FullName: "cdsp.bad_range_nums", FieldName: "bdate", FieldType: "DATE",
		RangeType: "DAY", RangeNums: 0, RangeNumsSet: true,
		BeforeOffset: 3, AfterOffset: 2, Strategies: 1,
	}
	_, err := Render(source, Options{})
	if err == nil || !strings.Contains(err.Error(), "rangeNums必须为正数，当前为0") {
		t.Fatalf("rangeNums错误信息不明确: %v", err)
	}
	source.RangeNums = 1
	source.BeforeOffset = 0
	_, err = Render(source, Options{})
	if err == nil || !strings.Contains(err.Error(), "beforeOffset必须为正数，当前为0") {
		t.Fatalf("beforeOffset错误信息不明确: %v", err)
	}
	source.BeforeOffset = 3
	source.AfterOffset = -1
	_, err = Render(source, Options{})
	if err == nil || !strings.Contains(err.Error(), "afterOffset不能为负数，当前为-1") {
		t.Fatalf("afterOffset错误信息不明确: %v", err)
	}
}

func TestWriteMappingXLSX(t *testing.T) {
	input := filepath.Join(t.TempDir(), "source.yaml")
	if err := os.WriteFile(input, []byte(multiTableYAML), 0600); err != nil {
		t.Fatal(err)
	}
	policies, err := ParseFile(input)
	if err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(t.TempDir(), "mapping.xlsx")
	if err := WriteMappingXLSX(policies, Options{}, output, false); err != nil {
		t.Fatal(err)
	}

	zr, err := zip.OpenReader(output)
	if err != nil {
		t.Fatalf("生成文件不是有效的XLSX/ZIP: %v", err)
	}
	defer zr.Close()
	var sheet string
	for _, f := range zr.File {
		if f.Name != "xl/worksheets/sheet1.xml" {
			continue
		}
		r, openErr := f.Open()
		if openErr != nil {
			t.Fatal(openErr)
		}
		body, readErr := io.ReadAll(r)
		_ = r.Close()
		if readErr != nil {
			t.Fatal(readErr)
		}
		sheet = string(body)
	}
	for _, want := range []string{
		"库名", "表名", "全名", "SDB分区字段", "SDB分区字段类型",
		"SDB分区单位", "SDB分区单位个数", "SDB保留分区数", "SDB预建分区数", "SDB管理模式",
		"TiDB分区字段", "TiDB分区字段类型", "TiDB分区单位", "TiDB分区单位个数",
		"TiDB保留分区数", "TiDB预建分区数", "TiDB管理模式",
		"cdsp_ulbplc_snap", "YEAR", "append", "cdsp_gcpocul_snap", "QUARTER", `<autoFilter ref="A1:Q3"/>`,
	} {
		if !strings.Contains(sheet, want) {
			t.Fatalf("sheet1.xml缺少%q: %s", want, sheet)
		}
	}
	nonPartitioned := SourcePolicy{FullName: "cdsp.normal_table", Strategies: 1}
	if err := WriteMappingXLSX([]SourcePolicy{nonPartitioned, policies[0]}, Options{}, output, false); err != nil {
		t.Fatalf("追加Excel失败: %v", err)
	}
	rows, err := readMappingXLSX(output)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("追加和去重后应有3行，实际%d: %+v", len(rows), rows)
	}
	if rows[2].FullName != "cdsp.normal_table" || rows[2].SDBUnit != "不分区" || rows[2].SDBCount != nil || rows[2].TiDBUnit != "" || rows[2].TiDBCount != nil {
		t.Fatalf("非分区表Excel内容不正确: %+v", rows[2])
	}
	if rows[0].SDBField != "stmt_date" || rows[0].SDBFieldType != "DATE" || rows[0].SDBRetain == nil || *rows[0].SDBRetain != 5 || rows[0].SDBPrecreate == nil || *rows[0].SDBPrecreate != 2 || rows[0].SDBManageMode != "attach" {
		t.Fatalf("SDB映射列不正确: %+v", rows[0])
	}
	if rows[0].TiDBField != "stmt_date" || rows[0].TiDBFieldType != "DATE" || rows[0].TiDBRetain == nil || *rows[0].TiDBRetain != 5 || rows[0].TiDBPrecreate == nil || *rows[0].TiDBPrecreate != 2 || rows[0].TiDBManageMode != "append" {
		t.Fatalf("TiDB映射列不正确: %+v", rows[0])
	}
	if err := WriteMappingXLSX([]SourcePolicy{nonPartitioned}, Options{}, output, true); err != nil {
		t.Fatalf("覆盖Excel失败: %v", err)
	}
	rows, err = readMappingXLSX(output)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].FullName != "cdsp.normal_table" {
		t.Fatalf("覆盖后内容不正确: %+v", rows)
	}
}
