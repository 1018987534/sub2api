# 手动维护上游供应商

管理员从「上游供应商」维护网关地址、充值链接、备注与手工余额。
在供应商下新增 Key 时只需填写 Key、模型类型、本地分组和账号参数，
后端从供应商记录取得网关地址，创建普通本地 API Key 账号。

## 使用规则

- 主列表只显示已关联的本地账号，不访问或导入供应商侧的 Key。
- 「关联已有账号」只提供使用同一网关地址、尚未关联供应商的本地 Key。
- 模型类型先选，分组按类型筛选；默认模型限制为空，GPT / Claude 开启透传。
- 余额和倍率手动维护；此流程不登录供应商、不创建上游 Key、不自动探测倍率。
- 编辑和启停复用现有账号功能。Key 的更新在现有账号编辑窗完成。
- 供应商改地址只影响之后新增的账号；已有账号可在编辑窗单独修改。
- 解除关联保留账号、分组和调度状态。供应商下仍有账号时拒绝删除供应商。

## 代码边界

- 独立表：迁移 `259_manual_upstream_suppliers.sql`。
- 独立处理器：`internal/handler/admin/upstream_supplier_handler.go`。
- 独立路由：`internal/server/routes/upstream_suppliers.go`，只接受管理员 JWT 登录会话。
- 账号关联：`accounts.extra.manual_supplier_id`，不改变原账号 schema、凭证或调度流程。
- 原账号更新只增加该关联字段的保留规则，避免编辑窗旧快照覆盖或恢复已解除的关联。
- 前端独立页面与表单组件；原有组件只添加菜单、路由、语言包和依赖装配入口。

## 验证

在 backend 运行 `go test ./internal/handler/admin ./internal/server/routes ./internal/server/middleware`，
以及 `go test ./internal/service -run TestUpdateAccountPreservesCurrentManualSupplierAssociation`。
在 frontend 运行 `pnpm run build`。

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
