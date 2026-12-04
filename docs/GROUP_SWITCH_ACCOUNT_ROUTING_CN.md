# 会话切组优先换号

同一用户、同一会话从 A 分组切到 B 分组时，调度先临时排除最近实际准入的账号。在 B 组没有其他合格候选时，恢复原候选范围继续调度。用户切回 A 时，比较的是最近一次 B 组的账号，也会避开 A 组残留的同账号粘性绑定。分组成员关系与账号池本身不变。

## 实现与边界

- `group_switch_session.go` 统一处理避让和回退。共享 Gateway 的直接选号、负载调度，以及 OpenAI 普通/高级调度共用这条规则。内层选号不再重复应用同一策略。
- Redis 的 `session_last_route:v1` 保存认证用户 ID、会话哈希对应的最近分组和准入账号，TTL 为一小时。缓存按用户和入口会话命名空间隔离，不用客户端自报的用户 ID。没有历史、无法识别稳定会话或缓存不可用时沿用普通调度；历史从部署后的首次准入建立。
- 历史只在 `BindStickySessionAfterProfitAdmission` 终检通过后记录。按请求开始时间比较并原子写入，旧请求延迟准入不会覆盖较新请求的记录。
- 新增排除项仅用于本次优先尝试。回退保留调用方原有的失败账号排除、分组归属、模型、配额、隐私及利润限制。先在健康代理范围内完成避让和回退，再进入既有代理隔离兜底。
- 选中替代账号后，目标组原有绑定恰好是上一组账号时允许更新；同组利润临时溢出的绑定保留语义不变。
- `previous_response_id` 续链只有在调用方声明上下文可迁移时参与换号。WebSocket 复用已有首包工具上下文检查及 response ID 剥离流程；不可迁移续链保留原行为。已建立的 WebSocket 在同一连接中继续使用已选账号，新连接重新鉴权和选号。
- 专用图片选号不启用这条对话策略。没有显式会话 ID 的客户端继续沿用既有内容会话摘要，其识别精度与原粘性规则一致。

## 回归入口

```sh
cd backend
go test -tags unit ./internal/service ./internal/repository -run 'Test(GroupSwitch|OpenAIGroupSwitch|GatewayGroupSwitch|GatewaySessionLastRoute)' -count=1
```

覆盖重合池的前后对照、切回旧组、同组连续请求、单个可用账号、已有失败排除、禁用账号、利润/代理限制、可迁移与不可迁移 WS 续链、用户与会话隔离、缓存失败、过期和乱序写入。Gateway 测试账号同时填充 `AccountGroups` 和 `GroupIDs`，与完整运行账号对象保持一致；传统路径检查 `AccountGroups`，OpenAI 路径兼容两种成员元数据。
