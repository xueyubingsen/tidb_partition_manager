package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"tidb-partition-manager/internal/app"
	"tidb-partition-manager/internal/config"
	"tidb-partition-manager/internal/mysqlcli"
	"tidb-partition-manager/internal/policy"
	"tidb-partition-manager/internal/sm4crypto"
	"tidb-partition-manager/internal/tablefmt"
)

const version = "0.9.2"

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	logger := log.New(os.Stderr, "", log.LstdFlags|log.Lmicroseconds)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	defer cancel()

	command := os.Args[1]
	if command == "version" {
		fmt.Println("tidb-partition-manager", version)
		return
	}
	if command == "help" || command == "--help" || command == "-h" {
		usage()
	}
	// Crypto bootstrap commands must work before the application configuration
	// and encrypted database credentials exist.
	if command == "crypto" {
		cryptoCommand(os.Args[2:])
		return
	}
	configPath := findConfig(os.Args[2:])
	if configPath == "" {
		configPath = os.Getenv("TIDB_PM_CONFIG")
	}
	if configPath == "" {
		configPath = "./tidb-partition-manager.conf"
	}
	cfg, err := config.Load(configPath)
	fatalIf(err)
	a := app.New(cfg, logger)

	switch command {
	case "init":
		fatalIf(a.Init(ctx))
		fmt.Println("元数据库初始化完成")
	case "policy":
		policyCommand(ctx, a, os.Args[2:])
	case "precheck":
		precheckCommand(ctx, a, os.Args[2:])
	case "plan":
		planCommand(ctx, a, os.Args[2:])
	case "partition":
		partitionCommand(ctx, a, os.Args[2:])
	case "table":
		tableCommand(ctx, a, os.Args[2:])
	case "execute":
		executeCommand(ctx, a, os.Args[2:])
	default:
		fmt.Fprintf(os.Stderr, "未知命令: %s\n", command)
		usage()
	}
}

func cryptoCommand(args []string) {
	if len(args) == 0 {
		usage()
	}
	sub := args[0]
	fs := flag.NewFlagSet("crypto "+sub, flag.ExitOnError)
	keyFile := fs.String("key-file", "", "SM4密钥文件")
	force := fs.Bool("force", false, "确认覆盖已有密钥文件")
	passwordStdin := fs.Bool("password-stdin", false, "从标准输入读取密码，避免进入Shell历史")
	_ = fs.Parse(flagsFirst(args[1:], map[string]bool{"force": true, "password-stdin": true}))
	if len(fs.Args()) != 0 || *keyFile == "" {
		fatalIf(fmt.Errorf("必须指定--key-file且不能有位置参数"))
	}
	switch sub {
	case "keygen":
		if *passwordStdin {
			fatalIf(fmt.Errorf("crypto keygen不支持--password-stdin"))
		}
		fatalIf(sm4crypto.GenerateKeyFile(*keyFile, *force))
		fmt.Printf("SM4密钥文件已生成: %s\n", *keyFile)
	case "encrypt":
		if *force {
			fatalIf(fmt.Errorf("crypto encrypt不支持--force"))
		}
		if !*passwordStdin {
			fatalIf(fmt.Errorf("必须指定--password-stdin；禁止通过命令行参数传递明文密码"))
		}
		raw, err := io.ReadAll(io.LimitReader(os.Stdin, 65537))
		fatalIf(err)
		if len(raw) > 65536 {
			fatalIf(fmt.Errorf("标准输入过长"))
		}
		password := string(raw)
		password = strings.TrimSuffix(password, "\n")
		password = strings.TrimSuffix(password, "\r")
		encrypted, err := sm4crypto.EncryptString(password, *keyFile)
		fatalIf(err)
		fmt.Println(encrypted)
	default:
		fatalIf(fmt.Errorf("crypto仅支持keygen或encrypt"))
	}
}

func tableCommand(ctx context.Context, a *app.App, args []string) {
	if len(args) == 0 || args[0] != "create" {
		usage()
	}
	fs := flag.NewFlagSet("table create", flag.ExitOnError)
	configFlag(fs)
	ddlFile := fs.String("ddl-file", "", "仅包含一条无分区CREATE TABLE语句的SQL文件")
	asOf := fs.String("as-of", "", "建表基准日期YYYY-MM-DD")
	dry := fs.Bool("dry-run", false, "只校验并展示CREATE TABLE，不执行")
	_ = fs.Parse(flagsFirst(args[1:], map[string]bool{"dry-run": true}))
	if len(fs.Args()) != 1 || *ddlFile == "" || *asOf == "" {
		fatalIf(fmt.Errorf("用法: table create 库名.表名 --ddl-file FILE --as-of YYYY-MM-DD [--dry-run]"))
	}
	if _, err := time.Parse("2006-01-02", *asOf); err != nil {
		fatalIf(fmt.Errorf("--as-of必须是YYYY-MM-DD"))
	}
	summary, err := a.CreateTable(ctx, fs.Args()[0], *ddlFile, *asOf, *dry)
	fatalIf(err)
	partitionText := "否"
	if summary.Partitioned {
		partitionText = "是"
	}
	printTable([]string{"目标表", "分区表", "起始日期", "基准日期", "末端上界", "普通分区数", "首分区", "末分区"}, [][]string{{
		summary.Schema + "." + summary.Table, partitionText, summary.StartDate, summary.AsOfDate,
		summary.EndDate, strconv.Itoa(summary.PartitionCount), summary.FirstPartition, summary.LastPartition,
	}})
	fmt.Println(summary.SQL)
	if *dry {
		fmt.Println("dry_run=true")
	} else {
		fmt.Println("table_created=" + summary.Schema + "." + summary.Table)
	}
}

func policyCommand(ctx context.Context, a *app.App, args []string) {
	if len(args) == 0 {
		usage()
	}
	sub := args[0]
	fs := flag.NewFlagSet("policy "+sub, flag.ExitOnError)
	configFlag(fs)
	file := fs.String("f", "", "策略YAML")
	format := fs.String("format", "yaml", "输出格式")
	effectiveFrom := fs.String("effective-from", "", "unit/count新规则的生效分区边界YYYY-MM-DD")
	dry := fs.Bool("dry-run", false, "只校验并展示更新影响")
	_ = fs.Parse(flagsFirst(args[1:], map[string]bool{"dry-run": true}))
	pos := fs.Args()
	switch sub {
	case "create", "update", "validate":
		if *file == "" {
			fatalIf(fmt.Errorf("必须指定 -f policy.yaml"))
		}
		p, err := policy.ParseFile(*file)
		fatalIf(err)
		if sub == "validate" {
			fmt.Printf("策略校验通过: %s\n", p.Name)
			return
		}
		if sub == "create" {
			if *effectiveFrom != "" || *dry {
				fatalIf(fmt.Errorf("policy create不支持--effective-from或--dry-run"))
			}
			fatalIf(a.SavePolicy(ctx, p))
			fmt.Printf("策略已创建: %s\n", p.Name)
			return
		}
		summary, err := a.UpdatePolicy(ctx, p, *effectiveFrom, *dry)
		fatalIf(err)
		rows := make([][]string, 0, len(summary.Changes))
		for _, change := range summary.Changes {
			rows = append(rows, []string{change.Field, change.Old, change.New})
		}
		printTable([]string{"字段", "旧值", "新值"}, rows)
		fmt.Printf("policy=%s\nold_version=%d\nnew_version=%d\neffective_from=%s\ninvalidated_validated_plans=%d\ndry_run=%t\n", summary.PolicyName, summary.OldVersion, summary.NewVersion, summary.EffectiveFrom, summary.InvalidatedPlans, *dry)
	case "show":
		if len(pos) != 1 {
			fatalIf(fmt.Errorf("必须指定策略名"))
		}
		if *format != "yaml" {
			fatalIf(fmt.Errorf("一期show仅支持--format yaml"))
		}
		raw, err := a.ShowPolicy(ctx, pos[0])
		fatalIf(err)
		fmt.Println(raw)
	case "list":
		raw, err := a.ListPolicies(ctx)
		fatalIf(err)
		printTable([]string{"策略名", "库名", "表名", "启用", "管理模式", "版本", "分区单位", "间隔", "保留数", "预建数"}, mysqlcli.Rows(raw))
	case "enable", "disable":
		if len(pos) != 1 {
			fatalIf(fmt.Errorf("必须指定策略名"))
		}
		fatalIf(a.SetPolicyEnabled(ctx, pos[0], sub == "enable"))
		fmt.Println("操作完成")
	case "delete":
		if len(pos) != 1 {
			fatalIf(fmt.Errorf("必须指定策略名"))
		}
		fatalIf(a.DeletePolicy(ctx, pos[0]))
		fmt.Println("策略已删除")
	default:
		usage()
	}
}

func precheckCommand(ctx context.Context, a *app.App, args []string) {
	if len(args) == 0 || args[0] != "run" {
		usage()
	}
	fs := flag.NewFlagSet("precheck run", flag.ExitOnError)
	configFlag(fs)
	asOf := fs.String("as-of", "", "调度日期YYYY-MM-DD")
	dry := fs.Bool("dry-run", false, "只检查，不写元数据库")
	_ = fs.Parse(flagsFirst(args[1:], map[string]bool{"dry-run": true}))
	if len(fs.Args()) != 1 || *asOf == "" {
		fatalIf(fmt.Errorf("用法: precheck run cdsp.test --as-of YYYY-MM-DD"))
	}
	checks, _, err := a.Precheck(ctx, fs.Args()[0], *asOf, !*dry)
	rows := make([][]string, 0, len(checks))
	for _, c := range checks {
		status := "PASS"
		if !c.OK {
			status = "FAIL"
		}
		rows = append(rows, []string{status, c.Name, c.Message})
	}
	printTable([]string{"状态", "检查项", "检查结果"}, rows)
	fatalIf(err)
}

func planCommand(ctx context.Context, a *app.App, args []string) {
	if len(args) == 0 {
		usage()
	}
	sub := args[0]
	fs := flag.NewFlagSet("plan "+sub, flag.ExitOnError)
	configFlag(fs)
	asOf := fs.String("as-of", "", "调度日期YYYY-MM-DD")
	dry := fs.Bool("dry-run", false, "只展示计划")
	force := fs.Bool("force", false, "强制删除含部分失败计划或活动归档引用的计划记录")
	id := fs.Int64("plan-id", 0, "计划ID")
	_ = fs.Parse(flagsFirst(args[1:], map[string]bool{"dry-run": true, "force": true}))
	switch sub {
	case "create":
		if len(fs.Args()) != 1 || *asOf == "" {
			fatalIf(fmt.Errorf("用法: plan create cdsp.test --as-of YYYY-MM-DD"))
		}
		planID, actions, err := a.Plan(ctx, fs.Args()[0], *asOf, *dry)
		fatalIf(err)
		rows := make([][]string, 0, len(actions))
		planIDText := strconv.FormatInt(planID, 10)
		if *dry {
			planIDText = "DRY-RUN"
		}
		for _, x := range actions {
			rows = append(rows, []string{planIDText, strconv.Itoa(x.Seq), x.Type, x.Partition, x.Lower, x.Upper, x.SQL})
		}
		printTable([]string{"计划ID", "动作序号", "动作", "分区", "下界", "上界", "DDL"}, rows)
		if !*dry {
			fmt.Printf("plan_id=%d\n", planID)
		}
	case "list":
		if len(fs.Args()) != 1 {
			fatalIf(fmt.Errorf("用法: plan list 库名.表名"))
		}
		raw, err := a.ListPlans(ctx, fs.Args()[0])
		fatalIf(err)
		printTable([]string{"计划ID", "库名", "表名", "计划类型", "调度日期", "策略版本", "计划状态", "动作数", "成功数", "失败数", "创建时间", "开始时间", "结束时间", "错误信息"}, mysqlcli.Rows(raw))
	case "delete":
		if len(fs.Args()) != 1 {
			fatalIf(fmt.Errorf("用法: plan delete 库名.表名 [--force]"))
		}
		plans, actions, err := a.DeletePlans(ctx, fs.Args()[0], *force)
		fatalIf(err)
		printTable([]string{"表名", "删除计划数", "删除动作数"}, [][]string{{fs.Args()[0], strconv.Itoa(plans), strconv.Itoa(actions)}})
	case "show":
		if *id == 0 {
			fatalIf(fmt.Errorf("必须指定--plan-id"))
		}
		raw, err := a.ShowPlan(ctx, *id)
		fatalIf(err)
		printTable([]string{"计划ID", "库名", "表名", "计划类型", "调度日期", "计划状态", "序号", "动作", "分区", "下界", "上界", "DDL", "动作状态"}, mysqlcli.Rows(raw))
	case "cancel":
		if *id == 0 {
			fatalIf(fmt.Errorf("必须指定--plan-id"))
		}
		fatalIf(a.CancelPlan(ctx, *id))
		fmt.Println("计划已取消")
	default:
		usage()
	}
}

func partitionCommand(ctx context.Context, a *app.App, args []string) {
	if len(args) == 0 || args[0] != "init" {
		usage()
	}
	fs := flag.NewFlagSet("partition init", flag.ExitOnError)
	configFlag(fs)
	startDate := fs.String("start-date", "", "起始分区日期YYYY-MM-DD")
	asOf := fs.String("as-of", "", "初始化基准日期YYYY-MM-DD")
	dry := fs.Bool("dry-run", false, "只展示初始化计划")
	_ = fs.Parse(flagsFirst(args[1:], map[string]bool{"dry-run": true}))
	if len(fs.Args()) != 1 || *startDate == "" || *asOf == "" {
		fatalIf(fmt.Errorf("用法: partition init cdsp.test --start-date YYYY-MM-DD --as-of YYYY-MM-DD [--dry-run]"))
	}
	planID, summary, actions, err := a.InitPartitions(ctx, fs.Args()[0], *startDate, *asOf, *dry)
	fatalIf(err)
	printTable([]string{"起始日期", "基准日期", "末端上界", "普通分区数", "DDL批次数", "首分区", "末分区"}, [][]string{{
		summary.StartDate, summary.AsOfDate, summary.EndDate,
		strconv.Itoa(summary.PartitionCount), strconv.Itoa(summary.BatchCount),
		summary.FirstPartition, summary.LastPartition,
	}})
	planIDText := strconv.FormatInt(planID, 10)
	if *dry {
		planIDText = "DRY-RUN"
	}
	rows := make([][]string, 0, len(actions))
	for _, x := range actions {
		rows = append(rows, []string{planIDText, strconv.Itoa(x.Seq), x.Type, x.Lower, x.Upper, x.SQL})
	}
	printTable([]string{"计划ID", "动作序号", "动作", "批次下界", "批次上界", "DDL"}, rows)
	if !*dry {
		fmt.Printf("plan_id=%d\n", planID)
	}
}

func executeCommand(ctx context.Context, a *app.App, args []string) {
	if len(args) == 0 || args[0] != "run" {
		usage()
	}
	fs := flag.NewFlagSet("execute run", flag.ExitOnError)
	configFlag(fs)
	id := fs.Int64("plan-id", 0, "计划ID")
	dry := fs.Bool("dry-run", false, "打印但不执行DDL")
	_ = fs.Parse(flagsFirst(args[1:], map[string]bool{"dry-run": true}))
	if *id == 0 {
		fatalIf(fmt.Errorf("必须指定--plan-id"))
	}
	fatalIf(a.Execute(ctx, *id, *dry))
	fmt.Println("执行完成")
}

func findConfig(args []string) string {
	for i, v := range args {
		if v == "--config" && i+1 < len(args) {
			return args[i+1]
		}
		if strings.HasPrefix(v, "--config=") {
			return strings.TrimPrefix(v, "--config=")
		}
	}
	return ""
}
func configFlag(fs *flag.FlagSet) {
	fs.String("config", "", "公共配置文件（也可使用TIDB_PM_CONFIG）")
}

func printTable(headers []string, rows [][]string) {
	tablefmt.Render(os.Stdout, headers, rows)
}

// flagsFirst允许用户按照常见CLI习惯，把位置参数放在选项前面或后面。
// Go标准flag包默认在遇到第一个位置参数时停止解析，所以解析前先稳定地
// 将选项（以及选项值）移动到位置参数之前。
func flagsFirst(args []string, boolFlags map[string]bool) []string {
	flags := make([]string, 0, len(args))
	positional := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			positional = append(positional, arg)
			continue
		}
		flags = append(flags, arg)
		name := strings.TrimLeft(arg, "-")
		if strings.Contains(name, "=") || boolFlags[name] {
			continue
		}
		if i+1 < len(args) {
			i++
			flags = append(flags, args[i])
		}
	}
	return append(flags, positional...)
}

func fatalIf(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "[ERROR]", err)
		os.Exit(1)
	}
}
func usage() {
	fmt.Println("tidb-partition-manager", version)
	fmt.Print(`
用法:
  tidb-partition-manager init --config FILE
  tidb-partition-manager crypto keygen --key-file FILE [--force]
  tidb-partition-manager crypto encrypt --key-file FILE --password-stdin
  tidb-partition-manager policy validate -f policy.yaml --config FILE
  tidb-partition-manager policy create -f policy.yaml --config FILE
  tidb-partition-manager policy update -f policy.yaml [--effective-from YYYY-MM-DD] [--dry-run] --config FILE
  tidb-partition-manager policy show cdsp.test --format yaml --config FILE
  tidb-partition-manager policy list --config FILE
  tidb-partition-manager policy enable|disable|delete cdsp.test --config FILE
  tidb-partition-manager precheck run cdsp.test --as-of YYYY-MM-DD [--dry-run] --config FILE
  tidb-partition-manager plan create cdsp.test --as-of YYYY-MM-DD [--dry-run] --config FILE
  tidb-partition-manager plan list cdsp.test --config FILE
  tidb-partition-manager plan delete cdsp.test [--force] --config FILE
  tidb-partition-manager plan show|cancel --plan-id ID --config FILE
  tidb-partition-manager partition init cdsp.test --start-date YYYY-MM-DD --as-of YYYY-MM-DD [--dry-run] --config FILE
  tidb-partition-manager table create cdsp.test --ddl-file FILE --as-of YYYY-MM-DD [--dry-run] --config FILE
  tidb-partition-manager execute run --plan-id ID [--dry-run] --config FILE
`)
	os.Exit(2)
}
