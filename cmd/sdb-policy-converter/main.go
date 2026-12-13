package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"tidb-partition-manager/internal/converter"
)

const version = "0.5.0"

func main() {
	input := flag.String("input", "", "SDB多表策略YAML文件")
	outputDir := flag.String("output-dir", "", "TiDB策略输出目录")
	manageMode := flag.String("manage-mode", "normal", "源策略未配置attachMode时使用的默认值：normal、append或remove")
	timezone := flag.String("timezone", "Asia/Shanghai", "目标策略时区")
	weekStart := flag.String("week-start", "MONDAY", "WEEK的周首日：MONDAY或SATURDAY（默认MONDAY）")
	offlineGraceDays := flag.Int("offline-grace-days", 1, "归档表下线宽限天数")
	archiveSuffix := flag.String("archive-suffix", "_archive", "归档库名后缀")
	overwrite := flag.Bool("overwrite", false, "覆盖已有输出文件")
	excelOutput := flag.String("excel-output", "", "Excel汇总文件；默认输出目录/partition-policy-mapping.xlsx")
	showVersion := flag.Bool("version", false, "显示版本")
	flag.Parse()
	if *showVersion {
		fmt.Printf("sdb-policy-converter %s\n", version)
		return
	}
	if *input == "" || *outputDir == "" {
		fmt.Fprintln(os.Stderr, "[ERROR] 用法: sdb-policy-converter --input sdb.yaml --output-dir ./policies [选项]")
		os.Exit(2)
	}
	policies, err := converter.ParseFile(*input)
	if err != nil {
		fatal(err)
	}
	opts := converter.Options{
		ManageMode:       *manageMode,
		Timezone:         *timezone,
		WeekStart:        *weekStart,
		OfflineGraceDays: *offlineGraceDays,
		ArchiveSuffix:    *archiveSuffix,
	}
	paths, err := converter.WriteAll(policies, *outputDir, opts, *overwrite)
	if err != nil {
		fatal(err)
	}
	excelPath := *excelOutput
	if excelPath == "" {
		excelPath = filepath.Join(*outputDir, "partition-policy-mapping.xlsx")
	}
	if err := converter.WriteMappingXLSX(policies, opts, excelPath, *overwrite); err != nil {
		fatal(err)
	}
	for index, item := range policies {
		if !item.IsPartitioned() {
			fmt.Printf("[%d/%d][非分区] %s -> %s\n", index+1, len(paths), item.FullName, paths[index])
			continue
		}
		fmt.Printf("[%d/%d] %s -> %s\n", index+1, len(paths), item.FullName, paths[index])
	}
	fmt.Printf("[Excel] %s\n", excelPath)
	fmt.Printf("转换完成: 输入表=%d 策略YAML=%d Excel文件=1\n", len(policies), len(paths))
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "[ERROR] %v\n", err)
	os.Exit(1)
}
