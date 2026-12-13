package policy

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
)

type Policy struct {
	Name                   string
	Enabled                bool
	ManageMode             string
	Schema                 string
	Table                  string
	PartitionType          string
	Column                 string
	ColumnType             string
	Timezone               string
	Unit                   string
	IntervalCount          int
	WeekStart              string
	RetainPartitions       int
	PrecreatePartitions    int
	OfflineGraceDays       int
	StartDate              string
	ArchiveSchema          string
	ArchiveTablePattern    string
	PMinDataAction         string
	PMaxDataAction         string
	DeleteApprovalRequired bool
	Raw                    string
	// RuleVersions is loaded from metadata and is not part of the YAML format.
	// It allows an existing table to keep historical partition granularities
	// while newer partitions follow the latest unit/count rule.
	RuleVersions []RuleVersion
}

type RuleVersion struct {
	Version       int64
	EffectiveFrom string
	Unit          string
	IntervalCount int
	WeekStart     string
}

func (p Policy) LatestRuleEffectiveFrom() string {
	latest := ""
	var version int64
	for _, item := range p.RuleVersions {
		if item.EffectiveFrom != "" && item.Version >= version {
			latest = item.EffectiveFrom
			version = item.Version
		}
	}
	return latest
}

func ParseFile(path string) (Policy, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Policy{}, err
	}
	p, err := Parse(string(b))
	if err != nil {
		return Policy{}, fmt.Errorf("%s: %w", path, err)
	}
	return p, nil
}

// Parse parses one policy document from its YAML text. The project uses a
// deliberately small YAML subset so deployments do not need an external YAML
// runtime.
func Parse(raw string) (Policy, error) {
	values, err := parseSimpleYAML(raw)
	if err != nil {
		return Policy{}, err
	}
	get := func(paths ...string) string {
		for _, p := range paths {
			if values[p] != "" {
				return values[p]
			}
		}
		return ""
	}
	toInt := func(path string, fallback int) (int, error) {
		if get(path) == "" {
			return fallback, nil
		}
		return strconv.Atoi(get(path))
	}
	interval, err := toInt("spec.partition.interval.count", 1)
	if err != nil {
		return Policy{}, fmt.Errorf("spec.partition.interval.count不是整数")
	}
	retain, err := toInt("spec.lifecycle.retainPartitions", 0)
	if err != nil {
		return Policy{}, fmt.Errorf("spec.lifecycle.retainPartitions不是整数")
	}
	precreate, err := toInt("spec.lifecycle.precreatePartitions", 0)
	if err != nil {
		return Policy{}, fmt.Errorf("spec.lifecycle.precreatePartitions不是整数")
	}
	grace, err := toInt("spec.lifecycle.offlineGraceDays", 0)
	if err != nil {
		return Policy{}, fmt.Errorf("spec.lifecycle.offlineGraceDays不是整数")
	}
	p := Policy{
		Name:                   get("metadata.name"),
		Enabled:                strings.ToLower(get("spec.enabled")) != "false",
		ManageMode:             strings.ToLower(get("spec.lifecycle.manageMode", "spec.manageMode")),
		Schema:                 get("spec.table.schema"),
		Table:                  get("spec.table.name"),
		PartitionType:          strings.ToUpper(get("spec.partition.type")),
		Column:                 get("spec.partition.column"),
		ColumnType:             strings.ToUpper(get("spec.partition.columnType")),
		Timezone:               get("spec.partition.timezone"),
		Unit:                   strings.ToUpper(get("spec.partition.interval.unit")),
		IntervalCount:          interval,
		WeekStart:              strings.ToUpper(get("spec.partition.interval.weekStart")),
		RetainPartitions:       retain,
		PrecreatePartitions:    precreate,
		OfflineGraceDays:       grace,
		StartDate:              get("spec.lifecycle.startDate"),
		ArchiveSchema:          get("spec.archive.schema"),
		ArchiveTablePattern:    get("spec.archive.tablePattern"),
		PMinDataAction:         strings.ToUpper(get("spec.lifecycle.pminDataAction")),
		PMaxDataAction:         strings.ToUpper(get("spec.lifecycle.pmaxDataAction")),
		DeleteApprovalRequired: strings.ToLower(get("spec.lifecycle.deleteApprovalRequired")) == "true",
		Raw:                    raw,
	}
	if p.Name == "" && p.Schema != "" && p.Table != "" {
		p.Name = p.Schema + "." + p.Table
	}
	if p.Timezone == "" {
		p.Timezone = "Asia/Shanghai"
	}
	if p.ManageMode == "" {
		p.ManageMode = "normal"
	}
	if p.WeekStart == "" {
		p.WeekStart = "MONDAY"
	}
	if p.ArchiveTablePattern == "" {
		p.ArchiveTablePattern = "${table}__${partition}"
	}
	if p.PMinDataAction == "" {
		p.PMinDataAction = "BLOCK_AND_ALERT"
	}
	if p.PMaxDataAction == "" {
		p.PMaxDataAction = "BLOCK_AND_ALERT"
	}
	return p, p.Validate()
}

func (p Policy) Validate() error {
	if p.Name == "" || p.Schema == "" || p.Table == "" {
		return fmt.Errorf("metadata.name、spec.table.schema/name必填")
	}
	if p.PartitionType == "NONE" {
		return nil
	}
	if p.PartitionType != "RANGE_COLUMNS" {
		return fmt.Errorf("partition.type仅支持RANGE_COLUMNS或NONE")
	}
	if p.Column == "" {
		return fmt.Errorf("partition.type=RANGE_COLUMNS时spec.partition.column必填")
	}
	allowedTypes := map[string]bool{"DATE": true, "DATETIME": true, "DATETIME(6)": true, "TIMESTAMP": true}
	if !allowedTypes[p.ColumnType] {
		return fmt.Errorf("不支持字段类型 %q", p.ColumnType)
	}
	allowedUnits := map[string]bool{"DAY": true, "WEEK": true, "MONTH": true, "QUARTER": true, "YEAR": true}
	if !allowedUnits[p.Unit] {
		return fmt.Errorf("不支持分区单位 %q", p.Unit)
	}
	if p.Unit == "WEEK" && p.WeekStart != "SATURDAY" && p.WeekStart != "MONDAY" {
		return fmt.Errorf("WEEK仅支持 weekStart=SATURDAY 或 MONDAY")
	}
	allowedModes := map[string]bool{"normal": true, "append": true, "remove": true}
	if !allowedModes[p.ManageMode] {
		return fmt.Errorf("manageMode仅支持normal、append或remove，当前值为%q", p.ManageMode)
	}
	if p.IntervalCount < 1 || p.PrecreatePartitions < 0 || p.OfflineGraceDays < 0 {
		return fmt.Errorf("分区间隔必须为正数，预建数量和宽限天数不能为负数")
	}
	if p.ManageMode != "append" && p.RetainPartitions < 1 {
		return fmt.Errorf("manageMode=%s时retainPartitions必须为正数", p.ManageMode)
	}
	if p.ManageMode != "append" && p.ArchiveSchema == "" {
		return fmt.Errorf("spec.archive.schema必填")
	}
	return nil
}

func (p Policy) MaintainsRetention() bool {
	return p.ManageMode != "append"
}

func (p Policy) MaintainsPrecreation() bool {
	return p.ManageMode != "remove"
}

func parseSimpleYAML(raw string) (map[string]string, error) {
	type level struct {
		indent int
		key    string
	}
	stack := []level{}
	out := map[string]string{}
	s := bufio.NewScanner(strings.NewReader(raw))
	for lineNo := 1; s.Scan(); lineNo++ {
		line := strings.TrimRight(s.Text(), " \t\r")
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") || strings.HasPrefix(trim, "---") {
			continue
		}
		if strings.HasPrefix(trim, "-") {
			return nil, fmt.Errorf("第%d行：一期策略YAML不支持列表", lineNo)
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if strings.Contains(line[:indent], "\t") {
			return nil, fmt.Errorf("第%d行：缩进不能使用TAB", lineNo)
		}
		key, value, ok := strings.Cut(trim, ":")
		if !ok {
			return nil, fmt.Errorf("第%d行：缺少冒号", lineNo)
		}
		for len(stack) > 0 && stack[len(stack)-1].indent >= indent {
			stack = stack[:len(stack)-1]
		}
		parts := make([]string, 0, len(stack)+1)
		for _, item := range stack {
			parts = append(parts, item.key)
		}
		parts = append(parts, strings.TrimSpace(key))
		path := strings.Join(parts, ".")
		value = strings.TrimSpace(value)
		if value == "" {
			stack = append(stack, level{indent: indent, key: strings.TrimSpace(key)})
			continue
		}
		value = strings.Trim(value, "\"'")
		out[path] = value
	}
	return out, s.Err()
}

func (p Policy) ArchiveTable(partition string) string {
	r := strings.ReplaceAll(p.ArchiveTablePattern, "${table}", p.Table)
	return strings.ReplaceAll(r, "${partition}", partition)
}
