package app

import (
	"strings"
	"testing"

	"tidb-partition-manager/internal/policy"
)

func tableCreatePolicy() policy.Policy {
	return policy.Policy{
		Name:                "test.orders",
		Enabled:             true,
		ManageMode:          "normal",
		Schema:              "test",
		Table:               "orders",
		PartitionType:       "RANGE_COLUMNS",
		Column:              "bdate",
		ColumnType:          "DATE",
		Timezone:            "Asia/Shanghai",
		Unit:                "MONTH",
		IntervalCount:       1,
		RetainPartitions:    2,
		PrecreatePartitions: 2,
	}
}

func TestBuildCreateTableSQLWithPolicyPartitions(t *testing.T) {
	p := tableCreatePolicy()
	raw := "-- source ddl\nCREATE TABLE `orders` (\n  `id` bigint NOT NULL,\n  `bdate` date NOT NULL,\n  `note` varchar(30) DEFAULT 'a;b',\n  PRIMARY KEY (`id`,`bdate`)\n) ENGINE=SequoiaDB"
	got, err := buildCreateTableSQL(raw, "test", "orders", p, "2026-03-15", 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"CREATE TABLE `test`.`orders`",
		"ENGINE=InnoDB",
		"PARTITION BY RANGE COLUMNS (`bdate`)",
		"PARTITION `pmin` VALUES LESS THAN ('2026-01-01')",
		"PARTITION `p202601` VALUES LESS THAN ('2026-02-01')",
		"PARTITION `p202605` VALUES LESS THAN ('2026-06-01')",
		"PARTITION `pmax` VALUES LESS THAN (MAXVALUE)",
	} {
		if !strings.Contains(got.SQL, want) {
			t.Fatalf("generated SQL missing %q:\n%s", want, got.SQL)
		}
	}
	if got.PartitionCount != 5 || got.FirstPartition != "p202601" || got.LastPartition != "p202605" || got.EndDate != "2026-06-01" {
		t.Fatalf("unexpected summary: %+v", got)
	}
}

func TestBuildCreateTableSQLUsesNaturalHalfYears(t *testing.T) {
	p := tableCreatePolicy()
	p.IntervalCount = 6
	p.RetainPartitions = 1
	p.OfflineGraceDays = 3
	const ddl = "CREATE TABLE orders(id bigint, bdate DATE, PRIMARY KEY(id,bdate))"
	for _, asOf := range []string{"2026-07-01", "2026-10-15", "2026-12-31"} {
		t.Run(asOf, func(t *testing.T) {
			got, err := buildCreateTableSQL(ddl, "test", "orders", p, asOf, 100)
			if err != nil {
				t.Fatal(err)
			}
			wantPartitions := "PARTITION BY RANGE COLUMNS (`bdate`) (\n" +
				"  PARTITION `pmin` VALUES LESS THAN ('2026-01-01'),\n" +
				"  PARTITION `p202601` VALUES LESS THAN ('2026-07-01'),\n" +
				"  PARTITION `p202607` VALUES LESS THAN ('2027-01-01'),\n" +
				"  PARTITION `p202701` VALUES LESS THAN ('2027-07-01'),\n" +
				"  PARTITION `p202707` VALUES LESS THAN ('2028-01-01'),\n" +
				"  PARTITION `pmax` VALUES LESS THAN (MAXVALUE)\n);"
			if !strings.HasSuffix(got.SQL, wantPartitions) {
				t.Fatalf("unexpected partitions:\n%s", got.SQL)
			}
			if got.AsOfDate != asOf || got.StartDate != "2026-01-01" || got.EndDate != "2028-01-01" ||
				got.PartitionCount != 4 || got.FirstPartition != "p202601" || got.LastPartition != "p202707" {
				t.Fatalf("unexpected summary: %+v", got)
			}
		})
	}
}

func TestBuildCreateTableSQLHalfYearBoundariesInRemoveMode(t *testing.T) {
	p := tableCreatePolicy()
	p.IntervalCount = 6
	p.RetainPartitions = 1
	p.ManageMode = "remove"
	for _, tc := range []struct {
		asOf  string
		last  string
		upper string
	}{
		{"2026-06-30", "p202601", "2026-07-01"},
		{"2026-07-01", "p202607", "2027-01-01"},
		{"2026-12-31", "p202607", "2027-01-01"},
		{"2027-01-01", "p202701", "2027-07-01"},
	} {
		t.Run(tc.asOf, func(t *testing.T) {
			got, err := buildCreateTableSQL("CREATE TABLE orders(id bigint, bdate DATE)", "test", "orders", p, tc.asOf, 100)
			if err != nil {
				t.Fatal(err)
			}
			if got.PartitionCount != 2 || got.LastPartition != tc.last || got.EndDate != tc.upper {
				t.Fatalf("remove should keep one historical partition and the current half-year only: %+v", got)
			}
		})
	}
}

func TestBuildCreateTableSQLHalfYearAppendKeepsExplicitAnchor(t *testing.T) {
	p := tableCreatePolicy()
	p.IntervalCount = 6
	p.ManageMode = "append"
	p.StartDate = "2026-04-01"
	got, err := buildCreateTableSQL("CREATE TABLE orders(id bigint, bdate DATE)", "test", "orders", p, "2026-10-15", 100)
	if err != nil {
		t.Fatal(err)
	}
	if got.StartDate != p.StartDate || got.PartitionCount != 4 || got.FirstPartition != "p202604" ||
		!strings.Contains(got.SQL, "PARTITION `p202610` VALUES LESS THAN ('2027-04-01')") {
		t.Fatalf("append should preserve the explicit April anchor: %+v", got)
	}
}

func TestBuildCreateTableSQLOtherMultiMonthCountsKeepExistingAlignment(t *testing.T) {
	p := tableCreatePolicy()
	p.IntervalCount = 5
	p.RetainPartitions = 1
	got, err := buildCreateTableSQL("CREATE TABLE orders(id bigint, bdate DATE)", "test", "orders", p, "2026-10-15", 100)
	if err != nil {
		t.Fatal(err)
	}
	if got.FirstPartition != "p202605" || !strings.Contains(got.SQL, "PARTITION `p202610` VALUES LESS THAN ('2027-03-01')") {
		t.Fatalf("the old alignment should remain in effect for MONTH/5: %+v", got)
	}
}

func TestBuildCreateTableSQLRemoveModeDoesNotPrecreate(t *testing.T) {
	p := tableCreatePolicy()
	p.ManageMode = "remove"
	got, err := buildCreateTableSQL("CREATE TABLE orders(id bigint, bdate DATE, PRIMARY KEY(id,bdate))", "test", "orders", p, "2026-03-15", 100)
	if err != nil {
		t.Fatal(err)
	}
	if got.PartitionCount != 3 || got.LastPartition != "p202603" {
		t.Fatalf("remove mode should not precreate: %+v", got)
	}
}

func TestBuildCreateTableSQLNonPartitioned(t *testing.T) {
	p := tableCreatePolicy()
	p.PartitionType = "NONE"
	got, err := buildCreateTableSQL("CREATE TABLE IF NOT EXISTS test.orders(id bigint, note varchar(30) COMMENT 'ENGINE=SequoiaDB') ENGINE=SequoiaDB;", "test", "orders", p, "2026-03-15", 100)
	if err != nil {
		t.Fatal(err)
	}
	if got.Partitioned || got.PartitionCount != 0 || strings.Contains(strings.ToUpper(got.SQL), "PARTITION BY") || !strings.Contains(got.SQL, "ENGINE=InnoDB") {
		t.Fatalf("unexpected nonpartitioned result: %+v", got)
	}
	if strings.Contains(strings.ToUpper(got.SQL), "IF NOT EXISTS") || !strings.Contains(got.SQL, "COMMENT 'ENGINE=SequoiaDB'") {
		t.Fatalf("IF NOT EXISTS should be removed and comments preserved: %s", got.SQL)
	}
}

func TestBuildCreateTableSQLValidation(t *testing.T) {
	p := tableCreatePolicy()
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{"multiple statements", "CREATE TABLE orders(id int); DROP TABLE x", "只能包含一条"},
		{"wrong table", "CREATE TABLE other(id int, bdate date)", "不一致"},
		{"partition present", "CREATE TABLE orders(id int, bdate date) PARTITION BY RANGE COLUMNS(bdate) (PARTITION pmax VALUES LESS THAN(MAXVALUE))", "已经包含PARTITION BY"},
		{"missing column", "CREATE TABLE orders(id int)", "未找到策略分区列"},
		{"wrong type", "CREATE TABLE orders(id int, bdate datetime(6))", "不匹配"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := buildCreateTableSQL(tc.raw, "test", "orders", p, "2026-03-01", 100)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestBuildCreateTableSQLDatetimePrecision(t *testing.T) {
	p := tableCreatePolicy()
	p.ColumnType = "DATETIME(6)"
	_, err := buildCreateTableSQL("CREATE TABLE orders(id int, bdate datetime(6))", "test", "orders", p, "2026-01-01", 100)
	if err != nil {
		t.Fatal(err)
	}
}

func TestBuildCreateTableSQLAppendUsesPolicyStartDate(t *testing.T) {
	p := tableCreatePolicy()
	p.ManageMode = "append"
	p.RetainPartitions = 0
	p.StartDate = "2026-01-01"
	got, err := buildCreateTableSQL("CREATE TABLE orders(id bigint, bdate DATE, PRIMARY KEY(id,bdate))", "test", "orders", p, "2026-03-15", 100)
	if err != nil {
		t.Fatal(err)
	}
	if got.StartDate != "2026-01-01" || got.PartitionCount != 5 {
		t.Fatalf("append should use lifecycle.startDate and precreate: %+v", got)
	}

	p.StartDate = ""
	if _, err := buildCreateTableSQL("CREATE TABLE orders(id bigint, bdate DATE)", "test", "orders", p, "2026-03-15", 100); err == nil || !strings.Contains(err.Error(), "lifecycle.startDate") {
		t.Fatalf("missing append startDate error=%v", err)
	}
}

func TestBuildCreateTableSQLNormalIgnoresPolicyStartDateAndAppliesRetention(t *testing.T) {
	p := tableCreatePolicy()
	p.StartDate = "2000-01-01"
	got, err := buildCreateTableSQL("CREATE TABLE orders(id bigint, bdate DATE, PRIMARY KEY(id,bdate))", "test", "orders", p, "2026-03-15", 100)
	if err != nil {
		t.Fatal(err)
	}
	if got.StartDate != "2026-01-01" || got.PartitionCount != 5 {
		t.Fatalf("normal should derive lower bound from retention: %+v", got)
	}
}
