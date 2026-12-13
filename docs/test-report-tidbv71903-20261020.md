# tidbv71903 集成测试报告

- 测试日期：2026-10-20
- 集群：tidbv71903
- TiDB版本：8.0.11-TiDB-v7.1.9-0.3 Enterprise Edition
- 工具版本：tidb-partition-manager 0.2.2
- 测试表：test.codex_pm_init_20261020（测试后已清理）
- 策略：RANGE COLUMNS(trx_date), DATE, WEEK/1, weekStart=MONDAY, precreatePartitions=2

## 测试结果

1. 连通性、当前库和版本查询成功。
2. 元数据 `init` 成功，`plan_type` 及相关索引可用。
3. 策略校验、保存和读取成功。
4. `partition init --dry-run` 成功：起始日期2026-03-02，基准日期2026-10-19，生成36个普通分区和4批DDL。
5. 正式初始化计划 plan_id=1 执行成功，4个动作全部SUCCEEDED，失败0。
6. 每批DDL后的分区连续性校验均通过。
7. 实际分区共38个：pmin + 36个普通分区 + pmax。
8. 首普通分区为p20260302，末普通分区为p20261102，pmax下界为2026-11-09。
9. 初始化后的预检查11项全部PASS。
10. 生命周期 `plan create --dry-run` 成功，生成108个历史分区下线动作，证明初始化结果可以衔接后续生命周期管理。

## 清理结果

已删除本次创建的测试表、测试归档库和 `test.pm_*` 元数据表。复查 `test` 库中的 `pm_*`/`codex_*` 对象为空，专用归档库不存在。
