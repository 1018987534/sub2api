# 手动维护上游供应商

管理员从「上游供应商」维护网关地址、充值链接、备注与手工余额。
在供应商下新增 Key 时只需填写 Key、模型类型、本地分组和账号参数，
后端从供应商记录取得网关地址，创建普通本地 API Key 账号。

## 使用规则

- 主列表只显示已关联的本地账号，不访问或导入供应商侧的 Key。
- 「关联已有账号」只提供使用本供应商已配置网关、尚未关联供应商的本地 Key；根地址和对应 `/v1` 地址可匹配，实际账号地址不变。
- 同一供应商可以配置主网关和最多 16 个备用网关。新增 Key 可选具体网关，服务端验证该地址属于供应商配置。
- 「合并供应商」把来源账号关联与网关转到目标，来源元数据保留为归档；保留目标余额、名称、备注和充值链接，原账号的凭证、分组、倍率、模型及调度不变。相同合并请求可重试，失败整体回滚。
- 供应商数量由业务身份决定；多个域名、子域名或 API 路径不自动代表多家供应商，特别是用户已确认同一供应商时。
- 列表按模型类型筛选，可与账号或分组搜索叠加，并显示筛选后数量。
- 账号操作复用账号管理的连接测试、定时测试、统计、复制、恢复状态和重置额度；本地调度开关、编辑、解除关联与删除直接可用，删除前确认。
- 模型类型先选，分组按类型筛选；供应商关联的 Key 默认自动跟随上游模型，GPT / Claude 开启透传。
- 余额和倍率手动维护；此流程不登录供应商、不创建上游 Key、不自动探测倍率。
- 「自动跟随上游」开关立即保存。开启后，客户端每次获取模型列表都用账号已保存的 Key、地址和代理实时查询上游，不再等待定时同步。适用于 OpenAI、Anthropic、Gemini、Grok、Kimi、智谱、DeepSeek 和 MiniMax 的 API Key 账号，不限于 Gemini。
- 跟随开启时不显示「立即同步」按钮；关闭后仍可使用它手动保存白名单。普通的「同步上游支持的模型」只向编辑表单追加模型。
- 自动跟随移除下架的白名单项，加入新模型，并保留显式自定义映射。超时、错误或空列表保留原模型，显示最近失败状态。
- 单账号可显式关闭自动跟随，关闭后再手动编辑模型。解除供应商关联后，未设置独立开关的账号不再自动同步。
- 编辑和启停复用现有账号功能。Key 的更新在现有账号编辑窗完成。
- 供应商改地址只影响之后新增的账号；已有账号可在编辑窗单独修改。
- 解除关联保留账号、分组和调度状态。供应商下仍有账号时拒绝删除供应商。

## 代码边界

- 独立表：迁移 `259_manual_upstream_suppliers.sql`。
- 迁移 `261_manual_upstream_supplier_gateways.sql` 只扩展供应商小表的 `gateway_urls` 和 `merged_into_id`，不改账号凭证和历史用量。
- 独立处理器：`internal/handler/admin/upstream_supplier_handler.go`。
- 独立路由：`internal/server/routes/upstream_suppliers.go`，只接受管理员 JWT 登录会话。
- 账号关联：`accounts.extra.manual_supplier_id`，不改变原账号 schema、凭证或调度流程。
- 原账号更新只增加该关联字段的保留规则，避免编辑窗旧快照覆盖或恢复已解除的关联。
- 自动跟随配置：`accounts.extra.upstream_model_sync_enabled`；缺省时按供应商关联启用。最近结果放在 `upstream_model_sync`，无新增迁移。
- `AccountModelSyncService` 在模型列表请求中按需运行，各服务节点均可查询；生产装配不启动定时轮询。同一账号的重叠查询合并，实时查询全实例最多并行 4 个，每轮最多等 5 秒；失败或未完成保留已有模型。手动同步保留原 30 秒超时。
- 普通 `/v1/models`、组合分组、Gemini 原生列表、OpenAI/Codex 模型目录和批量生图模型目录都使用同一查询与保存机制；先限制账号所属分组及平台，再拉取并重新检查已提交配置。分组白名单、固定 Codex 目录、自定义映射、批量图片价格准入和未定价拒绝规则不变。
- 查询成功后同步更新调度白名单并使模型目录缓存失效，确保新模型不仅能展示，也能被路由；顺序查询不会复用旧列表缓存。没有模型列表能力的账号类型保持原有规则，不伪装成实时查询。
- 保存时比对账号类型、平台、完整凭证、代理 ID、关联、开关及前次结果；变化时拒绝旧请求。模型更新和调度通知在同一事务提交。
- 通用账号编辑在行锁下保留最新关联、开关及同步结果；自动跟随开启时也保留最新模型，防止旧编辑窗覆盖。
- `PUT /api/v1/admin/accounts/:id/models/auto-sync` 接受 `{ "enabled": true/false }`；`POST /api/v1/admin/accounts/:id/models/sync` 立即同步。两者返回更新后的账号。
- 前端独立页面与表单组件；原有组件只添加菜单、路由、语言包和依赖装配入口。

## 验证

在 backend 运行 `go test ./internal/handler/admin ./internal/server/routes ./internal/server/middleware`，
以及 `go test ./internal/service -run TestUpdateAccountPreservesCurrentManualSupplierAssociation`。
在 frontend 运行 `pnpm run build`。

自动跟随定向验证：

```sh
cd backend
go test ./internal/service -run 'TestLiveUpstreamModels|TestAutomaticModelSync|TestAccountModelSync'
cd ../frontend
pnpm exec vitest run src/components/account/__tests__/AccountModelSyncControls.spec.ts
```

已安装 PostgreSQL 18 的开发机可在仓库根运行
`bash ops/manual-upstream-suppliers/test-model-sync-postgres.sh`。
脚本启动仅监听临时 Unix socket 的独立数据库，执行正式迁移并验证并发保护、失败保留、旧编辑窗和调度事务，结束后清理。
同时验证供应商合并、重复请求、错误回滚、备用网关匹配及新增 Key 使用选定地址。
可通过 `MODEL_SYNC_PG_BIN` 指定 PostgreSQL 工具目录；不访问业务数据库。

Wire 生成工具用独立固定版本执行：在 `backend/cmd/server` 运行
`go run github.com/google/wire/cmd/wire@v0.7.0`，避免普通 `go generate` 缺工具间接依赖的校验和。

使用隔离的本地数据库检查供应商增改删、Key 自动使用供应商 URL、模型类型及分组、
账号编辑与启停、已有账号关联与解除。普通用户和未登录请求必须被拒绝。
页面验证覆盖正常宽屏及窄屏，确认操作按钮完整可见、只有表格横向滚动。

## 发布检查

单主控发布不能在应用启动时重写历史用量大表。迁移 258 的倍率精度升级
改为移除 NUMERIC 的精度约束；迁移 260 统一已经执行过原 258 的环境。
仅对原 258 的精确校验和保留兼容规则，其他未知校验和仍拒绝启动。
数据库回归必须验证表、普通索引和包含倍率的覆盖索引的
`pg_relation_filenode` 不变，且 0.004072 等小倍率能够精确保留。
不能仅延长发布等待时间，也不能手工改迁移记录跳过 SQL。
