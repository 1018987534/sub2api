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
- 模型开关立即保存。GPT 显示「定时同步模型」：每5分钟保存最新成功目录，选号和模型兜底都按实际出站型号检查该目录；首次成功后参与调度，失败或空结果保留原成功目录。管理员可以立即同步，普通客户端列表读取已同步结果。
- 其他平台继续「自动跟随上游」：本地不保存目录，客户端每次获取列表实时查询；允许未列出的型号参与调度。已有自定义别名按实际转发规则保留，分组鉴权、价格准入、利润与并发保护仍然生效。
- 适用于 OpenAI、Anthropic、Gemini、Grok、Kimi、智谱、DeepSeek、MiniMax 的 API Key。新建支持账号的表单默认开启且不提交模型清单；API 创建未配置模型清单时默认开启，明确手动配置仍可关闭。
- 其他平台跟随开启时不展示本地模型数量或旧查询状态，关闭后可手动维护白名单。GPT定时同步显示数量与最近状态，开启时也可以立即同步。
- GPT 超时、错误或空列表保留上次成功目录；更换密钥、地址或代理后不能使用原目录作为支持依据。其他平台查询失败不回填旧目录。均不回退到固定平台清单，不改变账号健康、调度状态或额度。
- 单账号可显式关闭自动跟随。历史未设置开关的供应商账号仍按关联启用，明确 false 优先。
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
- 自动模式配置：accounts.extra.upstream_model_sync_enabled。GPT 的目录与状态保存在extra.upstream_model_sync.scheduled_catalog，绑定密钥、地址与代理；只在管理员状态返回数量与时间，不输出内部目录或绑定值。其他平台目录只在请求内存中组装，每轮最多5秒、最多4路，不写库。
- 普通 /v1/models、组合分组、OpenAI/Codex 与批量生图对GPT读取已同步目录；其他自动平台继续共用无状态发现。非自动账号、固定Codex目录和OAuth保留原合同。
- 调度投影保留开关与供应商关联；GPT另保留受管同步目录，使缓存态与完整账号按同一目录判断。旧inference_catalog不作为跟随模式的否决条件。组合调度仍按显式别名、平台原生、通配兜底分层，不能冒领已有明确归属。
- 迁移266只清理已跟随 API Key 的一对一自动条目、旧查询快照与旧 allowed_models；自定义别名、显式关闭账号、凭据与业务设置保留。清理与 outbox 通知同事务且可重放；没有业务大表重写。
- 普通编辑允许真正清空手动模型，受管GPT同步目录从当前数据库行保留，不使用编辑窗旧数据覆盖。开启开关清理旧自动状态并通知调度，不覆盖密钥。关闭不会自动建立手动白名单。
- PUT /api/v1/admin/accounts/:id/models/auto-sync 接受 enabled=true/false。POST /api/v1/admin/accounts/:id/models/sync 对GPT自动模式立即刷新目录；其他平台需先关闭跟随才能手动保存，仍返回UPSTREAM_MODEL_SYNC_LIVE。
- 前端独立页面与表单组件；原有组件只添加菜单、路由、语言包和依赖装配入口。

## 验证

在 backend 运行 `go test ./internal/handler/admin ./internal/server/routes ./internal/server/middleware`，
以及 `go test ./internal/service -run TestUpdateAccountPreservesCurrentManualSupplierAssociation`。
在 frontend 运行 `pnpm run build`。

自动跟随定向验证：

```sh
cd backend
go test -tags unit ./internal/service -run 'TestStateless|TestLiveUpstreamModels|TestAutomaticModelSync|TestAccountModelSync'
cd ../frontend
pnpm exec vitest run src/components/account/__tests__/AccountModelSyncControls.spec.ts
```

已安装 PostgreSQL 18 的开发机可在仓库根运行
`bash ops/manual-upstream-suppliers/test-model-sync-postgres.sh`。
脚本启动仅监听临时 Unix socket 的独立数据库，执行正式迁移并验证清空保存、开关清理、手动名单、幂等迁移、并发保护和调度事务，结束后清理。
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
