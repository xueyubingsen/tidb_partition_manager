# tidbv71903 全语料与集成测试

本套测试使用客户提供的 `collection/` 和 `table_ddl/`，分为两层：

1. 全语料回归：读取全部策略和DDL，不连接数据库，不修改任何对象。
2. TiDB集成：仅在显式设置 `TPM_IT_EXECUTE=1` 后执行，使用独立的
   `tpm_it_<时间戳>` 和 `tpm_it_<时间戳>_archive` 测试库，结束时自动清理。

## 在开发机运行全语料回归

```bash
cd tidb-partition-manager
TPM_COLLECTION_DIR=/Users/junzhang/Downloads/tidb_partition_manager/collection \
TPM_TABLE_DDL_DIR=/Users/junzhang/Downloads/tidb_partition_manager/table_ddl \
make test-corpus
```

覆盖内容：

- 所有非空collection YAML解析；
- SDB策略到TiDB策略字段映射；
- 生成策略再次由生命周期管理器解析和校验；
- Excel映射生成、去重、分区和非分区标识；
- 全部单表DDL解析、表名重写、引擎兼容转换；
- 匹配策略和DDL的分区建表SQL生成；
- 全部分区策略的初始化批次、连续性、命名及保留算法。

## 在tidb106运行

将项目、`collection/` 和 `table_ddl/` 放到tidb106，并使用 `tidb1`账号：

```bash
cd tidb-partition-manager
chmod +x tests/integration/tidbv71903/run.sh

# 安全模式：集群检查、全语料测试、转换和policy validate，不建表
tests/integration/tidbv71903/run.sh \
  /path/to/tidb-partition-manager.conf \
  /path/to/collection \
  /path/to/table_ddl
```

确认测试配置连接的是 `tidbv71903` 后，执行数据库集成测试：

```bash
TPM_IT_EXECUTE=1 \
tests/integration/tidbv71903/run.sh \
  /path/to/tidb-partition-manager.conf \
  /path/to/collection \
  /path/to/table_ddl
```

如果配置中的target defaults-file是SM4密文，原生mysql不能直接读取，可提前为测试账号配置login-path：

```bash
mysql_config_editor set \
  --login-path=tidbv71903-it \
  --host=127.0.0.1 \
  --port=4000 \
  --user=测试账号 \
  --password

TPM_IT_EXECUTE=1 \
TPM_IT_MYSQL_LOGIN_PATH=tidbv71903-it \
tests/integration/tidbv71903/run.sh \
  /path/to/tidb-partition-manager.conf \
  /path/to/collection \
  /path/to/table_ddl
```

`--password`只触发交互输入，不在命令参数中携带密码值。

## 集成用例矩阵

| 用例 | 类型 | 单位/count | manageMode | 主要验证 |
| --- | --- | --- | --- | --- |
| day_normal | DATE | DAY/1 | normal | 建表、预检查、保留和预建计划 |
| week_append | DATETIME(6) | WEEK/1 | append | 周一周首日、只追加不清理 |
| month_remove | DATETIME | MONTH/1 | remove | 不预建、只维护保留 |
| quarter2_normal | DATE | QUARTER/2 | normal | 跨两个季度边界和命名 |
| year5_append | DATE | YEAR/5 | append | 五年跨度分区 |
| plain_none | - | NONE | - | 非分区策略只执行建表DDL |
| init_single_pmin | DATE | WEEK/1 | normal | 单pmin MAXVALUE初始化及执行 |

测试输出位于：

```text
test-output/tidbv71903/<运行时间>/
├── run.log
├── summary.csv
├── converted/
├── policies/
└── fixtures/
```

默认自动删除测试策略、计划和测试库。调试时设置 `TPM_IT_KEEP_OBJECTS=1`可保留对象。
