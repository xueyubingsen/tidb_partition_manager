package timewindow

import (
	"testing"
	"time"
)

func TestSaturdayWeek(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	r := Rule{Unit: "WEEK", Count: 1, WeekStart: "SATURDAY", Location: loc}
	got := r.Floor(time.Date(2026, 9, 2, 13, 0, 0, 0, loc))
	if got.Format("2006-01-02") != "2026-08-29" {
		t.Fatalf("got %s", got)
	}
	if r.Name(got) != "p20260829" {
		t.Fatalf("name=%s", r.Name(got))
	}
	if r.Add(got, 1).Format("2006-01-02") != "2026-09-05" {
		t.Fatal("周上界错误")
	}
}

func TestWeekDefaultsToMonday(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	r := Rule{Unit: "WEEK", Count: 1, Location: loc}
	got := r.Floor(time.Date(2026, 9, 2, 13, 0, 0, 0, loc))
	if got.Format("2006-01-02") != "2026-08-31" {
		t.Fatalf("got %s, want Monday 2026-08-31", got.Format("2006-01-02"))
	}
}

func TestNames(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	d := time.Date(2026, 9, 1, 0, 0, 0, 0, loc)
	for _, tc := range []struct{ unit, want string }{{"DAY", "p20260901"}, {"MONTH", "p202609"}, {"QUARTER", "p2026Q3"}, {"YEAR", "p2026"}} {
		r := Rule{Unit: tc.unit, Count: 1, Location: loc}
		if got := r.Name(d); got != tc.want {
			t.Fatalf("%s: %s", tc.unit, got)
		}
	}
}

func TestQuarterFloorAddAndName(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	r := Rule{Unit: "QUARTER", Count: 1, Location: loc}
	for _, tc := range []struct {
		input string
		floor string
		name  string
		upper string
	}{
		{input: "2026-01-15", floor: "2026-01-01", name: "p2026Q1", upper: "2026-04-01"},
		{input: "2026-04-30", floor: "2026-04-01", name: "p2026Q2", upper: "2026-07-01"},
		{input: "2026-09-30", floor: "2026-07-01", name: "p2026Q3", upper: "2026-10-01"},
		{input: "2026-12-31", floor: "2026-10-01", name: "p2026Q4", upper: "2027-01-01"},
	} {
		input, _ := time.ParseInLocation("2006-01-02", tc.input, loc)
		floor := r.Floor(input)
		if got := floor.Format("2006-01-02"); got != tc.floor {
			t.Fatalf("input=%s floor=%s want=%s", tc.input, got, tc.floor)
		}
		if got := r.Name(floor); got != tc.name {
			t.Fatalf("input=%s name=%s want=%s", tc.input, got, tc.name)
		}
		if got := r.Add(floor, 1).Format("2006-01-02"); got != tc.upper {
			t.Fatalf("input=%s upper=%s want=%s", tc.input, got, tc.upper)
		}
	}
}

func TestTwoQuarterInterval(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	r := Rule{Unit: "QUARTER", Count: 2, Location: loc}
	lower := time.Date(2026, 1, 1, 0, 0, 0, 0, loc)
	if got := r.Add(lower, 1).Format("2006-01-02"); got != "2026-07-01" {
		t.Fatalf("upper=%s", got)
	}
	if got := r.Add(lower, 2).Format("2006-01-02"); got != "2027-01-01" {
		t.Fatalf("second upper=%s", got)
	}
}
