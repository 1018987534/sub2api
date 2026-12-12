# 上游接入与模型广场价格绑定

## 两阶段

1. 用户说“接入这个 Key”：精确核对上游账号与 Key，完整发现模型、逐模型非流/SSE实测、取输入/输出价、Decimal核账，报告后等用户审阅。
2. 用户指定本站分组：API复用用户指定的已有账号；仅缺少时查重建组/账号，绑定供应商，先停调度；模型白名单与全局价库绑定，端到端核账通过再启用。没有分组确认不提前创建。

全程接口/脚本，不点击网页、不读取 Chrome 登录态。会话复用 `../daily-report/upstream.mjs` 的精确账号加密缓存；密钥只在内存和 curl stdin 中使用。

## 当前执行器

配置从 stdin 传入，字段为 `origin,account,key_name,group_name`，不含秘密。示例使用虚构账号，不能直接写生产：

~~~sh
printf '%s' '{"origin":"https://upstream.example","account":"ACCOUNT","key_name":"KEY_NAME","group_name":"GROUP_NAME"}' \
  | node ops/upstream-onboarding/discover.mjs /ABSOLUTE_REPORT/inventory.json

# 不带 --execute 只输出测试计划；已存在 output 时拒绝重跑付费请求。
printf '%s' 'CONFIG_JSON' | node ops/upstream-onboarding/probe.mjs
printf '%s' 'CONFIG_JSON' | node ops/upstream-onboarding/probe.mjs --execute --output=/ABSOLUTE_REPORT/probe.json

python3 ops/upstream-onboarding/catalog.py --output /ABSOLUTE_REPORT/analysis.json evidence /ABSOLUTE_REPORT/probe.json
python3 ops/upstream-onboarding/catalog.py diff /BEFORE/plaza.json /AFTER/plaza.json
python3 ops/upstream-onboarding/catalog.py align /ABSOLUTE/alignment.json
python3 ops/upstream-onboarding/catalog.py bill-pair /ABSOLUTE/bill-pair.json
~~~

`diff` 不写价库，有输入/输出、缓存或报价档位变化退出3并要求用户确认。`align` 不一致或缺输入/输出价退出4。
`alignment.json` 结构为 `{"upstream":{"input":"4","output":"16"},"plaza":{"input":"4","output":"16"}}`。
核价只比较基础价；旧输入可带 `multiplier`，该字段忽略。用户倍率不参与对齐，不反推、不覆盖。
采购币种须先核对一致；不把上游积分、本站coins、实际充值法币自行换算。

单模型最多2次请求、每次最多128输出Token。可观察费用超过0.05上游账面单位即停；这是事后停止线，
不是供应商硬支出上限。没有报价时只作有界小实验，不运行长上下文或缓存付费探测。
失败不盲重发，断点先读已写结果；目录模型不适配时明确未测，不静默过滤。

## 统一价库：按运行版本确认绑定

旧 `custom-model-plaza` 记录仍兼容展示价。明确启用 `billing_enabled:true` 的新 token SKU
从同一模型广场记录直接计费；优先于该SKU的组/渠道基础价覆盖，不维护影子价格表。
这是逐SKU迁移入口，不是已把老分组全量迁移。模型广场读取失败时不退回其他价格冒险扣费。

本次DeepSeek SKU：一个平价档，基础输入4/输出16、缓存读取0.4每百万Token；写入0。
缓存逐项按精确上游报价；GPT订阅账号默认以Sub2API官方远端实际用量解析和计费路径为准，不能把厂商API报价当订阅账单。
无写入Token就无写入费，若上游明确返回写入则保留远端原有计费；保留长上下文豁免，不另设GPT或全站缓存清零规则。
缓存无命中意味着未测出单价，不能填0；用户确认价与实测价分开。缺失缓存字段继承精确上游报价，仍未知则保持未知，不能静默启用零价。

API 配置（单位为每百万Token，下面只是虚构SKU示例）：

~~~json
{
  "id": "pilot-text-sku", "family": "pilot", "hidden": false,
  "billing_enabled": true, "context_limits": [],
  "fast_multiplier": 1, "flex_multiplier": 1, "ultrafast_multiplier": 1,
  "tiers": [{"min_tokens": 0, "max_tokens": 0, "input": 4, "output": 16, "cache_read": 0.4, "cache_write": 0, "cache_write_1h": 0, "cache_write_12h": 0}]
}
~~~

通过 `POST /api/v1/admin/custom-model-plaza` 新增（已有用PUT）；先读取实际运行版本确认支持
`billing_enabled`。回读缓存读写报价、上下文档、服务档配置和基础价。删除已绑定价卡会被拒绝，须明确关闭绑定。
服务档倍率必须明确配置，避免把模型名中的“ultrafast”再重复乘一次。
工具/音频/图片/视频独立计费不属于本次 token 绑定实现，不能宣称已全类型统一。

官方升级只改变参考源；固定价卡不随之漂移。升级前后运行价格差异检查，输入/输出冲突先问用户是否覆盖。
旧编辑客户端省略 ownership/multiplier 字段时保留原值，不能无意关闭绑定。旧分组、旧价卡、历史账单不自动改写。

## 阶段2接口顺序

使用全局 sub2api-admin 的原管理 CLI 或原API：

1. GET `/admin/groups/all`、`/admin/accounts`、`/admin/custom-model-plaza` 查重。
2. 检查阶段1报告、用户确认分组和全局价绑定部署状态；未发布不得用旧服务冒充已支持。
3. POST `/admin/groups` 创建用户确认的新组，`long_context_pricing_enabled:false`，
   已有组通过 `model_allowlist` 绑定已实测精确SKU，价格直接引用广场；不要复制第二份组价。
   基础价不乘任何倍率，账号与分组倍率由用户维护，写请求省略倍率字段并验证不变。
4. 已有账号先GET并PUT必要字段，不重复创建、不切换已确认网关；新账号才POST `/admin/accounts` 创建账号，`type:apikey`，凭据含 `base_url/api_key/model_mapping`，
   `group_ids:[]` 先不接入正式组；供应商用已确认 `extra.manual_supplier_id`。
   保留已有自动跟随和显式别名；用分组白名单限制实测型号，不存自动目录或身份映射。
5. 将新账号 `schedulable:false`，读回后再绑定 `group_ids:[TARGET_GROUP_ID]`。
   创建后超时先按精确名称/来源查重，结果不明不重发POST。
6. 用管理员真实测试入口及本站仅站主可用的定向Key做同输入小样本验证，精确请求号关联上游账单。
   基础单价和用量逐项复算，不能拿倍率差调整基础价。已有账号保持原调度；新账号验证后按授权开启。

每次接入必须经过本站目标账号的真实请求与上游账单对比；配置读回或直测上游不算通过。
先核实上游响应中的请求标识头，必要时配置账号extra.upstream_request_id_header采集。
Sub2API默认X-Client-Request-ID响应值对应账单client:前缀；传入同名头不保证沿用。
只按请求号精确关联，不能用时间和Token猜。定向Key临时绑组及调度开关必须在finally恢复并读回。
已有停调度账号仍恢复停调度。缓存无命中只记未测出，长上下文豁免保留。

bill-pair输入包含local/upstream原始账单、expected精确范围和prices基础报价。
expected字段为account_id/group_id/api_key_id/upstream_api_key_id/upstream_group_id/model；
prices字段为input/output/cache_read/cache_write，单位每百万Token；零缓存用量不据此推断零价。
对于已核实的Sub2API响应头协议，upstream_id_scheme指定sub2api-client；其它协议默认完整ID相等。
local.upstream_request_id必须精确对应upstream.request_id；模型、账号、Key、分组均匹配，
Token与费用逐项相同、报价复算差额均为0才退出0，否则退出4。实付及倍率只保留为独立事实。

具体字段以当前生产handler和GET返回为准，不为验收直接写库、绕过来源保护或重启生产。
实际配置结果写回所属任务记录；接口读回、连通实测与真实客户账单分别表述。

## 验证

~~~sh
node --test ops/upstream-onboarding/test_probe.mjs
python3 -B -m unittest discover -s ops/upstream-onboarding -p 'test_*.py' -v
cd backend
CGO_ENABLED=0 go test -tags unit ./internal/service -run 'Test(Plaza|CustomModelPlaza|ModelPlaza)' -count=1
~~~

技能原件在所属项目 `.agents/skills/sub2api-upstream-onboarding`、`sub2api-upstream-probe`、
`sub2api-pricing-catalog`。`ops/upstream-onboarding/skills` 是Git交付包，保留原件标记并核对摘要；
项目任务、报告和知识库仍使用原有项目目录，不复制凭据和设备会话。
