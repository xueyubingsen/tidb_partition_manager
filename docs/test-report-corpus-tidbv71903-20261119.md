# 生命周期管理工具全语料测试报告

- 测试日期：2026-11-19
- 目标集群：tidbv71903
- 只读确认版本：`8.0.11-TiDB-v7.1.9-0.3`
- collection目录：客户提供的39个文件（其中38个YAML、1个ZIP；YAML中1个空文件）
- table_ddl目录：客户提供的400个SQL文件

## 新增自动化测试

### collection全语料

- 解析策略出现次数：257
- 唯一表：257
- 日期分区策略：91
- 非分区策略：166
- 空YAML文件：1（安全跳过）
- 字段类型：DATE 66、DATETIME 4、DATETIME(6) 24、INT 20、STRING 116、缺失27
- 分区单位：YEAR 40、QUARTER 15、MONTH 18、WEEK 18
- 分区跨度：count=1/2/3/5/6均有覆盖
- 管理模式：normal 63、append 28

91条日期分区策略全部完成：

1. SDB源策略解析；
2. TiDB策略YAML生成；
3. TiDB策略重新解析和校验；
4. 字段、类型、unit、count、retain、precreate、manageMode逐项比对；
5. 初始化动作和分批DDL生成；
6. 分区名称和上下界连续性校验；
7. 当前分区不计入retain的历史保留算法校验；
8. Excel映射生成、去重及分区/非分区字段检查。

### table_ddl全语料

- 识别单条CREATE TABLE：400/400
- 不带PARTITION BY：400/400
- 目标表全名重写：400/400
- InnoDB兼容DDL：400/400
- 与日期分区策略匹配：84
- 成功生成TiDB分区建表DDL：84/84

84组真实“策略+DDL”覆盖：

- WEEK、MONTH、QUARTER、YEAR；
- count=1、2、3、5、6；
- DATE、DATETIME、DATETIME(6)；
- normal、append；
- pmin、普通分区、pmax生成；
- 周一作为默认周首日；
- 多周期分区命名与上界计算。

## 执行结果

```text
go test ./...                         PASS
collection策略解析/转换/校验         PASS 91/91
生命周期初始化/连续性/保留算法       PASS 91/91
DDL单表解析与非分区转换               PASS 400/400
真实策略+DDL分区建表生成              PASS 84/84
安全集成脚本（不写数据库）            PASS 131，SKIP 1个空YAML
```

## tidbv71903环境状态

通过TiDB SQL端点只读查询确认版本为企业版 `8.0.11-TiDB-v7.1.9-0.3`。

本机没有 `tidb1@tidb106` 的SSH认证，因此无法从本机执行 `tiup cluster display tidbv71903`或直接调用远端Linux二进制。涉及创建和删除测试库的实机DDL阶段没有在本次会话中执行；该阶段已经封装在：

```text
tests/integration/tidbv71903/run.sh
```

默认只进行只读/本地验证。只有在tidb106上由tidb1显式设置
`TPM_IT_EXECUTE=1`后才创建独立 `tpm_it_<时间戳>`测试库，并在结束时清理。

## 新增文件

- `internal/converter/corpus_test.go`
- `internal/app/corpus_test.go`
- `tests/integration/tidbv71903/run.sh`
- `tests/integration/tidbv71903/README.md`
- `docs/test-report-corpus-tidbv71903-20261119.md`

Makefile新增 `test-corpus`目标。
