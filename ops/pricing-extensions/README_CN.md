# 官方定价主干与保留扩展

代码交付不代表生产已迁移。普通请求不再因全模型缺价保护返回本地503；结算保留官方零成本落账告警、Ollama专项预检、余额配额及利润控制。

## 定价来源

- 基础价继续官方 PricingService：目录、fallback_file、override_file 组成初始化及后台更新的内存快照。
- 分组、渠道的显式覆盖继续高于目录；广场不再抢先返回、不读数据库参与请求报价。
- 自定义广场仍可编辑参考展示价，但不再有计费所有权，删除展示卡不影响收费。
- override_file 可选扩展：fast_multiplier、flex_multiplier、ultrafast_multiplier、cache_creation_input_token_cost_above_12hr。缺省保留官方行为；显式0与缺失区分，非法值拒绝重建快照。
- 本站文本模型映射按最终出站型号收费；只有上游再次映射仍比较最终出站与明确响应型号的完整报价取高。客户档位、免费加速、成本、图片、自动倍率、调度、coins与精度逻辑保留；原组/账号开关和数值不批量改动。

## 本站映射与服务侧映射（2027-01-01）

本站渠道、账号、组合分组及 GPT 自动兜底均属于本地映射。文本请求完成这些映射后，以最终实际发送型号作为计费基准；映射前请求名、渠道中间型号和旧 requested / channel_mapped 来源配置不再抬高费用。例如本站把不支持的 GPT 型号转到 gpt-6.1-sol，就以 Sol 价卡计算。

只有直接服务返回的无冲突、可识别响应型号才继续参与取高：用同一份输入、输出、缓存、档位、时点及倍率，比较最终出站与响应两张完整报价，不逐费项拼价。低价响应不降费，未知或冲突响应不猜价，目标缺价不回借映射前昂贵型号。最终价卡仍遵守分组覆盖 > 渠道 > 通用价；默认账号成本与配额沿用最终客户倍率前基础费，显式统计价保持独立。

客户原请求名、实际出站、原始响应及内部映射链继续保存。HTTP、协议转换和 WebSocket 多轮同口径；专用图片、音视频和工具保留各自独立计价。Gemini 缓存存储若随文本映射，随最终计费型号查价。历史账单不重算，代码交付不等于生产发布。

回归入口：TestMaximumModelBilling、TestOpenAIModelFallbackBilling、TestLocalModelBilling、TestOpenAIResponsesWebSocket_CompositeChannelBilling。

## 两张退役接管卡的迁移

retained-prices.json 是2026-12-12 16:35:41北京时间只读配置的无损转换结果：6.3的272000/272001边界、8/40和16/60、读0.4/0.8、写0、档位2/0.5/1；特供DeepSeek为4/16、读0.4、写0、各档位1。单位均为每百万；文件使用官方per-token格式。

上线前必须重新导出旧版本的管理广场列表（含billing_enabled、default_tiers、三个服务档倍率），或只导出原始价卡记录。不要导出数据库全库、凭据或客户账单。

~~~sh
python3 ops/pricing-extensions/migrate.py --input PLAZA_EXPORT.json --existing-override EXISTING_OVERRIDE.json --output NEXT_OVERRIDE.json
~~~

原来未配置override_file时省略existing-override。输出独占新建，拒绝覆盖、价格冲突、不完整/不可无损表达的阶梯；其它模型覆盖原样保留。超过一个阈值或独立缓存阶梯改用官方渠道区间，不能压平。导出来源、结果SHA与配置差异必须一起验收。

发布候选使用官方pricing.override_file或PRICING_OVERRIDE_FILE指向完整已合并文件；文件必须落在候选可读挂载中。先通过候选真实解析器检查两张卡、既有分组/渠道优先级及缓存边界，再切新连接。不能仅删除旧卡、覆盖远端目录缓存或改fallback来冒充配置迁移。平滑发布stage使用--pricing-override接收并携带此完整override文件；后续按当前生效文件逐字继承。未经用户授权不执行生产迁移或切流。

## 账号统计长上下文

新字段openai_account_stats_long_context_exempt为正向复选框，默认false。勾选只影响AccountStatsCost，不影响客户扣款、账号配额或历史行。客户按官方凭据规则收费，OAuth/订阅的官方豁免不被此选项修改。

旧openai_upstream_long_context_billing_enabled=false或API旧Sol豁免true，仅作为统计偏好的兼容读入；新字段优先。新表单只写新字段。两Sol专用的强制客户收费及配额豁免分支已移除。不重算历史用量，也不在DTO中按actual/rate反算历史金额。

## 分时时段的排除日期

渠道价卡的 time_pricing.excluded_dates 可按上游价表显式配置日期，命中时全天使用基础价，时区沿用 time_pricing.timezone。MM-DD 每年重复；YYYY-MM-DD 只作用于指定年份。它与 weekdays_only 独立，不内置中国假日或调休推断。上游仅提供月日时应定期核对新年度价表，不能把旧年度日期当作未来假日保证。

该字段沿用原有 JSON 价卡存储，无新增数据库迁移。管理员读写、编辑回存、账号统计价、广场日期提示和实际计费使用同一份配置。没有排除日期的原价卡保持原行为。

## 验证

~~~sh
python3 -m unittest discover -s ops/pricing-extensions -v
cd backend && go test -tags unit ./internal/service -run 'Test(PlazaBilling|AccountStatsLongContext)' -count=1
~~~

完整实施证据保存在项目验证产物，不携带凭据，不付费重放客户长上下文请求。报价夹具不等于上游实扣核验。
