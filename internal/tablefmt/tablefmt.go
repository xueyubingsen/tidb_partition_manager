package tablefmt

import (
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

// Render输出与mysql命令行客户端相似的ASCII表格，并按中英文显示宽度对齐。
func Render(w io.Writer, headers []string, rows [][]string) {
	if len(headers) == 0 {
		fmt.Fprintln(w, "Empty set")
		return
	}
	widths := make([]int, len(headers))
	for i, header := range headers {
		headers[i] = clean(header)
		widths[i] = displayWidth(headers[i])
	}
	cleanRows := make([][]string, 0, len(rows))
	for _, row := range rows {
		out := make([]string, len(headers))
		for i := range headers {
			if i < len(row) {
				out[i] = clean(row[i])
			}
			if n := displayWidth(out[i]); n > widths[i] {
				widths[i] = n
			}
		}
		cleanRows = append(cleanRows, out)
	}
	border := func() {
		fmt.Fprint(w, "+")
		for _, width := range widths {
			fmt.Fprint(w, strings.Repeat("-", width+2), "+")
		}
		fmt.Fprintln(w)
	}
	line := func(values []string) {
		fmt.Fprint(w, "|")
		for i, value := range values {
			fmt.Fprintf(w, " %s%s |", value, strings.Repeat(" ", widths[i]-displayWidth(value)))
		}
		fmt.Fprintln(w)
	}
	border()
	line(headers)
	border()
	for _, row := range cleanRows {
		line(row)
	}
	border()
	fmt.Fprintf(w, "%d row(s) in set\n", len(cleanRows))
}

func clean(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\\n")
	s = strings.ReplaceAll(s, "\n", "\\n")
	return strings.ReplaceAll(s, "\t", "\\t")
}

func displayWidth(s string) int {
	width := 0
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if isWide(r) {
			width += 2
		} else {
			width++
		}
	}
	return width
}

func isWide(r rune) bool {
	return (r >= 0x1100 && r <= 0x115f) ||
		(r >= 0x2e80 && r <= 0xa4cf) ||
		(r >= 0xac00 && r <= 0xd7a3) ||
		(r >= 0xf900 && r <= 0xfaff) ||
		(r >= 0xfe10 && r <= 0xfe6f) ||
		(r >= 0xff00 && r <= 0xff60) ||
		(r >= 0x1f300 && r <= 0x1faff)
}
