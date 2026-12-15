# 分组自动停用

管理端创建/编辑直接绑定账号的分组可开启“无可用账号时自动停用”，默认关闭。组合分组不直接绑定账号，不提供此开关。只自动停止，不自动恢复，不改价格或账号绑定。

## 检测与状态

- 保存不等待网络；开启后由后台首次检查，正常每 2 小时检查一次。
- 先按账号状态筛选，再发送少量真实上游文本请求，会产生少量上游用量。沿用原生平台、模型映射、代理、身份和流解析。找到任一真实成功且有文本的完整响应即认为该轮成功。
- 全部账号不可调度或全部真实探测失败：10 秒后复查，连续 3 轮失败才将 active 改为 inactive。任一成功清零失败次数，恢复 2 小时周期。
- 账号恢复后绝不自动启用分组。人工重新启用分组或切换监控开关会重置检测周期。
- 本地配置/鉴权准备失败、无安全文本模型、数据库错误或取消不会冒充上游失败；不累计不可用确认。无结论的探测保留分组状态，2 小时后重试。
- 每账号最多尝试 3 个已配置文本模型、共用 30 秒上限；优先分组默认/允许模型、账号映射、平台默认。跳过媒体/通配符模型。图片等非文本专用分组没有安全文本模型时不自动停用。
- 自适应协议账号用文本 Chat Completions 探测，而不是逐一审计全部协议。此功能验证基本可用性，不保证所有模型/接口可用。
- 探测不清账号错误或冷却，不回写手工测试的账号状态/能力元数据；常规 OAuth token 续期仍沿用现有授权组件。

准入遵守 Account.IsSchedulable 的状态、调度开关、过期自动暂停、全账号限流、过载、临时冷却和账号配额，以及平台、混合调度、OAuth/隐私要求。不把单个用户限制或瞬时并发占满直接判为全组不可用。

## 运行与一致性

每 10 秒扫描到期分组，一批最多 4 组并行；下次检查与失败次数持久化。只在活动 control 启动，经 releasecontrol.Start 延迟候选职责；gateway、被动候选不重复探测。

短事务以 FOR NO KEY UPDATE SKIP LOCKED 领取 5 分钟租约，提交后再做网络请求，不在 HTTP 期间持锁。结果按租约、分组更新时间、账号池版本进行比较写入；中途编辑/解绑/换号使旧结果失效，10 秒后重新检查。并行调用和过期结果不能加速连续失败。停用、鉴权 outbox 与调度 outbox 同事务提交，失败整体回滚；仅已提交停用触发进程内鉴权失效。

迁移 268 仅增默认 false 开关、默认 0 计数、可空下次时间；旧程序忽略新列。生产通过同提交标准 ApplyMigrations 执行已审查迁移，再平滑 stage/switch/finish；不放宽候选迁移校验、不手改 checksum、不自动备份或重启数据容器。程序回退保留兼容新增列，不自动恢复分组状态。

## 回归入口

仅使用名称前缀 sub2api_group_auto_rate_test 的一次性本机 PostgreSQL，设置 SUB2API_GROUP_AUTO_RATE_TEST_DSN 后：

    cd backend
    go test -tags unit ./internal/service ./internal/repository ./internal/handler/dto ./cmd/server -run 'Test(GroupAutoDisable|AdminGroupAutoDisable|ProvideCleanup)' -count=1 -v

包含真实本机 HTTP、完整文本/空 200/中断流/401/429/503、不回写账号、取消、租约/CAS/过期结果、事务失败、默认关闭和不自动恢复。前端实际挂载表单：

    cd frontend
    pnpm exec vitest run src/views/admin/__tests__/GroupsView.autoDisable.spec.ts
