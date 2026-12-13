# 单pmin MAXVALUE初始化集成测试报告

- 测试日期：2026-10-20
- 集群：tidbv71903
- TiDB版本：8.0.11-TiDB-v7.1.9-0.3 Enterprise Edition
- 工具版本：tidb-partition-manager 0.3.0
- 客户原表 `test.tmp1`：只读检查，未修改
- 专用测试表：`test.codex_tmp1_single_20261020`（测试后已删除）

## 初始骨架

```sql
PARTITION BY RANGE COLUMNS (bdate) (
  PARTITION pmin VALUES LESS THAN (MAXVALUE)
)
```

## 策略和参数

- 分区字段：bdate DATE
- 周期：WEEK/1
- 周首日：MONDAY
- precreatePartitions：2
- start-date：2025-12-29
- as-of：2026-03-01

## 结果

1. 初始化专用预检查识别出单 `pmin MAXVALUE` 骨架，11项全部PASS。
2. dry-run生成11个普通周分区，首分区 `p20251229`，末分区 `p20260309`，末端上界2026-03-16。
3. 首批动作为 `INITIALIZE_BASE_FROM_PMIN`，DDL使用 `REORGANIZE PARTITION pmin INTO (...)`。
4. 正式计划 plan_id=1 执行成功，动作状态SUCCEEDED。
5. 执行后共13个分区：`pmin + 11个普通分区 + pmax`。
6. 执行后连续性校验通过，`pmax`下界为2026-03-16。
7. 执行后标准生命周期预检查11项全部PASS。

## 清理

专用测试表、专用归档库、`test.pm_*` 测试元数据和本地临时密码文件已清理。客户已有 `test.tmp1` 保留且未被修改。
