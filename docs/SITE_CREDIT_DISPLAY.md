# 站内 coins 金额展示

站内余额、用量、额度、返利、奖励和模型展示价使用小写后缀 `coins`，数字与单位之间保留一个空格，例如 `5.00 coins`。沿用原有数值、计费倍率和展示精度，不执行汇率转换。

通用金额入口是 `frontend/src/utils/coin.ts` 的 `formatCoin`。模型广场使用 `components/customModelPlaza/format.ts` 的 `displayPrice`，保留最多十位小数；空价格显示 `—`，明确的零价显示 `0.00 coins`。渠道价格与用量单价分别沿用 `utils/pricing.ts`、`utils/usagePricing.ts` 的精度和缩放规则。

支付通道收取的实际金额继续按订单币种展示，入口是 `components/payment/currency.ts`。同一订单的到账余额和余额退款使用 coins。支付参数、币种代码和现有含 `usd` 的 API 字段沿用原合同。

余额和额度邮件模板位于 `backend/internal/service/balance_notify_service.go`。QQ 活动的新文案使用 coins；旧数据库内固定 `2` 额度的美元标签通过 `coinBindingDisplay` 在读取时转换，不改活动配置或奖励金额。

## 修改和验证

金额单位变更应定位模板文字、翻译值和格式化函数。`$1`、`$2` 是 PostgreSQL 参数，`${value}` 是 JavaScript 插值，`$HOME` 是命令示例；这些内容保留原语法。Go 源码批量修改按语法树区分展示字符串和 SQL，不对整个文件替换 `$` 后的数字。

检查零值、负数、小额、长小数、未配置价格和真实支付币种。金额展示的变更还需比对修改前后的 SQL 字面量及参数序列；Go 包测试跳过数据库用例时，不能据此认定 SQL 已验证。

模型广场的系列和上架状态通过 `/api/v1/admin/custom-model-plaza` 管理；公开列表读取 `/api/v1/custom-model-plaza`。修改展示系列不影响渠道、账号、路由或计费目录。
