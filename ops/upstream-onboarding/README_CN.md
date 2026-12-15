# 上游接入与模型广场价格绑定

## 两阶段

1. 用户说“接入这个 Key”：精确核对上游账号与 Key，完整发现模型、逐模型非流/SSE实测、取输入/输出价、Decimal核账，报告后等用户审阅。
2. 用户指定本站分组：API复用用户指定的已有账号；仅缺少时查重建组/账号，绑定供应商，先停调度；模型白名单与全局价库绑定，端到端核账通过再启用。没有分组确认不提前创建。

优先CLI/HTTP及已有脚本；必要网页按全局browser-protocol-first使用本设备独立托管profile，绑定owner、精确tabId和expectedUrl，不接管真实Chrome登录态。会话复用 `../daily-report/upstream.mjs` 的精确账号加密缓存；密钥只在内存和 curl stdin 中使用。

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

模型广场已恢复为参考展示，不能启用全局收费所有权。实际报价继续官方解析：分组、渠道覆盖优先于目录。
基础价与阶梯走官方目录、fallback_file、override_file；保留的服务档倍率及12h写入价在加载层扩展。
旧接管卡迁移见 ../pricing-extensions/README_CN.md；禁止直接删卡并让现有报价漂移。
本次不批量改分组、账号倍率及已有开关。覆盖价格有冲突先列差异由用户确认。

## 阶段2接口顺序

使用全局 sub2api-admin 的原管理 CLI 或原API：

1. GET `/admin/groups/all`、`/admin/accounts` 与渠道配置查重；广场只作展示核对。
2. 检查阶段1报告、用户确认分组和官方定价扩展部署状态；未发布不得用旧服务冒充已支持。
3. POST `/admin/groups` 创建用户确认的新组，`long_context_pricing_enabled:false`，
   已有组通过 `model_allowlist` 绑定已实测精确SKU，价格走目标分组或渠道的官方覆盖接口；平价用分组，任意区间用渠道。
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


## 多协议官Key与全部型号（2026-12-16用户确认）

- 同类多协议中转使用自适应，api_protocol=adaptive，按上游实际填写api_base_urls；MDKJ三个协议端点均https://mdkj.lol/v1，account_mode=payg。新账号并发9999，已有用户手动设置先读回保留，不用旧创建脚本改回chat或5/10，不批量改无关账号。
- 完整目录逐项验收，不只测两个文本型号。DeepSeek文本型号走Chat/Responses/Messages；search、fetch、ocr、tts、asr走原生POST /v1/tools/相应名称。JSON字段分别query、url、text；OCR和ASR为multipart文件，不伪装成聊天。
- 工具价格卡虽然存billing_mode=per_request，单位分别为search/fetch每次、OCR每页、TTS每Unicode字符、ASR每向上取整秒。实际单位由OCR page_count、TTS请求原文字符数、ASR duration_ms上取整推导；HTTP错误不计成功费，结果未知不自动换号重放。上游OCR响应里的诊断Token不作为其页计费账单的Token桶。
- 原生工具使用现有鉴权、用户/账号并发、分组模型白名单、渠道解析、内容审查和异步强制记账。缺少显式工具单位价时在上游调用前拒绝，仅限定这五个新端点，不改变全局缺价策略。billing_tier保存requests:N/pages:N/characters:N/seconds:N，基础费用仍走CalculateCostUnified，账号和用户倍率各自保留。
- bill-pair可提供unit_billing={unit,units,price}，严格复算单位总费并核对本地billing_tier；此时不能用token费分项和冒充工具总费。别名只接受model_relation的requested/sent/response/billed与原始两边账单观测一致的明确映射，默认仍要求同名；不改写账单凑匹配。
