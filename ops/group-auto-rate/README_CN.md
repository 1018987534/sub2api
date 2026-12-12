# 分组倍率自动调整

分组创建和编辑页可单独开启“倍率自动调整”，默认关闭。它复用分组的最低毛利率和安全缓冲，与“启用利润控制”的调度过滤开关独立。直接绑定账号的各平台分组均支持；Composite 分组通过目标分组路由，不提供此开关。

分组默认倍率 = 分组内最高账号成本倍率 ÷（1 − 最低毛利率 − 安全缓冲）。结果向上保留 2 位小数，防止舍入后低于配置的毛利率。例如 0.3536 向上取为 0.36；最高成本 0.35、最低毛利率 30%、缓冲 0% 时为 0.50，缓冲 5% 时为 0.54。

账号成本与现有利润准入和成本核算一致：使用已保存的 `accounts.rate_multiplier`，充值手续费只加一次。账号成本可手工维护，也可通过现有上游倍率探测同步。原始上游声明不会绕过账号的换算和同步设置直接改价；探测失败保留的账号成本继续有效。

仅已绑定、未删除、状态为 active 且 schedulable=true 的账号参加最高成本计算；停用、状态异常或关闭调度的账号不参与，也不因其残留无效成本阻止计算。账号启停、调度开关、移出分组或删除后都会在下一次检查重算。没有符合条件的账号、非法成本、非法毛利参数或计算结果超出倍率字段范围时保留当前倍率；明确的零成本允许算出零倍率。

保存分组时计算一次。控制实例启动时计算，随后每分钟检查一次，覆盖上游同步、手工改账号倍率、手续费变化、成员增删及软删除。网关实例不启动此任务；不依赖上游探测开关。关闭自动调整后保留最后一次倍率并恢复手工编辑。开启时旧编辑窗口不会覆盖后台已更新的默认倍率。

分组编辑器提交完整表单；未改变的状态、白名单、模型价格和调度映射不应被当成重新发布模型。后端比较归一化后的有效配置，关闭白名单内残留条目、空数组与 nil、定价元数据不会阻塞自动倍率、毛利率或名称等独立设置。真正启用分组、由免费转为收费、改变模型或价格、复制账号时仍校验模型价格；网关每次请求的缺价保护继续生效。回归必须包含已有未定价账号模型的完整编辑提交，并同时验证真正变更配置仍在写入前被拒绝。

## 预告与生效（2026-12-12）

- 目标倍率低于当前分组默认倍率时，立即降价并发送已生效提醒；已有降价计划在下一次检查立即生效，原涨价计划变成降价时也不继续等待。当前默认倍率严格低于最高含手续费启用账号成本时，涨价仍立即生效。盈亏持平不算亏本；此处沿用已保存的成本配置，并非供应商真实账单核验。
- 其余涨价先持久化待生效计划，机器人下次轮询立即发送预告（默认每 30 秒检查，不额外排队）。30 分钟从计划创建时计时，到期后下一次每分钟检查才修改实际倍率，并再发已生效提醒。通知故障会重试，但不暂停应用的生效时钟；预告送达和生效时点可能相差一次轮询。
- 重启或重复检查不重置同一计划。延迟涨价的目标改变时重新给出完整 30 分钟并重新预告；等待期间变成亏本或降价则立即生效。目标恢复为当前倍率、关闭自动调整、无启用账号或成本无效时取消待生效计划，机器人通知取消。
- 待生效只写计划表，不修改分组售价、更新时间或计费缓存。实际生效才在同一事务提交售价、调度缓存、鉴权缓存和生效标记。关闭自动调价的手工改价不受延迟约束。
- 群提醒由私有工作台的 qqbot/src/rate-change.js 消费只读接口 /api/v1/qq-bot/group-rates。该接口新增可选 auto_rate_change，只有旧价、新价、计划时间、生效时间和是否立即生效，不包含账号或成本。机器人保留本地去重状态，每个通知群分别记录成功结果。
- 此规则只修改分组默认倍率，用户专属倍率、高峰叠加及独立媒体定价不参与本次亏本判断。自动调价后，这些独立计价规则仍按原合同运行。

自动计算只更新分组默认 `rate_multiplier`，用户专属倍率、高峰叠加规则和独立媒体定价沿用原规则。售价变化、调度缓存 outbox 和既有鉴权缓存失效 outbox 在同一事务提交；正常无变化的检查不改更新时间，也不重复发事件。多实例按分组 ID 排序锁定，管理员关闭开关与自动任务串行处理。日志事件为 `group_auto_rate_updated`，仅记录分组 ID 和旧、新、最高账号倍率。

## 实现入口

- `backend/internal/service/group_auto_rate.go`：配置校验、保存后计算、控制实例定时任务。
- `backend/internal/repository/group_auto_rate.go`：成本聚合、向上舍入、事务与缓存事件。
- `backend/migrations/262_group_auto_rate.sql`：新增默认关闭的开关，现有分组价格保持原值。
- `frontend/src/views/admin/GroupsView.vue`：创建、编辑、只读倍率及列表自动标记。

新增迁移 backend/migrations/265_group_auto_rate_notice.sql 持久化待生效计划和最后一次生效标记，迁移不改变现有价格。

## 本地验收

使用已安装的 PostgreSQL 工具运行独立测试，不连接业务数据库：

```bash
GROUP_AUTO_RATE_PG_BIN=/path/to/postgresql/bin bash ops/group-auto-rate/test-postgres.sh
```

脚本创建专属本地数据库，执行正式迁移和真实仓储读写，最后停止并删除该测试集群。测试数据库名必须以 `sub2api_group_auto_rate_test` 开头；测试只使用明确提供的 DSN，默认跳过。

Unix socket 使用 `/tmp` 下的短路径。macOS 的默认 `TMPDIR` 加长目录名可能超过 Unix socket 的 103 字节限制，表现为 `pg_ctl` 启动失败；脚本在启动失败时保留日志到输出，再清理测试目录。

```bash
cd backend
go generate ./ent
go generate ./cmd/server
go test -tags unit ./internal/service ./internal/handler/admin ./internal/handler/dto ./cmd/server -run 'Test.*Group|Test.*Profit|Test.*Cleanup' -count=1
go test -tags unit ./internal/service -run 'TestAdminGroupUnchangedBillingConfigurationCanSaveAutoRate|TestAdminGroupPricingValidationFollowsConfigurationChanges|TestAdminModelPricingAdmissionBeforeWrites' -count=1
go test -race ./internal/service -run '^TestGroupAutoRate' -count=1
cd ../frontend
pnpm exec vitest run src/views/admin/__tests__/GroupsView.autoRate.spec.ts src/views/admin/__tests__/groupsProfitControl.spec.ts
pnpm run build
```

`go.sum` 包含 Wire 工具依赖 `github.com/google/subcommands v1.2.0` 的校验和，首次检出即可用原 `go generate ./cmd/server` 入口生成。
