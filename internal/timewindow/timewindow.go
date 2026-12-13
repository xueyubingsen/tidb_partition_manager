package timewindow

import (
	"fmt"
	"strings"
	"time"
)

type Rule struct {
	Unit      string
	Count     int
	WeekStart string
	Location  *time.Location
}

func (r Rule) Floor(t time.Time) time.Time {
	t = t.In(r.Location)
	y, m, d := t.Date()
	base := time.Date(y, m, d, 0, 0, 0, 0, r.Location)
	switch strings.ToUpper(r.Unit) {
	case "DAY":
		return base
	case "WEEK":
		want := time.Monday
		if strings.ToUpper(r.WeekStart) == "SATURDAY" {
			want = time.Saturday
		}
		delta := (7 + int(base.Weekday()) - int(want)) % 7
		return base.AddDate(0, 0, -delta)
	case "MONTH":
		return time.Date(y, m, 1, 0, 0, 0, 0, r.Location)
	case "QUARTER":
		quarterStartMonth := time.Month(((int(m)-1)/3)*3 + 1)
		return time.Date(y, quarterStartMonth, 1, 0, 0, 0, 0, r.Location)
	case "YEAR":
		return time.Date(y, 1, 1, 0, 0, 0, 0, r.Location)
	default:
		return base
	}
}

func (r Rule) Add(t time.Time, n int) time.Time {
	step := r.Count * n
	switch strings.ToUpper(r.Unit) {
	case "DAY":
		return t.AddDate(0, 0, step)
	case "WEEK":
		return t.AddDate(0, 0, 7*step)
	case "MONTH":
		return t.AddDate(0, step, 0)
	case "QUARTER":
		return t.AddDate(0, 3*step, 0)
	case "YEAR":
		return t.AddDate(step, 0, 0)
	default:
		return t
	}
}

func (r Rule) Name(lower time.Time) string {
	switch strings.ToUpper(r.Unit) {
	case "DAY", "WEEK":
		return "p" + lower.Format("20060102")
	case "MONTH":
		return "p" + lower.Format("200601")
	case "QUARTER":
		quarter := (int(lower.Month())-1)/3 + 1
		return fmt.Sprintf("p%sQ%d", lower.Format("2006"), quarter)
	case "YEAR":
		return "p" + lower.Format("2006")
	default:
		return "p" + lower.Format("20060102")
	}
}

func ParseDate(s string, loc *time.Location) (time.Time, error) {
	for _, layout := range []string{"2006-01-02", "2006-01-02 15:04:05", "2006-01-02 15:04:05.999999"} {
		if t, err := time.ParseInLocation(layout, strings.TrimSpace(strings.Trim(s, "'")), loc); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("无法解析日期 %q", s)
}
