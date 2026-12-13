package tablefmt

import (
	"bytes"
	"strings"
	"testing"
)

func TestRenderMySQLStyle(t *testing.T) {
	var b bytes.Buffer
	Render(&b, []string{"状态", "name"}, [][]string{{"成功", "p1"}})
	out := b.String()
	if !strings.Contains(out, "| 状态 | name |") {
		t.Fatalf("header not aligned:\n%s", out)
	}
	if !strings.Contains(out, "| 成功 | p1   |") {
		t.Fatalf("row not aligned:\n%s", out)
	}
	if !strings.Contains(out, "1 row(s) in set") {
		t.Fatalf("missing row count:\n%s", out)
	}
}
