# TiDB Partition Manager

当前版本：`0.9.2`。命令行选项既可以写在表名前，也可以写在表名后；版本预检查支持TiDB 8.5及以上和客户企业版 `8.0.11-TiDB-v7.1.9-*`；列表和检查结果使用MySQL风格表格输出。

TiDB日期分区表生命周期管理命令行工具。第一期支持单字段 `RANGE COLUMNS`，按 `DAY/WEEK/MONTH/QUARTER/YEAR` 管理分区，提供预建、空表交换下线、推进 `pmin`、延迟物理删除、预检查、计划和审计记录。

## 已实现范围

- 策略YAML的校验、创建、更新、查看、启停和删除。
- `DATE`、`DATETIME`、`DATETIME(6)`、`TIMESTAMP` 单字段分区。
- `DAY`、`WEEK`、`MONTH`、`QUARTER`、`YEAR`，间隔支持大于1。
- 周分区默认以 `MONDAY`为周首日，也兼容显式配置 `SATURDAY`；名称取周首日，例如 `p20260831`。
- 季度分区按自然季度划分，名称为 `pYYYYQn`，例如 `p2026Q1 VALUES LESS THAN ('2026-04-01')`。
- `retainPartitions`只统计当前分区之前保留的历史普通分区，不统计当前分区、`pmin`、`pmax`和未来预建分区。
- 因此在线普通分区目标数量为：历史保留分区数 + 当前分区 + 未来预建分区数。
- `--as-of`跨过未创建周期时拒绝生成计划，并提示应先使用的日期，防止新分区跨越日期缺口。
- 通过重组空的 `pmax` 预建当前及未来分区。
- 通过非分区空表 `EXCHANGE PARTITION` 下线历史数据。
- 交换后验证主表原分区为空，再将该空分区合并到 `pmin`。
- 下线宽限期从交换和推进成功时间计算，到期后生成归档表删除动作。
- 检测全局索引、`pmin/pmax`非空、结构漂移、归档库不存在等风险。
- 元数据库租约锁、计划幂等约束、动作级状态和DDL日志。
- 指定起始分区日期，根据表的策略批量初始化连续分区。
- 从单条、无分区信息的 `CREATE TABLE` SQL直接创建目标表；分区表按已保存策略一次性补齐 `pmin`、普通分区和 `pmax`。

一期明确不处理：Web/API、LIST/HASH、多字段分区、非空 `pmin/pmax`自动修复、全局索引、TiCDC、TiFlash、Placement Policy、历史归档定期可用性检查和自动回滚。

## 构建

只依赖Go标准库，运行期通过系统的 `mysql` 客户端连接TiDB。

```bash
make test
make build
```

构建Linux AMD64版本：

```bash
env GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build \
  -trimpath -o bin/tidb-partition-manager-linux-amd64 \
  ./cmd/tidb-partition-manager
```

构建Linux AArch64版本：

```bash
make build-linux-aarch64
```

## 连接配置

### tidb106一键部署

将发布包上传到tidb106并解压到临时目录，使用 `tidb1`用户执行：

```bash
tar -xzf tidb-partition-manager-0.9.2-deploy.tar.gz
cd tidb-partition-manager-0.9.2-deploy
./deploy-tidb106.sh
```

脚本默认安装到 `/approot/tidb_partition_manager`，自动识别AMD64/AArch64，
交互式生成SM4-GCM加密的数据库配置，离线校验后可直接初始化
元数据表。旧配置及程序会备份到 `backup/时间戳/`。重新配置或仅安装
不连库时：

```bash
./deploy-tidb106.sh --reconfigure
./deploy-tidb106.sh --skip-init
./deploy-tidb106.sh --install-only
```

数据库密码只能在交互式终端中隐藏输入，不接受命令行参数或环境变量。
部署后的目录都在 `/approot/tidb_partition_manager`内：

```text
bin/                         主程序和策略转换程序
conf/meta.cnf                元数据库defaults-file（0600）
conf/target.cnf              目标库defaults-file（0600）
secret/sm4.key               SM4密钥（0600）
policies/                    策略文件
table_ddl/                   建表DDL
logs/                        日志
backup/                      历史部署备份
tidb-partition-manager.conf  公共配置
```

公共配置参见 [examples/tidb-partition-manager.conf](examples/tidb-partition-manager.conf)。密码禁止写入公共配置，放在权限为 `0600` 的MySQL defaults-file：

```ini
[client]
user=partition_manager
password=实际密码
ssl-mode=VERIFY_IDENTITY
ssl-ca=/etc/tidb-partition-manager/ca.pem
```

```bash
chmod 600 /etc/tidb-partition-manager/meta.cnf
chmod 600 /etc/tidb-partition-manager/target.cnf
```

也可以通过环境变量指定公共配置：

```bash
export TIDB_PM_CONFIG=/etc/tidb-partition-manager/manager.conf
```

### SM4-GCM密码加密

`meta.conf`和`target.conf`的密码支持SM4-GCM加密。先生成一个16字节SM4密钥文件：

```bash
tidb-partition-manager crypto keygen \
  --key-file /etc/tidb-partition-manager/sm4.key
```

文件已存在时命令默认拒绝覆盖；只有明确轮换密钥时才使用 `--force`。密钥文件
权限固定为 `0600`，程序读取时也会检查权限。

安全地读取密码并生成密文，明文不会成为命令参数：

```bash
read -r -s -p 'MySQL password: ' MYSQL_PASSWORD
printf '%s' "$MYSQL_PASSWORD" | tidb-partition-manager crypto encrypt \
  --key-file /etc/tidb-partition-manager/sm4.key \
  --password-stdin
unset MYSQL_PASSWORD
```

命令输出格式如下，将完整输出写入两个defaults-file的 `password`配置：

```ini
[client]
user=partition_manager
password=ENC(SM4GCM:v1:Base64密文)
ssl-mode=DISABLED
```

在公共配置中指定密钥文件：

```ini
security.sm4_key_file=/etc/tidb-partition-manager/sm4.key
metadata.defaults_file=/etc/tidb-partition-manager/meta.conf
target.defaults_file=/etc/tidb-partition-manager/target.conf
```

运行时仅在系统临时目录创建权限为 `0600`的临时defaults-file，mysql命令结束后
立即删除；明文密码不会写入日志或命令参数。原有明文 `password=...`配置仍兼容，
此时不要求配置SM4密钥。密钥丢失后密文无法恢复，因此需要单独安全备份；轮换
密钥后必须重新加密meta和target两个密码。

## 初始化

先手工创建元数据库和归档库：

```sql
CREATE DATABASE partition_manager;
CREATE DATABASE cdsp_archive;
```

初始化元数据表：

```bash
tidb-partition-manager init --config /etc/tidb-partition-manager/manager.conf
```

元数据库DDL嵌入在二进制中，源文件位于 `internal/schema/metadata-schema.sql`。

从 `0.1.5`升级到 `0.2.0`后，必须用新二进制再执行一次 `init`。程序会为 `pm_plan`自动增加 `plan_type`并将唯一索引升级为包含计划类型；已有计划默认标记为 `LIFECYCLE`。

初始化批次可在公共配置中调整：

```ini
partition.init_batch_size=128
partition.max_init_partitions=2048
```

`max_init_partitions`最大为8190，为 `pmin`/`pmax`预留TiDB分区数量空间。

## 策略示例

周一为默认周首日、保留1个周分区、预建2个未来周分区：

```yaml
metadata:
  name: cdsp.test
spec:
  enabled: true
  table:
    schema: cdsp
    name: test
  partition:
    type: RANGE_COLUMNS
    column: bdate
    columnType: DATETIME(6)
    timezone: Asia/Shanghai
    interval:
      unit: WEEK
      count: 1
      weekStart: MONDAY
  lifecycle:
    manageMode: normal
    retainPartitions: 1
    precreatePartitions: 2
    offlineGraceDays: 3
    pminDataAction: BLOCK_AND_ALERT
    pmaxDataAction: BLOCK_AND_ALERT
    deleteApprovalRequired: false
  archive:
    schema: cdsp_archive
    tablePattern: "${table}__${partition}"
```

`spec.lifecycle.manageMode`控制生命周期动作，省略时默认为 `normal`：

| manageMode | 初始化 | 生命周期计划 |
| --- | --- | --- |
| `normal` | 初始化至当前周期，并额外创建 `precreatePartitions` 个未来分区 | 同时维护保留数量、归档清理和未来分区预创建 |
| `append` | 与 `normal` 相同 | 忽略 `retainPartitions`，不下线、不归档、不删除，只持续预创建分区 |
| `remove` | 初始化至 `--as-of` 所在周期，不额外预建未来分区 | 只维护 `retainPartitions`并执行归档清理，不创建分区 |

`append`模式允许省略归档库并将 `retainPartitions`配置为0；`remove`和 `normal`仍要求正数的 `retainPartitions`及有效的 `archive.schema`。更新到0.4.0后，须先执行一次 `tidb-partition-manager init --config ...`，为元数据表增加 `manage_mode`列；已有策略自动使用 `normal`。

`table create`对 `append`模式要求策略额外配置初始分区下界：

```yaml
  lifecycle:
    manageMode: append
    startDate: 2025-01-01
    retainPartitions: 0
    precreatePartitions: 2
```

非分区表也必须创建策略，但只需将分区类型设为 `NONE`：

```yaml
metadata:
  name: cdsp.config
spec:
  enabled: true
  table:
    schema: cdsp
    name: config
  partition:
    type: NONE
```

计划会记录生成时的策略版本。修改 `manageMode`或其他策略字段后，旧计划将拒绝执行，需先删除或取消旧计划，再按新策略重新执行 `plan create`，防止旧模式的动作被误执行。

策略解析器故意限制为标量和嵌套对象，不支持YAML列表、锚点或脚本表达式，以减少离线环境依赖和配置歧义。

## 使用流程

```bash
# 本地语法校验
tidb-partition-manager policy validate -f policy.yaml --config manager.conf

# 保存策略
tidb-partition-manager policy create -f policy.yaml --config manager.conf

# 预览生命周期参数或manageMode更新
tidb-partition-manager policy update -f policy-new.yaml \
  --dry-run --config manager.conf

# unit/count发生变化时，生效日期必须是当前最大普通分区的上界
tidb-partition-manager policy update -f policy-month.yaml \
  --effective-from 2027-01-01 --dry-run --config manager.conf
tidb-partition-manager policy update -f policy-month.yaml \
  --effective-from 2027-01-01 --config manager.conf

# 只检查，不写检查记录
tidb-partition-manager precheck run cdsp.test \
  --as-of 2026-09-01 --dry-run --config manager.conf

# 只生成并打印计划，不持久化
tidb-partition-manager plan create cdsp.test \
  --as-of 2026-09-01 --dry-run --config manager.conf

# 持久化正式计划
tidb-partition-manager plan create cdsp.test \
  --as-of 2026-09-01 --config manager.conf

# 预览初始化分区计划
tidb-partition-manager partition init cdsp.test \
  --start-date 2026-01-01 --as-of 2026-09-01 --dry-run --config manager.conf

# 保存INITIALIZE计划，再使用返回的plan_id执行
tidb-partition-manager partition init cdsp.test \
  --start-date 2026-01-01 --as-of 2026-09-01 --config manager.conf
tidb-partition-manager execute run --plan-id 1002 --config manager.conf

# 查看计划
tidb-partition-manager plan show --plan-id 1001 --config manager.conf

# 查看某张表的全部计划
tidb-partition-manager plan list cdsp.test --config manager.conf

# 删除某张表的全部计划及动作记录；RUNNING计划始终禁止删除
tidb-partition-manager plan delete cdsp.test --config manager.conf

# 存在PARTIAL_FAILED计划或未删除归档引用时必须显式确认
tidb-partition-manager plan delete cdsp.test --force --config manager.conf

# 执行前再次打印动作
tidb-partition-manager execute run --plan-id 1001 \
  --dry-run --config manager.conf

# 正式执行
tidb-partition-manager execute run --plan-id 1001 --config manager.conf
```

### 逐日测试生命周期计划

仅在隔离测试库使用。将 `pm_run.sh` 放在 `bin/` 同级目录，准备好已初始化的分区表及启用的策略，然后运行：

```bash
./pm_run.sh 2026-12-10 2027-12-10 test_cdsp.acct_aa1 \
  --config ./tidb-partition-manager.conf
```

输入完整表名确认后，脚本按日期依次执行 `plan create --as-of` 和 `execute run --plan-id`，包含起止当天，不实际等待。失败即停止，不重试；可从 `test-output/pm-run/` 中的本次运行目录查看每日输出及 `summary.tsv`。执行失败时先检查已记录的计划 ID，不要直接从头重跑。

加 `--dry-run` 只读库预览计划，不保存或执行，因此后一天看不到前一天的分区变更。正式测试会真正执行 DDL，可能下线分区或删除归档。`--as-of` 不会改变数据库时钟，归档时间仍按实际执行时间记录。

### 策略更新约束

`policy update`仅允许修改 `unit`、`count`、`retainPartitions`、`precreatePartitions`、`offlineGraceDays`和 `manageMode`。修改 `unit/count`时必须指定 `--effective-from`，且必须等于当前最大普通分区的上界；历史分区不拆分，之后的分区按新规则创建。其他四个字段从新版本的下一个 `plan create`开始生效。
当 `--as-of`早于未来的 `effective-from`时，计划仍按当时生效的旧 `unit/count`生成；跨过生效边界后自动改用新规则，生成的单个分区不会跨越两个策略版本。

更新会递增 `policy_version`，已生成但未执行的旧计划将因版本不匹配而拒绝执行，需要取消或删除后重新生成。存在 `RUNNING`或 `PARTIAL_FAILED`计划时禁止更新。`append`切换为 `normal`后，下一个计划恢复保留、下线、归档删除和预建逻辑。

## 从无分区DDL创建目标表

输入文件必须且只能包含一条 `CREATE TABLE`，不能包含 `PARTITION BY`。命令中的
`库名.表名`是目标表，同时也是已保存策略的名称。无论是否分区，建表前都必须先创建对应策略。
工具会校验DDL中的表名，并将 `ENGINE=SequoiaDB`转换为 `ENGINE=InnoDB`。
目标表已存在时不会覆盖。

分区表先预览完整DDL：

```bash
tidb-partition-manager table create test.orders \
  --ddl-file ./orders.sql \
  --as-of 2026-10-21 \
  --dry-run \
  --config manager.conf
```

确认后去掉 `--dry-run`直接在目标库创建表。`--as-of`为必填参数。

- `normal`：忽略策略中的 `startDate`，以 `--as-of`所在分区为当前分区，向前创建 `retainPartitions`个历史分区，向后创建 `precreatePartitions`个未来分区。
- `append`：从策略的 `lifecycle.startDate`开始创建到 `--as-of`所在周期，再创建 `precreatePartitions`个未来分区。
- `remove`：按 `retainPartitions`创建历史及当前分区，不预建未来分区。

`normal` 和 `remove` 自动建表时，`MONTH / 6` 按自然半年对齐，边界为每年 1 月 1 日和 7 月 1 日。例如 `--as-of 2026-10-15` 位于 `[2026-07-01, 2027-01-01)`，当前分区名为 `p202607`。其他间隔、`append` 的显式起点、`partition init` 和已建表的生命周期调度规则均不变。

分区策略的生成结果始终包含：

```sql
PARTITION BY RANGE COLUMNS (`策略分区列`) (
  PARTITION `pmin` VALUES LESS THAN ('起始日期'),
  -- 连续普通分区
  PARTITION `pmax` VALUES LESS THAN (MAXVALUE)
);
```

非分区表需要 `partition.type: NONE`策略，工具只执行转换后的建表DDL，不生成分区子句：

```bash
tidb-partition-manager table create test.config \
  --ddl-file ./config.sql \
  --as-of 2026-10-21 \
  --config manager.conf
```

为使测试和变更窗口可复现，生产执行建议显式传入 `--as-of`。

批量执行可以使用项目根目录的 `batch-table-create.sh`。清单使用空白字符分隔，
每行只需配置 `库名.表名`：

```text
cdsp.table1
cdsp.table2
```

```bash
chmod +x batch-table-create.sh
# 全部表仅校验，不执行建表
./batch-table-create.sh --as-of 2026-10-15 --dry-run ./table-create-list.txt ./table-create-result.tsv

# 全部表实际执行建表
./batch-table-create.sh --as-of 2026-10-15 ./table-create-list.txt ./table-create-result.tsv
```

分区表和非分区表都优先读取 `./table_ddl/库名.表名.sql`；为兼容旧版脚本，
找不到时再尝试项目根目录的 `./库名.表名.sql`并打印告警。分区表和非分区表都使用
全局必填参数 `--as-of YYYY-MM-DD`。批处理参数
`--dry-run`是全局开关：指定时所有表只校验，不指定时所有表都实际执行建表。
脚本在单表失败后继续处理其他表，最后输出成功/失败汇总，只要有一张表失败就以
退出码1结束。终端会分别列出“实际建表成功”“dry-run成功、尚未建表”和“失败”
三组表；同时将逐表结果写入TSV文件，字段为行号、表名、分区标识、执行模式、
状态、退出码和详情。第二个参数省略时，结果默认写入 `./table-create-result.tsv`。

## SDB多表策略转换工具

`sdb-policy-converter`读取由 `---`分隔、一个文件包含多张表的SDB生命周期策略，为每张表生成一个可直接用于 `policy validate/create`的TiDB策略文件。

```bash
sdb-policy-converter-linux-aarch64 \
  --input ./sdb-policies.yaml \
  --output-dir ./tidb-policies \
  --excel-output ./tidb-policies/partition-policy-mapping.xlsx \
  --manage-mode normal \
  --offline-grace-days 1 \
  --archive-suffix _archive
```

默认不覆盖已有策略YAML；确认需要覆盖时增加 `--overwrite`。每张分区表的策略文件名为 `schema.table.yaml`，同时输出一个 `partition-policy-mapping.xlsx` 汇总文件；可通过 `--excel-output` 修改Excel路径。Excel已存在时，默认按“全名”追加并更新同名记录；增加 `--overwrite` 时重新生成Excel。

Excel列为：`库名`、`表名`、`全名`，以及SDB和TiDB两组分区字段、字段类型、分区单位、单位个数、保留分区数、预建分区数、管理模式。SDB列保留源配置，TiDB列记录实际生成到目标策略中的值。旧版7列Excel会在追加时自动升级为新列结构。

当 `fieldName`、`fieldType`、`rangeType` 任意一项缺失，或者 `fieldType` 为 `INT`、`STRING` 等非日期类型时，该表按非分区表处理：生成 `partition.type: NONE` 的TiDB策略YAML，并追加到Excel；`SDB分区单位`填写“`不分区`”，其余分区单位个数及TiDB分区列留空。

字段映射：

| SDB字段 | TiDB策略字段 |
| --- | --- |
| `fullName` | `metadata.name`、`spec.table.schema/name` |
| `fieldName` | `spec.partition.column` |
| `fieldType` | `spec.partition.columnType` |
| `rangeType` | `spec.partition.interval.unit` |
| `rangeNums` | `spec.partition.interval.count` |
| `beforeOffset` | `spec.lifecycle.retainPartitions` |
| `afterOffset` | `spec.lifecycle.precreatePartitions` |
| `attachMode=normal` | `spec.lifecycle.manageMode=normal` |
| `attachMode=attach` | `spec.lifecycle.manageMode=append` |
| `attachMode=detach` | `spec.lifecycle.manageMode=remove` |

源策略必须且只能配置一个 `strategies`元素。转换器支持 `DAY/WEEK/MONTH/QUARTER/YEAR`以及目标工具支持的日期字段类型；非日期字段或缺少分区定义的表按非分区表记录。`WEEK`默认以周一为周首日，也可通过 `--week-start MONDAY|SATURDAY`显式指定，归档库默认按 `<源库>_archive`生成。源策略未配置 `attachMode`时才使用命令行 `--manage-mode`作为默认值。

分区表未配置 `rangeNums` 时按SDB默认值 `1`处理。显式配置为 `0`或负数仍会报错；`beforeOffset`和`afterOffset`的校验错误会分别显示具体字段和值。

建议行内调度平台每天调用一次 `precheck`、`plan create`、`execute run`，并将每次输出完整保存。

## 下线动作顺序

假设待下线分区是 `p20260829`：

1. `CREATE TABLE cdsp_archive.test__p20260829 LIKE cdsp.test`。
2. 对空归档表执行 `REMOVE PARTITIONING`。
3. 验证归档表为空。
4. `EXCHANGE PARTITION p20260829`。
5. 验证主表的 `p20260829` 已为空。
6. 再次确认空分区没有迟到写入。
7. `REORGANIZE PARTITION pmin,p20260829`，推进 `pmin` 上界。
8. 记录 `offline_at` 和 `delete_after`。
9. 宽限期结束后，后续计划生成 `DROP TABLE IF EXISTS` 动作。

任一步失败，计划状态变为 `PARTIAL_FAILED`，后续动作停止。已经成功的动作不会自动回滚，需要根据动作状态人工确认后继续或补偿。

## 分区初始化

`partition init`仅适用于已经是 `RANGE COLUMNS`分区表。推荐建表时只创建一个空的 `pmin VALUES LESS THAN (MAXVALUE)`；为兼容旧表，也支持只有空 `pmin+pmax` 的骨架。一期不会将普通表自动改造为分区表，也不会覆盖已有普通分区。

当 `interval.count` 大于1（例如 `MONTH/6`、`YEAR/2` 或 `WEEK/2`）时，后续 `plan create` 会以 `partition init` 已创建的实际分区边界为周期锚点，而不是按自然月、自然年或自然周重新取整。

推荐建表骨架：

```sql
CREATE TABLE tmp1 (
  id INT,
  name VARCHAR(20),
  bdate DATE,
  PRIMARY KEY (id,bdate)
) PARTITION BY RANGE COLUMNS (bdate) (
  PARTITION pmin VALUES LESS THAN (MAXVALUE)
);
```

- `partition init`的 `--start-date`必须对齐策略周期边界；WEEK按 `weekStart`校验。
- `normal`和 `append`的生成范围为起始周期至 `--as-of`所在周期，再加 `precreatePartitions`个未来分区；`remove`不追加未来分区。
- 初始化不使用 `retainPartitions`，因为该参数用于后续生命周期下线。
- DDL按 `partition.init_batch_size`分批；每批之前确认保护分区为空，每批之后验证分区名、上下界和连续性。
- 正式计划的 `plan_type=INITIALIZE`；普通生命周期计划为 `LIFECYCLE`。
- 同一张表存在 `VALIDATED`/`RUNNING`/`PARTIAL_FAILED`计划时拒绝新建初始化计划。
- 初始化前的每个预检查项都会输出 `[PRECHECK] status=PASS|FAIL item=... result=...`；失败时最终错误会汇总全部失败项。

## WEEK边界

`weekStart`省略时默认为 `MONDAY`。调度日期 `2026-09-02` 所属周为：

```text
分区名：p20260831
下界：  2026-08-31 00:00:00
上界：  2026-09-07 00:00:00
DDL：   PARTITION p20260831 VALUES LESS THAN ('2026-09-07')
```

范围采用左闭右开：`[2026-08-31, 2026-09-07)`。历史策略如需保持周六起始，仍可显式配置 `weekStart: SATURDAY`。

## 重要限制

- 执行普通生命周期管理时，被管理表必须存在 `pmin` 和空的 `pmax VALUES LESS THAN (MAXVALUE)`；单 `pmin MAXVALUE` 仅用于 `partition init` 之前的初始骨架。
- `pmin`或`pmax`有数据时预检查失败并报警。
- 含全局索引的表预检查失败，因为TiDB不允许对其执行 `EXCHANGE PARTITION`。
- 计划生成后表结构发生变化，执行直接失败。
- 一张表、一个调度日期、一个策略版本、一个计划类型只能生成一份计划。
- 当前使用精确查询确认 `pmin/pmax`为空；超大保护分区可能带来扫描成本，应确保保护分区正常为空。
- 物理删除不可自动回滚，生产环境应由调度平台对失败日志进行告警。
