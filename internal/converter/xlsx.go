package converter

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

var mappingHeaders = []string{
	"库名",
	"表名",
	"全名",
	"SDB分区字段",
	"SDB分区字段类型",
	"SDB分区单位",
	"SDB分区单位个数",
	"SDB保留分区数",
	"SDB预建分区数",
	"SDB管理模式",
	"TiDB分区字段",
	"TiDB分区字段类型",
	"TiDB分区单位",
	"TiDB分区单位个数",
	"TiDB保留分区数",
	"TiDB预建分区数",
	"TiDB管理模式",
}

type mappingRow struct {
	Schema         string
	Table          string
	FullName       string
	SDBField       string
	SDBFieldType   string
	SDBUnit        string
	SDBCount       *int
	SDBRetain      *int
	SDBPrecreate   *int
	SDBManageMode  string
	TiDBField      string
	TiDBFieldType  string
	TiDBUnit       string
	TiDBCount      *int
	TiDBRetain     *int
	TiDBPrecreate  *int
	TiDBManageMode string
}

// WriteMappingXLSX creates or updates the mapping report. Without overwrite,
// rows in an existing report are preserved and records are upserted by full
// table name. With overwrite, the report is rebuilt from the current input.
func WriteMappingXLSX(policies []SourcePolicy, opts Options, path string, overwrite bool) error {
	if strings.ToLower(filepath.Ext(path)) != ".xlsx" {
		return fmt.Errorf("Excel输出文件必须使用.xlsx扩展名: %s", path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}

	var rows []mappingRow
	var err error
	if !overwrite {
		if _, err := os.Stat(path); err == nil {
			rows, err = readMappingXLSX(path)
			if err != nil {
				return fmt.Errorf("读取已有Excel失败: %w；如需重新生成请增加--overwrite", err)
			}
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	rows, err = upsertMappingRows(rows, policies, opts)
	if err != nil {
		return err
	}

	tmp, err := os.CreateTemp(filepath.Dir(path), ".partition-policy-mapping-*.xlsx")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	keep := false
	defer func() {
		_ = tmp.Close()
		if !keep {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := writeMappingWorkbook(tmp, rows); err != nil {
		return err
	}
	if err := tmp.Chmod(0644); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	keep = true
	return nil
}

func upsertMappingRows(existing []mappingRow, policies []SourcePolicy, opts Options) ([]mappingRow, error) {
	positions := make(map[string]int, len(existing)+len(policies))
	for i, row := range existing {
		positions[row.FullName] = i
	}
	for _, source := range policies {
		row, err := mappingRowFromPolicy(source, opts)
		if err != nil {
			return nil, err
		}
		if i, ok := positions[row.FullName]; ok {
			existing[i] = row
			continue
		}
		positions[row.FullName] = len(existing)
		existing = append(existing, row)
	}
	return existing, nil
}

func mappingRowFromPolicy(source SourcePolicy, opts Options) (mappingRow, error) {
	schema, table, _ := splitFullName(source.FullName)
	row := mappingRow{
		Schema: schema, Table: table, FullName: source.FullName,
		SDBField: source.FieldName, SDBFieldType: source.FieldType,
		SDBManageMode: strings.ToLower(strings.TrimSpace(source.AttachMode)),
	}
	if source.BeforeSet || source.BeforeOffset != 0 {
		value := source.BeforeOffset
		row.SDBRetain = &value
	}
	if source.AfterSet || source.AfterOffset != 0 {
		value := source.AfterOffset
		row.SDBPrecreate = &value
	}
	if !source.IsPartitioned() {
		row.SDBUnit = "不分区"
		return row, nil
	}
	targetUnit, targetCount := targetInterval(source)
	targetMode, err := targetManageMode(source.AttachMode, opts.ManageMode)
	if err != nil {
		return mappingRow{}, fmt.Errorf("生成%s的Excel映射失败: %w", source.FullName, err)
	}
	sdbCount := source.RangeNums
	row.SDBUnit = source.RangeType
	row.SDBCount = &sdbCount
	row.TiDBField = source.FieldName
	row.TiDBFieldType = source.FieldType
	row.TiDBUnit = targetUnit
	row.TiDBCount = &targetCount
	targetRetain := source.BeforeOffset
	targetPrecreate := source.AfterOffset
	row.TiDBRetain = &targetRetain
	row.TiDBPrecreate = &targetPrecreate
	row.TiDBManageMode = targetMode
	return row, nil
}

func writeMappingWorkbook(w io.Writer, rows []mappingRow) error {
	zw := zip.NewWriter(w)
	files := []struct {
		name string
		body string
	}{
		{"[Content_Types].xml", contentTypesXML},
		{"_rels/.rels", rootRelationshipsXML},
		{"docProps/app.xml", appPropertiesXML},
		{"docProps/core.xml", corePropertiesXML},
		{"xl/workbook.xml", workbookXML},
		{"xl/_rels/workbook.xml.rels", workbookRelationshipsXML},
		{"xl/styles.xml", stylesXML},
		{"xl/worksheets/sheet1.xml", worksheetXML(rows)},
	}
	for _, item := range files {
		entry, err := zw.Create(item.name)
		if err != nil {
			_ = zw.Close()
			return err
		}
		if _, err := entry.Write([]byte(item.body)); err != nil {
			_ = zw.Close()
			return err
		}
	}
	return zw.Close()
}

func worksheetXML(rows []mappingRow) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	b.WriteString(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">`)
	b.WriteString(`<sheetViews><sheetView workbookViewId="0" showGridLines="0"><pane xSplit="3" ySplit="1" topLeftCell="D2" activePane="bottomRight" state="frozen"/></sheetView></sheetViews>`)
	widths := []int{16, 30, 46, 22, 22, 18, 22, 18, 18, 18, 22, 22, 18, 22, 18, 18, 18}
	b.WriteString(`<cols>`)
	for i, width := range widths {
		b.WriteString(fmt.Sprintf(`<col min="%d" max="%d" width="%d" customWidth="1"/>`, i+1, i+1, width))
	}
	b.WriteString(`</cols>`)
	b.WriteString(`<sheetData>`)
	b.WriteString(`<row r="1" ht="24" customHeight="1">`)
	for i, header := range mappingHeaders {
		b.WriteString(inlineCell(cellRef(i+1, 1), header, 1))
	}
	b.WriteString(`</row>`)
	for i, item := range rows {
		row := i + 2
		b.WriteString(fmt.Sprintf(`<row r="%d" ht="20" customHeight="1">`, row))
		b.WriteString(inlineCell(cellRef(1, row), item.Schema, 2))
		b.WriteString(inlineCell(cellRef(2, row), item.Table, 2))
		b.WriteString(inlineCell(cellRef(3, row), item.FullName, 2))
		b.WriteString(inlineCell(cellRef(4, row), item.SDBField, 2))
		b.WriteString(inlineCell(cellRef(5, row), item.SDBFieldType, 2))
		b.WriteString(inlineCell(cellRef(6, row), item.SDBUnit, 2))
		b.WriteString(optionalNumberCell(cellRef(7, row), item.SDBCount, 3))
		b.WriteString(optionalNumberCell(cellRef(8, row), item.SDBRetain, 3))
		b.WriteString(optionalNumberCell(cellRef(9, row), item.SDBPrecreate, 3))
		b.WriteString(inlineCell(cellRef(10, row), item.SDBManageMode, 2))
		b.WriteString(inlineCell(cellRef(11, row), item.TiDBField, 2))
		b.WriteString(inlineCell(cellRef(12, row), item.TiDBFieldType, 2))
		b.WriteString(inlineCell(cellRef(13, row), item.TiDBUnit, 2))
		b.WriteString(optionalNumberCell(cellRef(14, row), item.TiDBCount, 3))
		b.WriteString(optionalNumberCell(cellRef(15, row), item.TiDBRetain, 3))
		b.WriteString(optionalNumberCell(cellRef(16, row), item.TiDBPrecreate, 3))
		b.WriteString(inlineCell(cellRef(17, row), item.TiDBManageMode, 2))
		b.WriteString(`</row>`)
	}
	b.WriteString(`</sheetData>`)
	b.WriteString(fmt.Sprintf(`<autoFilter ref="A1:Q%d"/>`, len(rows)+1))
	b.WriteString(`<pageMargins left="0.5" right="0.5" top="0.6" bottom="0.6" header="0.3" footer="0.3"/>`)
	b.WriteString(`</worksheet>`)
	return b.String()
}

func readMappingXLSX(path string) ([]mappingRow, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	var sheetFile *zip.File
	for _, f := range zr.File {
		if f.Name == "xl/worksheets/sheet1.xml" {
			sheetFile = f
			break
		}
	}
	if sheetFile == nil {
		return nil, fmt.Errorf("缺少工作表XML")
	}
	r, err := sheetFile.Open()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var doc worksheetDocument
	if err := xml.NewDecoder(r).Decode(&doc); err != nil {
		return nil, err
	}
	if len(doc.Rows) == 0 {
		return nil, fmt.Errorf("工作表为空")
	}
	header := rowValues(doc.Rows[0].Cells)
	positions := make(map[string]int, len(header))
	for i, name := range header {
		if name != "" {
			positions[name] = i
		}
	}
	for _, required := range []string{"库名", "表名", "全名", "SDB分区单位", "SDB分区单位个数", "TiDB分区单位", "TiDB分区单位个数"} {
		if _, ok := positions[required]; !ok {
			return nil, fmt.Errorf("缺少必需表头%s", required)
		}
	}
	rows := make([]mappingRow, 0, len(doc.Rows)-1)
	for _, raw := range doc.Rows[1:] {
		values := rowValues(raw.Cells)
		row := mappingRow{
			Schema:         valueByHeader(values, positions, "库名"),
			Table:          valueByHeader(values, positions, "表名"),
			FullName:       valueByHeader(values, positions, "全名"),
			SDBField:       valueByHeader(values, positions, "SDB分区字段"),
			SDBFieldType:   valueByHeader(values, positions, "SDB分区字段类型"),
			SDBUnit:        valueByHeader(values, positions, "SDB分区单位"),
			SDBManageMode:  valueByHeader(values, positions, "SDB管理模式"),
			TiDBField:      valueByHeader(values, positions, "TiDB分区字段"),
			TiDBFieldType:  valueByHeader(values, positions, "TiDB分区字段类型"),
			TiDBUnit:       valueByHeader(values, positions, "TiDB分区单位"),
			TiDBManageMode: valueByHeader(values, positions, "TiDB管理模式"),
		}
		row.SDBCount, err = parseOptionalInt(valueByHeader(values, positions, "SDB分区单位个数"))
		if err != nil {
			return nil, fmt.Errorf("表%s的SDB分区单位个数无效: %w", row.FullName, err)
		}
		row.SDBRetain, err = parseOptionalInt(valueByHeader(values, positions, "SDB保留分区数"))
		if err != nil {
			return nil, fmt.Errorf("表%s的SDB保留分区数无效: %w", row.FullName, err)
		}
		row.SDBPrecreate, err = parseOptionalInt(valueByHeader(values, positions, "SDB预建分区数"))
		if err != nil {
			return nil, fmt.Errorf("表%s的SDB预建分区数无效: %w", row.FullName, err)
		}
		row.TiDBCount, err = parseOptionalInt(valueByHeader(values, positions, "TiDB分区单位个数"))
		if err != nil {
			return nil, fmt.Errorf("表%s的TiDB分区单位个数无效: %w", row.FullName, err)
		}
		row.TiDBRetain, err = parseOptionalInt(valueByHeader(values, positions, "TiDB保留分区数"))
		if err != nil {
			return nil, fmt.Errorf("表%s的TiDB保留分区数无效: %w", row.FullName, err)
		}
		row.TiDBPrecreate, err = parseOptionalInt(valueByHeader(values, positions, "TiDB预建分区数"))
		if err != nil {
			return nil, fmt.Errorf("表%s的TiDB预建分区数无效: %w", row.FullName, err)
		}
		if row.FullName != "" {
			rows = append(rows, row)
		}
	}
	return rows, nil
}

func valueByHeader(values []string, positions map[string]int, header string) string {
	position, ok := positions[header]
	if !ok || position < 0 || position >= len(values) {
		return ""
	}
	return values[position]
}

type worksheetDocument struct {
	Rows []worksheetRow `xml:"sheetData>row"`
}

type worksheetRow struct {
	Cells []worksheetCell `xml:"c"`
}

type worksheetCell struct {
	Ref   string `xml:"r,attr"`
	Text  string `xml:"is>t"`
	Value string `xml:"v"`
}

func rowValues(cells []worksheetCell) []string {
	values := make([]string, len(mappingHeaders))
	for _, cell := range cells {
		column := columnNumber(cell.Ref)
		if column >= 1 && column <= len(values) {
			if cell.Text != "" {
				values[column-1] = cell.Text
			} else {
				values[column-1] = cell.Value
			}
		}
	}
	return values
}

func columnNumber(ref string) int {
	n := 0
	for _, r := range ref {
		if r < 'A' || r > 'Z' {
			break
		}
		n = n*26 + int(r-'A'+1)
	}
	return n
}

func parseOptionalInt(value string) (*int, error) {
	if value == "" {
		return nil, nil
	}
	n, err := strconv.Atoi(value)
	if err != nil {
		return nil, err
	}
	return &n, nil
}

func inlineCell(ref, value string, style int) string {
	return fmt.Sprintf(`<c r="%s" s="%d" t="inlineStr"><is><t>%s</t></is></c>`, ref, style, xmlEscape(value))
}

func optionalNumberCell(ref string, value *int, style int) string {
	if value == nil {
		return fmt.Sprintf(`<c r="%s" s="%d"/>`, ref, style)
	}
	return fmt.Sprintf(`<c r="%s" s="%d"><v>%d</v></c>`, ref, style, *value)
}

func cellRef(column, row int) string {
	name := ""
	for column > 0 {
		column--
		name = string(rune('A'+column%26)) + name
		column /= 26
	}
	return fmt.Sprintf("%s%d", name, row)
}

func xmlEscape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

const contentTypesXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>
  <Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>
  <Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>
  <Override PartName="/docProps/core.xml" ContentType="application/vnd.openxmlformats-package.core-properties+xml"/>
  <Override PartName="/docProps/app.xml" ContentType="application/vnd.openxmlformats-officedocument.extended-properties+xml"/>
</Types>`

const rootRelationshipsXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>
  <Relationship Id="rId2" Type="http://schemas.openxmlformats.org/package/2006/relationships/metadata/core-properties" Target="docProps/core.xml"/>
  <Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/extended-properties" Target="docProps/app.xml"/>
</Relationships>`

const workbookXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <bookViews><workbookView/></bookViews>
  <sheets><sheet name="分区策略映射" sheetId="1" r:id="rId1"/></sheets>
</workbook>`

const workbookRelationshipsXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>
  <Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>
</Relationships>`

const stylesXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
  <fonts count="2">
    <font><sz val="10"/><name val="Arial"/><family val="2"/></font>
    <font><b/><color rgb="FFFFFFFF"/><sz val="10"/><name val="Arial"/><family val="2"/></font>
  </fonts>
  <fills count="3">
    <fill><patternFill patternType="none"/></fill>
    <fill><patternFill patternType="gray125"/></fill>
    <fill><patternFill patternType="solid"><fgColor rgb="FF1F4E78"/><bgColor indexed="64"/></patternFill></fill>
  </fills>
  <borders count="2">
    <border><left/><right/><top/><bottom/><diagonal/></border>
    <border><left/><right/><top/><bottom style="thin"><color rgb="FFD9E2F3"/></bottom><diagonal/></border>
  </borders>
  <cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs>
  <cellXfs count="4">
    <xf numFmtId="0" fontId="0" fillId="0" borderId="0" xfId="0"/>
    <xf numFmtId="0" fontId="1" fillId="2" borderId="0" xfId="0" applyFont="1" applyFill="1" applyAlignment="1"><alignment horizontal="center" vertical="center"/></xf>
    <xf numFmtId="0" fontId="0" fillId="0" borderId="1" xfId="0" applyBorder="1" applyAlignment="1"><alignment horizontal="left" vertical="center"/></xf>
    <xf numFmtId="1" fontId="0" fillId="0" borderId="1" xfId="0" applyNumberFormat="1" applyBorder="1" applyAlignment="1"><alignment horizontal="right" vertical="center"/></xf>
  </cellXfs>
  <cellStyles count="1"><cellStyle name="Normal" xfId="0" builtinId="0"/></cellStyles>
</styleSheet>`

const corePropertiesXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties" xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:dcterms="http://purl.org/dc/terms/" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
  <dc:creator>TiDB Partition Manager</dc:creator>
  <dc:title>SDB与TiDB分区策略映射</dc:title>
</cp:coreProperties>`

const appPropertiesXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Properties xmlns="http://schemas.openxmlformats.org/officeDocument/2006/extended-properties" xmlns:vt="http://schemas.openxmlformats.org/officeDocument/2006/docPropsVTypes">
  <Application>sdb-policy-converter</Application>
</Properties>`
