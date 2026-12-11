# 上游接入与模型广场价格绑定

## 两阶段

1. 用户说“接入这个 Key”：精确核对上游账号与 Key，完整发现模型、逐模型非流/SSE实测、取输入/输出价、Decimal核账，报告后等用户审阅。
2. 用户指定本站分组：API查重建组/账号，绑定供应商，先停调度；模型白名单与全局价库绑定，端到端核账通过再启用。没有分组确认不提前创建。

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
~~~

`diff` 不写价库，有输入/输出价格变化退出3并要求用户确认。`align` 不一致或缺输入/输出价退出4。
`alignment.json` 结构为 `{"upstream":{"input":"2","output":"8"},"plaza":{"input":"2","output":"8"},"multiplier":"1"}`。
采购币种须先核对一致；不把上游积分、本站coins、实际充值法币自行换算。

单模型最多2次请求、每次最多128输出Token。可观察费用超过0.05上游账面单位即停；这是事后停止线，
不是供应商硬支出上限。没有报价时只作有界小实验，不运行长上下文或缓存付费探测。
失败不盲重发，断点先读已写结果；目录模型不适配时明确未测，不静默过滤。

## 统一价库代码：候选实现，尚未生产生效

旧 `custom-model-plaza` 记录仍兼容展示价。明确启用 `billing_enabled:true` 的新 token SKU
从同一模型广场记录直接计费；优先于该SKU的组/渠道基础价覆盖，不维护影子价格表。
这是逐SKU迁移入口，不是已把老分组全量迁移。模型广场读取失败时不退回其他价格冒险扣费。

本站政策：一个平价档，输入/输出明确报价；长上下文无附加费，所有缓存读写免费。
缺缓存证据按无缓存用量处理；不得从“本站免费”倒推“上游免费”。上游缓存实际收费只报告成本差异。
激活时强制单档和缓存价0，不要求完整上游缓存或上下文价目。

API 配置（单位为每百万Token，下面只是虚构SKU示例）：

~~~json
{
  "id": "pilot-text-sku", "family": "pilot", "hidden": false,
  "billing_enabled": true, "context_limits": [],
  "fast_multiplier": 1, "flex_multiplier": 1, "ultrafast_multiplier": 1,
  "tiers": [{"min_tokens": 0, "max_tokens": 0, "input": 2, "output": 8}]
}
~~~

通过 `POST /api/v1/admin/custom-model-plaza` 新增（已有用PUT）；先读取实际运行版本确认支持
`billing_enabled`。回读四个缓存项归零、单档、服务档倍率和基础价。删除已绑定价卡会被拒绝，须明确关闭绑定。
服务档倍率必须明确配置，避免把模型名中的“ultrafast”再重复乘一次。
工具/音频/图片/视频独立计费不属于本次 token 绑定实现，不能宣称已全类型统一。

官方升级只改变参考源；固定价卡不随之漂移。升级前后运行价格差异检查，输入/输出冲突先问用户是否覆盖。
旧编辑客户端省略 ownership/multiplier 字段时保留原值，不能无意关闭绑定。旧分组、旧价卡、历史账单不自动改写。

## 阶段2接口顺序

使用全局 sub2api-admin 的原管理 CLI 或原API：

1. GET `/admin/groups/all`、`/admin/accounts`、`/admin/custom-model-plaza` 查重。
2. 检查阶段1报告、用户确认分组和全局价绑定部署状态；未发布不得用旧服务冒充已支持。
3. POST `/admin/groups` 创建用户确认的新组，`long_context_pricing_enabled:false`，
   `model_pricing` 仅登记已实测模型的绑定/白名单，不再复制不同价。组倍率按所选基础价计算，避免折扣乘两次。
4. POST `/admin/accounts` 创建账号，`type:apikey`，凭据含 `base_url/api_key/model_mapping`，
   `group_ids:[]` 先不接入正式组；供应商用已确认 `extra.manual_supplier_id`。
   显式关闭自动模型扩充 `extra.upstream_model_sync_enabled:false`，防止未测模型自动入池。
5. 将新账号 `schedulable:false`，读回后再绑定 `group_ids:[TARGET_GROUP_ID]`。
   创建后超时先按精确名称/来源查重，结果不明不重发POST。
6. 用管理员真实测试入口及本站仅站主可用的定向Key做同输入小样本验证，精确请求号关联上游账单。
   单价、用量和倍率逐项复算；失败保留停调度。成功读回后才开启调度，保留业务测试记录。

具体字段以当前生产handler和GET返回为准，不为验收直接写库、绕过来源保护或重启生产。
本轮阶段2未执行，不能将以上步骤或测试夹具当生产已完成。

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
