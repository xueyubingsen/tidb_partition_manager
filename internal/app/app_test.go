package app

import (
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"tidb-partition-manager/internal/policy"
	"tidb-partition-manager/internal/timewindow"
)

func TestDecodeStoredPolicyYAMLPreservesMultilineText(t *testing.T) {
	want := "apiVersion: partition-manager/v1\nmetadata:\n  name: test_cdsp.orders\nspec:\n\tenabled: true\n"
	got, err := decodeStoredPolicyYAML(hex.EncodeToString([]byte(want)))
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("decoded YAML mismatch:\n got=%q\nwant=%q", got, want)
	}
	if _, err := decodeStoredPolicyYAML("not-hex"); err == nil {
		t.Fatal("expected invalid HEX error")
	}
}

func TestSupportedTiDBVersion(t *testing.T) {
	for _, v := range []string{
		"5.7.25-TiDB-v8.5.8",
		"TiDB-v9.0.0",
		"8.0.11-TiDB-v7.1.9-x.x",
		"8.0.11-TiDB-v7.1.9-enterprise-20260901",
	} {
		if !supportedTiDBVersion(v) {
			t.Fatalf("expected supported: %s", v)
		}
	}
	for _, v := range []string{"5.7.25-TiDB-v8.4.0", "5.7.25-TiDB-v7.1.9", "8.0.11-TiDB-v7.1.8-x.x", "8.5.8", "mysql-8.0"} {
		if supportedTiDBVersion(v) {
			t.Fatalf("expected unsupported: %s", v)
		}
	}
}

func TestValidateSaturdayPartitionLayout(t *testing.T) {
	p := policy.Policy{Unit: "WEEK", IntervalCount: 1, WeekStart: "SATURDAY", Timezone: "Asia/Shanghai"}
	parts := []Partition{
		{Name: "pmin", Lower: "MINVALUE", Upper: "2026-08-29"},
		{Name: "p20260829", Lower: "2026-08-29", Upper: "2026-09-05"},
		{Name: "pmax", Lower: "2026-09-05", Upper: "MAXVALUE", Description: "MAXVALUE"},
	}
	if ok, msg := validatePartitionLayout(p, parts); !ok {
		t.Fatal(msg)
	}
	parts[1].Name = "p2026W35"
	if ok, _ := validatePartitionLayout(p, parts); ok {
		t.Fatal("expected invalid partition name")
	}
}

func TestSplitFullName(t *testing.T) {
	schemaName, tableName, err := splitFullName("test.cdsp_input_log")
	if err != nil || schemaName != "test" || tableName != "cdsp_input_log" {
		t.Fatalf("schema=%q table=%q err=%v", schemaName, tableName, err)
	}
	for _, value := range []string{"test", ".table", "test.", "a.b.c"} {
		if _, _, err := splitFullName(value); err == nil {
			t.Fatalf("expected invalid full name: %s", value)
		}
	}
}

func TestOfflineSelectionRetainExcludesCurrentPartition(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	rule := timewindow.Rule{Unit: "DAY", Count: 1, Location: loc}
	normal := make([]Partition, 0, 8)
	for day := 3; day <= 10; day++ {
		lower := time.Date(2026, 5, day, 0, 0, 0, 0, loc)
		upper := lower.AddDate(0, 0, 1)
		normal = append(normal, Partition{Name: rule.Name(lower), Lower: lower.Format("2006-01-02"), Upper: upper.Format("2006-01-02")})
	}
	currentLower := time.Date(2026, 5, 11, 0, 0, 0, 0, loc)
	offline, err := selectOfflinePartitions(normal, currentLower, 7, rule, loc)
	if err != nil {
		t.Fatal(err)
	}
	if len(offline) != 1 || offline[0].Name != "p20260503" {
		t.Fatalf("unexpected offline partitions: %+v", offline)
	}
}

func TestOfflineSelectionRetainOneKeepsPreviousAndCurrent(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	rule := timewindow.Rule{Unit: "DAY", Count: 1, Location: loc}
	normal := []Partition{
		{Name: "p20260508", Lower: "2026-05-08", Upper: "2026-05-09"},
		{Name: "p20260509", Lower: "2026-05-09", Upper: "2026-05-10"},
		{Name: "p20260510", Lower: "2026-05-10", Upper: "2026-05-11"},
		{Name: "p20260511", Lower: "2026-05-11", Upper: "2026-05-12"},
	}
	currentLower := time.Date(2026, 5, 11, 0, 0, 0, 0, loc)
	offline, err := selectOfflinePartitions(normal, currentLower, 1, rule, loc)
	if err != nil {
		t.Fatal(err)
	}
	if len(offline) != 2 || offline[0].Name != "p20260508" || offline[1].Name != "p20260509" {
		t.Fatalf("unexpected offline partitions: %+v", offline)
	}
}

func TestOfflineSelectionUsesWholePolicyPeriods(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	rule := timewindow.Rule{Unit: "MONTH", Count: 6, Location: loc}
	normal := []Partition{
		{Name: "p202501", Lower: "2025-01-01", Upper: "2025-07-01"},
		{Name: "p202507", Lower: "2025-07-01", Upper: "2026-01-01"},
		{Name: "p202601", Lower: "2026-01-01", Upper: "2026-07-01"},
		{Name: "p202607", Lower: "2026-07-01", Upper: "2027-01-01"},
		{Name: "p202701", Lower: "2027-01-01", Upper: "2027-07-01"},
	}
	currentLower := time.Date(2027, 1, 1, 0, 0, 0, 0, loc)
	offline, err := selectOfflinePartitions(normal, currentLower, 1, rule, loc)
	if err != nil {
		t.Fatal(err)
	}
	if len(offline) != 3 || offline[2].Name != "p202601" {
		t.Fatalf("unexpected offline partitions: %+v", offline)
	}
}

func TestPlanContinuitySuggestsNextAsOf(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	rule := timewindow.Rule{Unit: "DAY", Count: 1, Location: loc}
	parts := []Partition{
		{Name: "pmin", Upper: "2026-05-04"},
		{Name: "p20260504", Lower: "2026-05-04", Upper: "2026-05-05"},
		{Name: "pmax", Lower: "2026-05-05", Upper: "MAXVALUE"},
	}
	normal := parts[1:2]
	currentLower := time.Date(2026, 5, 11, 0, 0, 0, 0, loc)
	_, err := ensurePlanContinuity(parts, normal, currentLower, rule, loc, "2026-05-11")
	if err == nil || !strings.Contains(err.Error(), "--as-of 2026-05-05") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestLocateCurrentPartitionLowerUsesExistingSixMonthAnchor(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	rule := timewindow.Rule{Unit: "MONTH", Count: 6, Location: loc}
	normal := []Partition{
		{Name: "p202501", Lower: "2025-01-01", Upper: "2025-07-01"},
		{Name: "p202507", Lower: "2025-07-01", Upper: "2026-01-01"},
		{Name: "p202601", Lower: "2026-01-01", Upper: "2026-07-01"},
		{Name: "p202607", Lower: "2026-07-01", Upper: "2027-01-01"},
		{Name: "p202701", Lower: "2027-01-01", Upper: "2027-07-01"},
		{Name: "p202707", Lower: "2027-07-01", Upper: "2028-01-01"},
	}
	for _, tc := range []struct {
		asOf string
		want string
	}{
		{asOf: "2026-12-01", want: "2026-07-01"},
		{asOf: "2028-03-01", want: "2028-01-01"},
		{asOf: "2029-03-01", want: "2029-01-01"},
	} {
		at, _ := time.ParseInLocation("2006-01-02", tc.asOf, loc)
		got, err := locateCurrentPartitionLower(at, normal, rule, loc)
		if err != nil {
			t.Fatalf("as-of %s: %v", tc.asOf, err)
		}
		if got.Format("2006-01-02") != tc.want {
			t.Fatalf("as-of %s: got %s, want %s", tc.asOf, got.Format("2006-01-02"), tc.want)
		}
	}
}

func TestLifecycleKeepsExistingNonCalendarHalfYearLayout(t *testing.T) {
	p := policy.Policy{Unit: "MONTH", IntervalCount: 6, Timezone: "Asia/Shanghai"}
	loc, err := time.LoadLocation(p.Timezone)
	if err != nil {
		t.Fatal(err)
	}
	parts := []Partition{
		{Name: "pmin", Lower: "MINVALUE", Upper: "2026-04-01"},
		{Name: "p202604", Lower: "2026-04-01", Upper: "2026-10-01"},
		{Name: "p202610", Lower: "2026-10-01", Upper: "2027-04-01"},
		{Name: "pmax", Lower: "2027-04-01", Upper: "MAXVALUE"},
	}
	if ok, msg := validatePartitionLayout(p, parts); !ok {
		t.Fatalf("existing April/October layout must still pass precheck: %s", msg)
	}
	for _, tc := range []struct{ asOf, want string }{
		{"2026-10-15", "2026-10-01"},
		{"2027-07-01", "2027-04-01"},
	} {
		asOf, err := time.ParseInLocation("2006-01-02", tc.asOf, loc)
		if err != nil {
			t.Fatal(err)
		}
		lower, err := locateCurrentPartitionLowerByPolicy(asOf, parts[1:3], p, loc)
		if err != nil || lower.Format("2006-01-02") != tc.want {
			t.Fatalf("as-of %s: lower=%s, err=%v, want=%s", tc.asOf, lower.Format("2006-01-02"), err, tc.want)
		}
	}
}

func TestLocateCurrentPartitionLowerSupportsMultiYearAndWeek(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	tests := []struct {
		name   string
		rule   timewindow.Rule
		normal []Partition
		asOf   string
		want   string
	}{
		{
			name: "two years",
			rule: timewindow.Rule{Unit: "YEAR", Count: 2, Location: loc},
			normal: []Partition{
				{Name: "p2024", Lower: "2024-01-01", Upper: "2026-01-01"},
				{Name: "p2026", Lower: "2026-01-01", Upper: "2028-01-01"},
			},
			asOf: "2027-06-01",
			want: "2026-01-01",
		},
		{
			name: "two weeks",
			rule: timewindow.Rule{Unit: "WEEK", Count: 2, WeekStart: "MONDAY", Location: loc},
			normal: []Partition{
				{Name: "p20260831", Lower: "2026-08-31", Upper: "2026-09-14"},
				{Name: "p20260914", Lower: "2026-09-14", Upper: "2026-09-28"},
			},
			asOf: "2026-09-10",
			want: "2026-08-31",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			at, _ := time.ParseInLocation("2006-01-02", tc.asOf, loc)
			got, err := locateCurrentPartitionLower(at, tc.normal, tc.rule, loc)
			if err != nil {
				t.Fatal(err)
			}
			if got.Format("2006-01-02") != tc.want {
				t.Fatalf("got %s, want %s", got.Format("2006-01-02"), tc.want)
			}
		})
	}
}

func TestLocateCurrentPartitionLowerRejectsDateBeforeFirstPartition(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	rule := timewindow.Rule{Unit: "MONTH", Count: 6, Location: loc}
	normal := []Partition{{Name: "p202501", Lower: "2025-01-01", Upper: "2025-07-01"}}
	asOf, _ := time.ParseInLocation("2006-01-02", "2024-12-01", loc)
	_, err := locateCurrentPartitionLower(asOf, normal, rule, loc)
	if err == nil || !strings.Contains(err.Error(), "早于首个普通分区下界") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestBuildInitializationActionsByDayInBatches(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	p := policy.Policy{
		Schema:              "cdsp",
		Table:               "test",
		Unit:                "DAY",
		IntervalCount:       1,
		PrecreatePartitions: 2,
	}
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, loc)
	asOf := time.Date(2026, 9, 3, 0, 0, 0, 0, loc)
	summary, actions, err := buildInitializationActions(p, start, asOf, 2, 20, false)
	if err != nil {
		t.Fatal(err)
	}
	if summary.PartitionCount != 5 || summary.BatchCount != 3 || summary.FirstPartition != "p20260901" || summary.LastPartition != "p20260905" || summary.EndDate != "2026-09-06" {
		t.Fatalf("unexpected summary: %+v", summary)
	}
	if actions[0].Type != "INITIALIZE_BASE_PARTITIONS" || !strings.Contains(actions[0].SQL, "REORGANIZE PARTITION `pmin`,`pmax`") {
		t.Fatalf("unexpected first action: %+v", actions[0])
	}
	if actions[2].Type != "INITIALIZE_APPEND_PARTITIONS" || actions[2].Lower != "2026-09-05" || actions[2].Upper != "2026-09-06" {
		t.Fatalf("unexpected last action: %+v", actions[2])
	}
}

func TestInitializationPrecreationFollowsManageMode(t *testing.T) {
	base := policy.Policy{ManageMode: "normal", PrecreatePartitions: 2}
	if got := policyForInitialization(base).PrecreatePartitions; got != 2 {
		t.Fatalf("normal precreate=%d", got)
	}
	base.ManageMode = "append"
	if got := policyForInitialization(base).PrecreatePartitions; got != 2 {
		t.Fatalf("append precreate=%d", got)
	}
	base.ManageMode = "remove"
	if got := policyForInitialization(base).PrecreatePartitions; got != 0 {
		t.Fatalf("remove precreate=%d", got)
	}
}

func TestBuildInitializationActionsByMondayWeek(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	p := policy.Policy{
		Schema:        "cdsp",
		Table:         "weekly_test",
		Unit:          "WEEK",
		IntervalCount: 1,
		WeekStart:     "MONDAY",
	}
	start := time.Date(2026, 8, 31, 0, 0, 0, 0, loc)
	asOf := time.Date(2026, 9, 8, 0, 0, 0, 0, loc)
	summary, actions, err := buildInitializationActions(p, start, asOf, 10, 20, false)
	if err != nil {
		t.Fatal(err)
	}
	if summary.PartitionCount != 2 || summary.FirstPartition != "p20260831" || summary.LastPartition != "p20260907" || summary.EndDate != "2026-09-14" {
		t.Fatalf("unexpected summary: %+v", summary)
	}
	if len(actions) != 1 || !strings.Contains(actions[0].SQL, "PARTITION `p20260907` VALUES LESS THAN ('2026-09-14')") {
		t.Fatalf("unexpected actions: %+v", actions)
	}
}

func TestBuildInitializationActionsByQuarter(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	p := policy.Policy{
		Schema:              "cdsp",
		Table:               "quarterly_test",
		Unit:                "QUARTER",
		IntervalCount:       1,
		PrecreatePartitions: 2,
	}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, loc)
	asOf := time.Date(2026, 5, 15, 0, 0, 0, 0, loc)
	summary, actions, err := buildInitializationActions(p, start, asOf, 10, 20, false)
	if err != nil {
		t.Fatal(err)
	}
	if summary.PartitionCount != 4 || summary.FirstPartition != "p2026Q1" || summary.LastPartition != "p2026Q4" || summary.EndDate != "2027-01-01" {
		t.Fatalf("unexpected summary: %+v", summary)
	}
	if len(actions) != 1 || !strings.Contains(actions[0].SQL, "PARTITION `p2026Q1` VALUES LESS THAN ('2026-04-01')") || !strings.Contains(actions[0].SQL, "PARTITION `p2026Q4` VALUES LESS THAN ('2027-01-01')") {
		t.Fatalf("unexpected actions: %+v", actions)
	}
}

func TestValidateQuarterPartitionLayout(t *testing.T) {
	p := policy.Policy{Unit: "QUARTER", IntervalCount: 1, Timezone: "Asia/Shanghai"}
	parts := []Partition{
		{Name: "pmin", Lower: "MINVALUE", Upper: "2026-01-01"},
		{Name: "p2026Q1", Lower: "2026-01-01", Upper: "2026-04-01"},
		{Name: "p2026Q2", Lower: "2026-04-01", Upper: "2026-07-01"},
		{Name: "pmax", Lower: "2026-07-01", Upper: "MAXVALUE", Description: "MAXVALUE"},
	}
	if ok, msg := validatePartitionLayout(p, parts); !ok {
		t.Fatal(msg)
	}
	parts[2].Name = "p202604"
	if ok, _ := validatePartitionLayout(p, parts); ok {
		t.Fatal("expected invalid quarter partition name")
	}
}

func TestValidatePartitionLayoutAcrossPolicyTransition(t *testing.T) {
	p := policy.Policy{
		Unit:          "MONTH",
		IntervalCount: 1,
		WeekStart:     "MONDAY",
		Timezone:      "Asia/Shanghai",
		RuleVersions: []policy.RuleVersion{
			{Version: 1, Unit: "QUARTER", IntervalCount: 1, WeekStart: "MONDAY"},
			{Version: 2, EffectiveFrom: "2027-01-01", Unit: "MONTH", IntervalCount: 1, WeekStart: "MONDAY"},
		},
	}
	parts := []Partition{
		{Name: "pmin", Lower: "MINVALUE", Upper: "2026-07-01"},
		{Name: "p2026Q3", Lower: "2026-07-01", Upper: "2026-10-01"},
		{Name: "p2026Q4", Lower: "2026-10-01", Upper: "2027-01-01"},
		{Name: "p202701", Lower: "2027-01-01", Upper: "2027-02-01"},
		{Name: "p202702", Lower: "2027-02-01", Upper: "2027-03-01"},
		{Name: "pmax", Lower: "2027-03-01", Upper: "MAXVALUE", Description: "MAXVALUE"},
	}
	if ok, msg := validatePartitionLayout(p, parts); !ok {
		t.Fatal(msg)
	} else if !strings.Contains(msg, "分段校验通过") {
		t.Fatalf("unexpected message: %s", msg)
	}
	parts[3].Name = "p2027Q1"
	if ok, _ := validatePartitionLayout(p, parts); ok {
		t.Fatal("new partitions must follow the monthly naming rule")
	}
}

func TestPolicyRuleSelectionBeforeAndAfterFutureTransition(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	p := policy.Policy{
		Unit: "WEEK", IntervalCount: 2, WeekStart: "MONDAY", Timezone: "Asia/Shanghai",
		RuleVersions: []policy.RuleVersion{
			{Version: 1, Unit: "WEEK", IntervalCount: 1, WeekStart: "MONDAY"},
			{Version: 2, EffectiveFrom: "2026-11-16", Unit: "WEEK", IntervalCount: 2, WeekStart: "MONDAY"},
		},
	}
	before, _ := time.ParseInLocation("2006-01-02", "2026-10-21", loc)
	rule, err := partitionRuleAt(p, before, loc)
	if err != nil || rule.Count != 1 {
		t.Fatalf("before transition: rule=%+v err=%v", rule, err)
	}
	transition, _ := time.ParseInLocation("2006-01-02", "2026-11-16", loc)
	rule, err = partitionRuleAt(p, transition, loc)
	if err != nil || rule.Count != 2 {
		t.Fatalf("at transition: rule=%+v err=%v", rule, err)
	}
	weekBefore, _ := time.ParseInLocation("2006-01-02", "2026-11-09", loc)
	next, err := nextPolicyBoundary(p, weekBefore, loc)
	if err != nil || next.Format("2006-01-02") != "2026-11-16" {
		t.Fatalf("boundary before transition: next=%s err=%v", next, err)
	}
	next, err = nextPolicyBoundary(p, transition, loc)
	if err != nil || next.Format("2006-01-02") != "2026-11-30" {
		t.Fatalf("boundary after transition: next=%s err=%v", next, err)
	}
}

func TestPolicyUpdateAllowsOnlySixMutableFields(t *testing.T) {
	old := policy.Policy{
		Name: "test.t", Enabled: true, Schema: "test", Table: "t",
		PartitionType: "RANGE_COLUMNS", Column: "bdate", ColumnType: "DATE", Timezone: "Asia/Shanghai",
		Unit: "QUARTER", IntervalCount: 1, WeekStart: "MONDAY",
		RetainPartitions: 2, PrecreatePartitions: 2, OfflineGraceDays: 3, ManageMode: "append",
		ArchiveSchema: "test_archive", ArchiveTablePattern: "${table}__${partition}",
		PMinDataAction: "BLOCK_AND_ALERT", PMaxDataAction: "BLOCK_AND_ALERT",
	}
	next := old
	next.Unit = "MONTH"
	next.RetainPartitions = 3
	next.ManageMode = "normal"
	changes := mutablePolicyChanges(old, next)
	if len(changes) != 3 || changes[0].Field != "unit" || changes[2].Field != "manageMode" {
		t.Fatalf("unexpected changes: %+v", changes)
	}
	if difference := immutablePolicyDifference(old, next); difference != "" {
		t.Fatalf("mutable update rejected: %s", difference)
	}
	next.Column = "other_date"
	if difference := immutablePolicyDifference(old, next); !strings.Contains(difference, "partition.column") {
		t.Fatalf("expected immutable column difference, got %q", difference)
	}
}

func TestBuildInitializationActionsLimits(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	p := policy.Policy{Schema: "cdsp", Table: "test", Unit: "DAY", IntervalCount: 1}
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, loc)
	asOf := time.Date(2026, 9, 3, 0, 0, 0, 0, loc)
	if _, _, err := buildInitializationActions(p, start, asOf, 2, 2, false); err == nil || !strings.Contains(err.Error(), "安全上限") {
		t.Fatalf("expected partition limit error, got %v", err)
	}
	if _, _, err := buildInitializationActions(p, asOf, start, 2, 20, false); err == nil || !strings.Contains(err.Error(), "--as-of") {
		t.Fatalf("expected date order error, got %v", err)
	}
}

func TestBuildInitializationActionsFromSinglePMin(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	p := policy.Policy{
		Schema:              "test",
		Table:               "tmp1",
		Unit:                "WEEK",
		IntervalCount:       1,
		WeekStart:           "MONDAY",
		PrecreatePartitions: 2,
	}
	start := time.Date(2025, 12, 29, 0, 0, 0, 0, loc)
	asOf := time.Date(2026, 3, 1, 0, 0, 0, 0, loc)
	summary, actions, err := buildInitializationActions(p, start, asOf, 128, 2048, true)
	if err != nil {
		t.Fatal(err)
	}
	if summary.PartitionCount != 11 || summary.FirstPartition != "p20251229" || summary.LastPartition != "p20260309" || summary.EndDate != "2026-03-16" {
		t.Fatalf("unexpected summary: %+v", summary)
	}
	if len(actions) != 1 || actions[0].Type != "INITIALIZE_BASE_FROM_PMIN" {
		t.Fatalf("unexpected actions: %+v", actions)
	}
	if !strings.Contains(actions[0].SQL, "REORGANIZE PARTITION `pmin` INTO") || strings.Contains(actions[0].SQL, "REORGANIZE PARTITION `pmin`,`pmax`") {
		t.Fatalf("unexpected single-pmin DDL: %s", actions[0].SQL)
	}
	if !strings.Contains(actions[0].SQL, "PARTITION `pmin` VALUES LESS THAN ('2025-12-29')") || !strings.Contains(actions[0].SQL, "PARTITION `pmax` VALUES LESS THAN (MAXVALUE)") {
		t.Fatalf("missing sentinels: %s", actions[0].SQL)
	}
}

func TestSinglePMinSkeleton(t *testing.T) {
	if !isSinglePMinSkeleton([]Partition{{Name: "pmin", Description: "MAXVALUE"}}) {
		t.Fatal("expected single pmin MAXVALUE skeleton")
	}
	if !isSinglePMinSkeleton([]Partition{{Name: "pmin", Description: "MAXVALUE /* enterprise encoding */"}}) {
		t.Fatal("single pmin topology should tolerate enterprise boundary representation")
	}
	if isSinglePMinSkeleton([]Partition{{Name: "other", Description: "MAXVALUE"}}) {
		t.Fatal("single partition not named pmin must not be accepted")
	}
}

func TestFailedCheckSummary(t *testing.T) {
	checks := []Check{
		{Name: "tidb_version", OK: true, Message: "supported"},
		{Name: "pmin_empty", OK: false, Message: "row_count=3"},
		{Name: "archive_schema", OK: false, Message: "schema=cdsp_archive"},
	}
	got := failedCheckSummary(checks)
	if got != "pmin_empty=row_count=3; archive_schema=schema=cdsp_archive" {
		t.Fatalf("unexpected summary: %s", got)
	}
}
