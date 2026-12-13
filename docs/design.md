# TiDB分区表生命周期管理工具设计

## 1. 一期目标

由行内调度平台周期性调用CLI，管理TiDB日期范围分区表：检查规则、预建分区、通过空表交换下线历史分区、推进最小保护分区、保留归档数据并在宽限期结束后物理删除。

一期只管理单字段 `RANGE COLUMNS` 表。初始化完成后要求固定存在 `pmin` 和 `pmax`。策略、检查、计划、动作、归档和审计全部记录在元数据库中。

新表统一先建成只含空 `pmin VALUES LESS THAN (MAXVALUE)` 的骨架，再指定起始日期，由CLI按已匹配的策略生成 `INITIALIZE` 计划。工具仍兼容空 `pmin+pmax` 的旧骨架。

## 2. 分区规则

- 支持字段：`DATE`、`DATETIME`、`DATETIME(6)`、`TIMESTAMP`。
- 支持周期：`DAY`、`WEEK`、`MONTH`、`QUARTER`、`YEAR`。
- 周分区支持周六或周一作为周首日，当前默认周六。
- 日和周分区名为 `pYYYYMMDD`，月为 `pYYYYMM`，季度为 `pYYYYQn`，年为 `pYYYY`。
- 名称日期来自分区下界，DDL上界统一输出 `YYYY-MM-DD`。
- `retainPartitions`表示当前分区之前保留的历史普通分区数，不包含当前分区、`pmin`、`pmax`和当前周期之后的预建分区。
- 在线普通分区目标数量为 `retainPartitions + 1个当前分区 + precreatePartitions`；当前周期分区尚不存在时，也按本次即将创建处理。
- 最后普通分区上界早于 `--as-of`对应周期下界时拒绝生成计划，并提示从最后上界日期开始逐期补齐。

## 3. 处理流程

```text
策略
  ↓
预检查 ──失败──> 报警并停止
  ↓通过
生成不可变计划
  ↓
取得表级租约锁
  ↓
再次检查结构指纹
  ↓
顺序执行动作并记录状态
  ↓
成功 / 部分失败
```

预建分区通过重组空 `pmax` 完成：

```sql
ALTER TABLE cdsp.test
REORGANIZE PARTITION pmax INTO (
  PARTITION p20260905 VALUES LESS THAN ('2026-09-12'),
  PARTITION pmax VALUES LESS THAN (MAXVALUE)
);
```

初始化流程：

```text
加载匹配策略
  → 预检查表结构、版本、全局索引和保护分区
  → 确认当前为单个空pmin MAXVALUE，或兼容的空pmin/pmax
  → 校验start-date对齐DAY/WEEK/MONTH/QUARTER/YEAR边界
  → 创建到as-of当期及预建数的分区序列
  → 按批次生成不可变INITIALIZE计划
  → execute逐批REORGANIZE
  → 每批后重读information_schema并验证连续性
```

新骨架的首批重组单个 `pmin`，产生新 `pmin`、普通分区和 `pmax`；旧骨架的首批同时重组 `pmin,pmax`。后续批次都只重组 `pmax`。初始化只负责建分区，不根据 `retainPartitions` 删除或下线分区。`manageMode=remove`时初始化不创建额外的未来分区。

策略通过 `spec.lifecycle.manageMode`选择管理方向：`normal`同时执行保留清理和分区预创建；`append`只预创建分区并完全跳过保留、归档和删除；`remove`只执行保留、归档和删除，不生成任何预创建动作。未配置时按 `normal`处理。

下线分区通过空表交换完成：

```text
创建同结构分区表副本
  → REMOVE PARTITIONING得到非分区空表
  → 验证归档表为空
  → EXCHANGE PARTITION
  → 验证主表原分区为空
  → 确认没有迟到写入
  → 将空分区与pmin合并
  → 记录下线时间和删除时间
```

## 4. 状态

计划状态：

```text
VALIDATED → RUNNING → SUCCEEDED
                    ↘ PARTIAL_FAILED
VALIDATED → CANCELLED
```

动作状态：

```text
PENDING → RUNNING → SUCCEEDED
                  ↘ FAILED
```

归档状态：

```text
EXCHANGED → OFFLINE → DROPPED
```

只有推进 `pmin` 成功后才将归档状态设置为 `OFFLINE`，并从该时间计算宽限期。

## 5. 安全控制

- 支持TiDB 8.5及以上，以及企业版 `8.0.11-TiDB-v7.1.9-*`；其他版本拒绝运行。
- `pmin`、`pmax`非空时拒绝生成计划。
- 全局索引存在时拒绝运行。
- 分区名、上下界、周期或周首日不符合策略时拒绝运行。
- 归档库不存在时拒绝运行，不由工具自动创建库。
- 计划保存初始结构指纹；每个成功DDL后刷新当前指纹。
- 计划执行或断点续跑前，实际结构必须与当前指纹一致。
- 一张表同时只能由一个执行实例持有租约锁。
- 每条DDL执行前打印完整SQL；失败后停止，不继续执行后续动作。
- 物理删除使用元数据库的下线成功时间计算，不使用分区日期推算。
- 初始化分区数和每批DDL数量由 `partition.max_init_partitions` 和 `partition.init_batch_size` 限制。
- 初始化执行前保证 `pmin/pmax` 为空，每批DDL后验证实际 `pmax`下界与计划一致。

## 6. 失败和补偿

一期不宣称DDL事务性回滚。`PARTIAL_FAILED`必须根据成功动作判断：

- 尚未交换：可以删除新建的空归档表后重新生成计划。
- 已交换但未推进 `pmin`：主表分区为空、归档表有数据，可以人工核对后反向交换。
- 已推进 `pmin`：需要重新拆分分区后才能反向交换，标记为部分可补偿。
- 归档表已经物理删除：工具无法回滚，只能依赖外部备份。

## 7. 调度建议

行内调度平台按顺序执行：

```bash
precheck run
plan create
execute run
```

可以随时按表查看计划历史：

```bash
tidb-partition-manager plan list cdsp.test --config manager.conf
```

新表分区初始化：

```bash
tidb-partition-manager partition init cdsp.test \
  --start-date 2026-01-01 --as-of 2026-09-01 --dry-run --config manager.conf
tidb-partition-manager partition init cdsp.test \
  --start-date 2026-01-01 --as-of 2026-09-01 --config manager.conf
tidb-partition-manager execute run --plan-id 1002 --config manager.conf
```

`interval.count` 大于1时，计划生成必须以初始化后现存的普通分区上下界为周期锚点。例如 `MONTH/6` 且已有分区边界为 `2026-07-01～2027-01-01`，则 `--as-of 2026-12-01` 属于该既有周期，不能另行生成 `p202612`。

测试或清理场景可以删除某张表的全部计划及动作记录：

```bash
tidb-partition-manager plan delete cdsp.test --config manager.conf
```

运行中的计划始终禁止删除；存在部分失败计划或活动归档引用时，需要增加 `--force`。删除操作不删除预检查记录和归档清单。

策略列表、预检查、计划生成、计划列表和计划详情统一使用MySQL风格表格输出。

调度平台负责保存标准输出和标准错误，并对非零退出码报警。CLI负责表级并发控制、动作状态、错误信息和审计记录。

## 8. 后续阶段

- Web和HTTP API。
- 审批流和角色权限。
- 历史归档表定期可用性检查。
- 自动生成有限补偿计划。
- TiCDC、TiFlash、Placement Policy兼容检查。
- 指标、告警接口和运行看板。
