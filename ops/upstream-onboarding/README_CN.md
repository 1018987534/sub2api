# 上游接入与模型广场同步

## 两阶段

1. 用户说“接入这个 Key”：精确核对上游账号与 Key，完整发现模型、逐模型非流/SSE实测、取输入/输出价、Decimal核账，报告后等用户审阅。
2. 用户指定本站分组：API复用用户指定的已有账号；仅缺少时查重建组/账号，绑定供应商，先停调度；模型白名单与全局价库绑定，端到端核账通过再启用，并同步完整目录至模型广场及公开读回。没有分组确认不提前创建。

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
3. POST `/admin/groups` 创建用户确认的新组，`long_context_pricing_enabled:false`、`description:""`（分组简介必须留空），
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


## 接入完成条件：模型广场同步

每次新增上游、型号、别名或价格/单位变化，都必须记录用户实际使用的 /custom-model-plaza。
先完整目录验收，再开放、同步展示、管理及公开读回，最后核对页面可见。已验账样本复用，不重复付费。

plaza.mjs 从目标渠道读实际基础价，要求 verified_models 与渠道完整目录严格相同。
输入JSON只含非敏感作用域：group_id、channel_id、family、verified_models、units。
units按已验工具计量明确指定，例如模型ID对应 { "unit":"pages" } 或
{ "unit":"seconds", "rounding":"ceil" }；不能从通用per_request存储字段猜真实单位。
同型号的普通价和官Key价用group_offers共存。Token价转换为每百万数值，零缓存写入保留，
未知价保持null；time_pricing原样保留全部时段/时区/工作日/excluded_dates，不自动推算节假日。
普通通用价、其它分组展示和实际计费均不改变。当前执行器对特殊intervals拒绝并要求明确支持，不能少录后宣称完成。

~~~sh
# 管理凭据沿已授权密码库流程只进进程环境；先计划，再执行。
node ops/upstream-onboarding/plaza.mjs --output=/ABSOLUTE_REPORT/plaza-plan.json < /PRIVATE/scope.json
node ops/upstream-onboarding/plaza.mjs --execute --output=/ABSOLUTE_REPORT/plaza-result.json < /PRIVATE/scope.json
node --test ops/upstream-onboarding/plaza.test.mjs
~~~

写前保存全量展示快照和逐模型计划；执行按精确ID更新，每次写后读回，超时从已保存结果续接，不盲重建。
最后验证 /api/v1/custom-model-plaza 全目录、基础价、分组、单位、峰谷与排除日期，
确认原通用价及无关展示逐项不变。页面真实可见后回写原任务和报告。


## 全动态 CLI/API：新增模型无需发布

模型ID、品牌系列、展示开关、上下文档位、分组价、峰谷时段、排除日期及工具单位都保存在配置中。
页面每次加载读取公开API；新增型号不要求修改customPlazaSeeds、官方目录或前端源码，不需要重建/重启。
本次升级仅补齐峰谷和工具的通用展示能力，后续新增接入一律动态维护。

~~~sh
node ops/upstream-onboarding/plaza.mjs list
node ops/upstream-onboarding/plaza.mjs get MODEL_ID
# 先输出计划；同一JSON加--execute才写入。--output保存写前值、结果及读回。
node ops/upstream-onboarding/plaza.mjs upsert --output=/ABSOLUTE_REPORT/model-plan.json < /PRIVATE/model.json
node ops/upstream-onboarding/plaza.mjs upsert --execute --output=/ABSOLUTE_REPORT/model-result.json < /PRIVATE/model.json
# 完整已验目录由目标渠道批量同步；verified_models/units仍来自已验事实。
node ops/upstream-onboarding/plaza.mjs sync --execute --output=/ABSOLUTE_REPORT/plaza-result.json < /PRIVATE/scope.json
# 只删除展示，不影响实际渠道与计费；先计划再执行。
node ops/upstream-onboarding/plaza.mjs delete MODEL_ID --execute --output=/ABSOLUTE_REPORT/delete-result.json
~~~

upsert为按精确ID查重创建或更新；省略字段沿用原配置，hidden:true隐藏、false公开。
标准Token价model.json示例：

~~~json
{"id":"vendor/new-model","family":"New Family","hidden":false,"context_limits":[],"tiers":[{"min_tokens":0,"max_tokens":0,"input":1.25,"output":5,"cache_read":0.1,"cache_write":0}]}
~~~

分组特定价可以传group_offers数组；group_only:true仅显示分组卡。
每个offer含group_id/group_name/unit，Token型tiers与标准价相同单位，非Token型含unit_price；
支持tokens、requests、pages、characters、seconds、images，秒可rounding:ceil。
Token型可配置time_pricing={timezone,weekdays_only,excluded_dates,periods}，periods含start_time/end_time/multiplier。
任意文本上下文阶梯用递增连续tiers表达；若渠道sync无法安全自动转换，使用upsert明确登记，无需改代码。
公开展示价始终是未乘倍率的参考价。新增业务协议本身如需网关能力属于另一个代码范围，不影响已有协议的动态目录维护。

接口全部沿现有管理员权限与审计：
POST/PUT /api/v1/admin/custom-model-plaza，GET同路径可按?model=精确ID读回，
DELETE同路径删除；公开GET /api/v1/custom-model-plaza。
写入后CLI核对管理配置、公开有效价格和可见状态，不把HTTP成功当作展示已完成。

## 客户展示与来源隔离（2026-12-16 用户明确要求）

核心边界是来源信息保密，不能只删除“上游”两个字或换成近义词。所有客户可见内容只描述本站产品、模型能力、价格、计量和使用规则；不得直接或间接透露供应商身份或域名、来源账号、内部账单、型号映射、转发链路和内部排查说明。英文、其它语言、缩写、别名及截图同样适用。模型官方名称保持准确，不改写协议型号或实际账单。
范围包括模型广场、分组名称及简介、备注、首页、教程、使用记录、渠道状态、生图、错误提示、通知、公开API、导出与复制给客户的文本；隐藏元素、接口嵌套字段和可下载附件也属于客户可获取内容。管理员诊断与内部验账资料独立保留，不能只隐藏页面但仍从公开API返回。
客户可见分组简介 description 必须为空，不写任何内容。新建分组显式传 description:""；更新已有组时保留空值，用户删除后不得从旧快照、模板或创建脚本回填。读回目标组确认空值，不据此批量改写无关分组。其它展示备注只允许必要的本站产品说明，不承接分组简介或内部信息。
新增接入或动态改目录前，先区分客户必需信息与内部运营资料；原始第三方提示、响应、错误、账号和账单内容不能直接复制到客户字段。逐项审查名称、简介、备注和所有公开输出，按真实供应商清单检查名称、别名与域名；能让客户识别或推断来源的内容都应留在管理端。日期只写“全天低谷日期”等客户规则，不写来源字段或实现说明。
执行CLI/API写入时保存前值，写后核对管理项、公开API及实际客户页面，分组简介为空且无来源披露才算完成。自动词与地址检查只是辅助，词表通过不等于安全；发现一处来源泄露时，必须排查同类入口和数据来源，再修正共用输出边界、文案及验收规则。历史内部证据不改写。
