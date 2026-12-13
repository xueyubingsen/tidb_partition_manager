package policy

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseWeekPolicy(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "policy.yaml")
	raw := `metadata:
  name: cdsp.test
spec:
  enabled: true
  table:
    schema: cdsp
    name: test
  partition:
    type: RANGE_COLUMNS
    column: bdate
    columnType: DATETIME(6)
    timezone: Asia/Shanghai
    interval:
      unit: WEEK
      count: 1
      weekStart: SATURDAY
  lifecycle:
    retainPartitions: 1
    precreatePartitions: 2
    offlineGraceDays: 3
  archive:
    schema: cdsp_archive
`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if p.Unit != "WEEK" || p.WeekStart != "SATURDAY" || p.RetainPartitions != 1 || p.ManageMode != "normal" {
		t.Fatalf("unexpected policy: %+v", p)
	}
}

func TestParseWeekPolicyDefaultsToMonday(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "policy.yaml")
	raw := `metadata:
  name: cdsp.week_default
spec:
  table:
    schema: cdsp
    name: week_default
  partition:
    type: RANGE_COLUMNS
    column: bdate
    columnType: DATE
    interval:
      unit: WEEK
      count: 1
  lifecycle:
    retainPartitions: 1
    precreatePartitions: 2
  archive:
    schema: cdsp_archive
`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if p.WeekStart != "MONDAY" {
		t.Fatalf("default weekStart=%s, want MONDAY", p.WeekStart)
	}
}

func TestManageModeConditionalValidation(t *testing.T) {
	appendPolicy := validPolicyForTest()
	appendPolicy.ManageMode = "append"
	appendPolicy.RetainPartitions = 0
	appendPolicy.ArchiveSchema = ""
	if err := appendPolicy.Validate(); err != nil {
		t.Fatalf("append不应要求retention和archive: %v", err)
	}

	removePolicy := validPolicyForTest()
	removePolicy.ManageMode = "remove"
	removePolicy.PrecreatePartitions = 0
	if err := removePolicy.Validate(); err != nil {
		t.Fatalf("remove应通过校验: %v", err)
	}

	bad := validPolicyForTest()
	bad.ManageMode = "invalid"
	if err := bad.Validate(); err == nil {
		t.Fatal("expected invalid manageMode error")
	}

	for _, tc := range []struct {
		mode      string
		retention bool
		precreate bool
	}{
		{mode: "normal", retention: true, precreate: true},
		{mode: "append", retention: false, precreate: true},
		{mode: "remove", retention: true, precreate: false},
	} {
		p := validPolicyForTest()
		p.ManageMode = tc.mode
		if p.MaintainsRetention() != tc.retention || p.MaintainsPrecreation() != tc.precreate {
			t.Fatalf("mode=%s retention=%t precreation=%t", tc.mode, p.MaintainsRetention(), p.MaintainsPrecreation())
		}
	}
}

func TestQuarterPolicyValidation(t *testing.T) {
	p := validPolicyForTest()
	p.Unit = "QUARTER"
	if err := p.Validate(); err != nil {
		t.Fatalf("QUARTER should be supported: %v", err)
	}
}

func TestParseAppendPolicyWithoutRetentionOrArchive(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "append.yaml")
	raw := `metadata:
  name: cdsp.append_test
spec:
  table:
    schema: cdsp
    name: append_test
  partition:
    type: RANGE_COLUMNS
    column: bdate
    columnType: DATE
    interval:
      unit: DAY
      count: 1
  lifecycle:
    manageMode: append
    precreatePartitions: 2
`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if p.ManageMode != "append" || p.RetainPartitions != 0 || p.ArchiveSchema != "" {
		t.Fatalf("unexpected append policy: %+v", p)
	}
}

func TestParseAppendPolicyStartDate(t *testing.T) {
	p, err := Parse(`metadata:
  name: cdsp.append_with_start
spec:
  table:
    schema: cdsp
    name: append_with_start
  partition:
    type: RANGE_COLUMNS
    column: bdate
    columnType: DATE
    interval:
      unit: MONTH
      count: 1
  lifecycle:
    manageMode: append
    startDate: 2025-01-01
    precreatePartitions: 2
`)
	if err != nil {
		t.Fatal(err)
	}
	if p.StartDate != "2025-01-01" {
		t.Fatalf("startDate=%q", p.StartDate)
	}
}

func TestNonPartitionPolicy(t *testing.T) {
	p, err := Parse(`metadata:
  name: cdsp.config
spec:
  table:
    schema: cdsp
    name: config
  partition:
    type: none
`)
	if err != nil {
		t.Fatal(err)
	}
	if p.PartitionType != "NONE" || p.Column != "" || p.Unit != "" {
		t.Fatalf("unexpected NONE policy: %+v", p)
	}
}

func validPolicyForTest() Policy {
	return Policy{
		Name:                "cdsp.test",
		ManageMode:          "normal",
		Schema:              "cdsp",
		Table:               "test",
		PartitionType:       "RANGE_COLUMNS",
		Column:              "bdate",
		ColumnType:          "DATE",
		Timezone:            "Asia/Shanghai",
		Unit:                "DAY",
		IntervalCount:       1,
		WeekStart:           "MONDAY",
		RetainPartitions:    1,
		PrecreatePartitions: 2,
		ArchiveSchema:       "cdsp_archive",
	}
}

func TestRejectYAMLList(t *testing.T) {
	_, err := parseSimpleYAML("x:\n  - a\n")
	if err == nil {
		t.Fatal("expected error")
	}
}
