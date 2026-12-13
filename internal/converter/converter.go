package converter

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

type SourcePolicy struct {
	FullName     string
	FieldName    string
	FieldType    string
	RangeType    string
	RangeNums    int
	RangeNumsSet bool
	BeforeOffset int
	BeforeSet    bool
	AfterOffset  int
	AfterSet     bool
	AttachMode   string
	Strategies   int
}

type Options struct {
	ManageMode       string
	Timezone         string
	WeekStart        string
	OfflineGraceDays int
	ArchiveSuffix    string
}

func ParseFile(path string) ([]SourcePolicy, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var policies []SourcePolicy
	current := SourcePolicy{}
	inStrategies := false
	seen := map[string]bool{}
	flush := func(line int) error {
		if current.FullName == "" && current.Strategies == 0 {
			return nil
		}
		if current.IsPartitioned() && !current.RangeNumsSet {
			current.RangeNums = 1
		}
		if err := validateSource(current); err != nil {
			return fmt.Errorf("第%d行附近的策略无效: %w", line, err)
		}
		if seen[current.FullName] {
			return fmt.Errorf("第%d行附近重复配置表%s", line, current.FullName)
		}
		seen[current.FullName] = true
		policies = append(policies, current)
		current = SourcePolicy{}
		inStrategies = false
		return nil
	}

	s := bufio.NewScanner(f)
	lineNo := 0
	for s.Scan() {
		lineNo++
		line := strings.TrimSpace(stripComment(s.Text()))
		if line == "" || line == "..." {
			continue
		}
		if line == "---" {
			if err := flush(lineNo); err != nil {
				return nil, err
			}
			continue
		}
		isListItem := strings.HasPrefix(line, "-")
		if isListItem {
			if !inStrategies {
				return nil, fmt.Errorf("第%d行出现不支持的YAML列表", lineNo)
			}
			current.Strategies++
			line = strings.TrimSpace(strings.TrimPrefix(line, "-"))
			if line == "" {
				continue
			}
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			return nil, fmt.Errorf("第%d行缺少冒号", lineNo)
		}
		key = strings.TrimSpace(key)
		value = unquote(strings.TrimSpace(value))
		if key == "strategies" {
			inStrategies = true
			continue
		}
		if !inStrategies {
			if key == "fullName" {
				current.FullName = value
			}
			continue
		}
		var parseErr error
		switch key {
		case "fieldName":
			current.FieldName = value
		case "fieldType":
			current.FieldType = strings.ToUpper(value)
		case "rangeType":
			current.RangeType = strings.ToUpper(value)
		case "rangeNums":
			current.RangeNums, parseErr = strconv.Atoi(value)
			current.RangeNumsSet = parseErr == nil
		case "beforeOffset":
			current.BeforeOffset, parseErr = strconv.Atoi(value)
			current.BeforeSet = parseErr == nil
		case "afterOffset":
			current.AfterOffset, parseErr = strconv.Atoi(value)
			current.AfterSet = parseErr == nil
		case "attachMode":
			current.AttachMode = strings.ToLower(value)
		}
		if parseErr != nil {
			return nil, fmt.Errorf("第%d行%s必须是整数", lineNo, key)
		}
	}
	if err := s.Err(); err != nil {
		return nil, err
	}
	if err := flush(lineNo + 1); err != nil {
		return nil, err
	}
	if len(policies) == 0 {
		return nil, fmt.Errorf("输入文件中没有识别到策略")
	}
	return policies, nil
}

func Render(source SourcePolicy, opts Options) (string, error) {
	if err := validateSource(source); err != nil {
		return "", err
	}
	schema, table, err := splitFullName(source.FullName)
	if err != nil {
		return "", err
	}
	if !source.IsPartitioned() {
		var b strings.Builder
		fmt.Fprintf(&b, "apiVersion: partition-manager/v1\n")
		fmt.Fprintf(&b, "kind: PartitionLifecyclePolicy\n\n")
		fmt.Fprintf(&b, "metadata:\n  name: %s\n\n", quote(source.FullName))
		fmt.Fprintf(&b, "spec:\n  enabled: true\n\n")
		fmt.Fprintf(&b, "  table:\n    schema: %s\n    name: %s\n\n", quote(schema), quote(table))
		fmt.Fprintf(&b, "  partition:\n    type: NONE\n")
		return b.String(), nil
	}
	mode, err := targetManageMode(source.AttachMode, opts.ManageMode)
	if err != nil {
		return "", fmt.Errorf("%s: %w", source.FullName, err)
	}
	timezone := opts.Timezone
	if timezone == "" {
		timezone = "Asia/Shanghai"
	}
	weekStart := strings.ToUpper(opts.WeekStart)
	if weekStart == "" {
		weekStart = "MONDAY"
	}
	if weekStart != "SATURDAY" && weekStart != "MONDAY" {
		return "", fmt.Errorf("week-start仅支持SATURDAY或MONDAY")
	}
	if opts.OfflineGraceDays < 0 {
		return "", fmt.Errorf("offline-grace-days不能为负数")
	}
	archiveSuffix := opts.ArchiveSuffix
	if archiveSuffix == "" {
		archiveSuffix = "_archive"
	}
	archiveSchema := schema + archiveSuffix
	targetUnit, targetCount := targetInterval(source)

	var b strings.Builder
	fmt.Fprintf(&b, "apiVersion: partition-manager/v1\n")
	fmt.Fprintf(&b, "kind: PartitionLifecyclePolicy\n\n")
	fmt.Fprintf(&b, "metadata:\n  name: %s\n\n", quote(source.FullName))
	fmt.Fprintf(&b, "spec:\n  enabled: true\n\n")
	fmt.Fprintf(&b, "  table:\n    schema: %s\n    name: %s\n\n", quote(schema), quote(table))
	fmt.Fprintf(&b, "  partition:\n    type: RANGE_COLUMNS\n    column: %s\n    columnType: %s\n    timezone: %s\n", quote(source.FieldName), source.FieldType, quote(timezone))
	fmt.Fprintf(&b, "    interval:\n      unit: %s\n      count: %d\n", targetUnit, targetCount)
	if targetUnit == "WEEK" {
		fmt.Fprintf(&b, "      weekStart: %s\n", weekStart)
	}
	fmt.Fprintf(&b, "\n  lifecycle:\n    manageMode: %s\n    retainPartitions: %d\n    precreatePartitions: %d\n    offlineGraceDays: %d\n", mode, source.BeforeOffset, source.AfterOffset, opts.OfflineGraceDays)
	fmt.Fprintf(&b, "    pminDataAction: BLOCK_AND_ALERT\n    pmaxDataAction: BLOCK_AND_ALERT\n    deleteApprovalRequired: false\n")
	fmt.Fprintf(&b, "\n  archive:\n    schema: %s\n    tablePattern: %s\n", quote(archiveSchema), quote("${table}__${partition}"))
	return b.String(), nil
}

// targetInterval is the single source of truth for the TiDB interval emitted
// to both the policy YAML and the Excel mapping report.
func targetInterval(source SourcePolicy) (string, int) {
	return source.RangeType, source.RangeNums
}

// targetManageMode maps the SDB lifecycle operation to the TiDB manager mode.
// The command-line default is used only when attachMode is absent.
func targetManageMode(attachMode, defaultMode string) (string, error) {
	sourceMode := strings.ToLower(strings.TrimSpace(attachMode))
	switch sourceMode {
	case "normal":
		return "normal", nil
	case "attach":
		return "append", nil
	case "detach":
		return "remove", nil
	case "":
		mode := strings.ToLower(strings.TrimSpace(defaultMode))
		if mode == "" {
			mode = "normal"
		}
		if mode == "normal" || mode == "append" || mode == "remove" {
			return mode, nil
		}
		return "", fmt.Errorf("默认manage-mode仅支持normal、append或remove，当前为%s", defaultMode)
	default:
		return "", fmt.Errorf("attachMode仅支持normal、attach或detach，当前为%s", attachMode)
	}
}

func WriteAll(policies []SourcePolicy, outputDir string, opts Options, overwrite bool) ([]string, error) {
	if outputDir == "" {
		return nil, fmt.Errorf("输出目录不能为空")
	}
	if err := os.MkdirAll(outputDir, 0755); err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(policies))
	for _, source := range policies {
		raw, err := Render(source, opts)
		if err != nil {
			return nil, fmt.Errorf("转换%s失败: %w", source.FullName, err)
		}
		path := filepath.Join(outputDir, source.FullName+".yaml")
		flags := os.O_WRONLY | os.O_CREATE
		if overwrite {
			flags |= os.O_TRUNC
		} else {
			flags |= os.O_EXCL
		}
		f, err := os.OpenFile(path, flags, 0644)
		if err != nil {
			if os.IsExist(err) {
				return nil, fmt.Errorf("输出文件已存在: %s；如需覆盖请增加--overwrite", path)
			}
			return nil, err
		}
		_, writeErr := f.WriteString(raw)
		closeErr := f.Close()
		if writeErr != nil {
			return nil, writeErr
		}
		if closeErr != nil {
			return nil, closeErr
		}
		paths = append(paths, path)
	}
	return paths, nil
}

func validateSource(p SourcePolicy) error {
	if _, _, err := splitFullName(p.FullName); err != nil {
		return err
	}
	if !p.IsPartitioned() {
		if p.Strategies > 1 {
			return fmt.Errorf("%s要求最多一个strategies元素，当前为%d个", p.FullName, p.Strategies)
		}
		return nil
	}
	if p.Strategies != 1 {
		return fmt.Errorf("%s要求且仅支持一个strategies元素，当前为%d个", p.FullName, p.Strategies)
	}
	if p.FieldName == "" || p.FieldType == "" || p.RangeType == "" {
		return fmt.Errorf("%s缺少fieldName、fieldType或rangeType", p.FullName)
	}
	allowedTypes := map[string]bool{"DATE": true, "DATETIME": true, "DATETIME(6)": true, "TIMESTAMP": true}
	if !allowedTypes[p.FieldType] {
		return fmt.Errorf("%s的fieldType=%s不受目标工具支持", p.FullName, p.FieldType)
	}
	allowedUnits := map[string]bool{"DAY": true, "WEEK": true, "MONTH": true, "QUARTER": true, "YEAR": true}
	if !allowedUnits[p.RangeType] {
		return fmt.Errorf("%s的rangeType=%s不受目标工具支持", p.FullName, p.RangeType)
	}
	if p.RangeNums < 1 {
		return fmt.Errorf("%s的rangeNums必须为正数，当前为%d", p.FullName, p.RangeNums)
	}
	if p.BeforeOffset < 1 {
		return fmt.Errorf("%s的beforeOffset必须为正数，当前为%d", p.FullName, p.BeforeOffset)
	}
	if p.AfterOffset < 0 {
		return fmt.Errorf("%s的afterOffset不能为负数，当前为%d", p.FullName, p.AfterOffset)
	}
	return nil
}

// IsPartitioned reports whether the three fields required to define a date
// partition strategy are all present and the partition field is a supported
// date/time type. Missing fields and non-date types such as INT and STRING are
// intentionally treated as non-partitioned tables.
func (p SourcePolicy) IsPartitioned() bool {
	return p.FieldName != "" && p.FieldType != "" && p.RangeType != "" && supportedPartitionFieldType(p.FieldType)
}

func supportedPartitionFieldType(fieldType string) bool {
	switch strings.ToUpper(strings.TrimSpace(fieldType)) {
	case "DATE", "DATETIME", "DATETIME(6)", "TIMESTAMP":
		return true
	default:
		return false
	}
}

func splitFullName(fullName string) (string, string, error) {
	schema, table, ok := strings.Cut(strings.TrimSpace(fullName), ".")
	if !ok || schema == "" || table == "" || strings.Contains(table, ".") {
		return "", "", fmt.Errorf("fullName必须是schema.table格式，当前为%q", fullName)
	}
	validIdentifier := regexp.MustCompile(`^[A-Za-z0-9_$]+$`)
	if !validIdentifier.MatchString(schema) || !validIdentifier.MatchString(table) {
		return "", "", fmt.Errorf("fullName只能包含字母、数字、下划线和$，当前为%q", fullName)
	}
	return schema, table, nil
}

func stripComment(s string) string {
	var quoteRune rune
	for i, r := range s {
		if quoteRune == 0 && (r == '\'' || r == '"') {
			quoteRune = r
			continue
		}
		if quoteRune == r {
			quoteRune = 0
			continue
		}
		if quoteRune == 0 && r == '#' {
			return s[:i]
		}
	}
	return s
}

func unquote(s string) string {
	if len(s) >= 2 && ((s[0] == '\'' && s[len(s)-1] == '\'') || (s[0] == '"' && s[len(s)-1] == '"')) {
		return s[1 : len(s)-1]
	}
	return s
}

func quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}
