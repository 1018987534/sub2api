# 分组自动停用

管理端创建/编辑直接绑定账号的分组时可开启“无可用账号时自动停用”，默认关闭。组合分组不直接绑定账号，因此不提供此开关。设置独立于自动倍率、利润过滤与账号探测，不改变价格、账号状态或账号绑定。

## 检测与状态

- 开启后立即进行首次调度状态检查；可用时下一次检查为 2 小时后。
- 若全部账号不可调度，持久化失败次数并在 10 秒后复查；连续 3 次失败才将分组从 active 改为 inactive。
- 其中一次出现可用账号，即清零连续失败次数并恢复 2 小时检查周期。未到时间的 worker 调用不计失败。
- 账号恢复后绝不自动启用分组，必须管理员人工开启。关闭开关或人工重新开启分组会重置检测周期。
- 账号查询、数据库或事务失败不是账号不可用，不计入确认次数，也不发布缓存变更。

检查复用 Account.IsSchedulable 的状态、调度开关、过期自动暂停、全账号限流、过载、临时冷却和账号配额，并遵守平台、混合调度、OAuth/隐私要求。仅检查调度状态，不发送收费推理探针，不将单一模型错误、单个用户限制或瞬时并发占满判为全组不可用；上游尚未反馈到账号状态的故障不在此检查范围内。

## 运行与一致性

GroupAutoDisableService 独立于自动调价，每 10 秒扫描到期分组；每组的下次检查时间和连续失败次数存于数据库。只由活动 control 启动，通过 releasecontrol.Start 延迟候选职责，gateway 和被动候选不重复运行。检查周期精度受 worker 扫描与实际查询耗时影响。

按分组 ID 顺序取 FOR NO KEY UPDATE 锁，锁后读取账号；并行检查不会缩短复查窗口。停用、鉴权失效 outbox 与调度 outbox 同事务提交，提交失败整体回滚；只对已提交的停用做进程内鉴权缓存失效。不持有账号锁，避免与账号绑定操作锁顺序反转。

迁移 268 只给 groups 增加默认 false 的开关、默认 0 的失败计数和可空下次时间；常量默认值为元数据变更，旧程序忽略新列。生产先通过同提交的标准 ApplyMigrations 执行已审查的新增迁移，再启动候选；不放宽候选迁移校验、不手改迁移校验和，不备份/重启数据服务。程序回退保留兼容新增列，不自动恢复分组状态。

## 回归入口

使用仅本机、名称前缀 sub2api_group_auto_rate_test 的一次性 PostgreSQL，传入 SUB2API_GROUP_AUTO_RATE_TEST_DSN：

    cd backend
    go test -tags unit ./internal/service ./internal/repository ./internal/handler/dto ./cmd/server -run 'Test(GroupAutoDisable|AdminGroupAutoDisable|ProvideCleanup)' -count=1 -v

前端实际挂载并验证创建默认值、编辑回填、关闭提交及无关编辑保留：

    cd frontend
    pnpm exec vitest run src/views/admin/__tests__/GroupsView.autoDisable.spec.ts
