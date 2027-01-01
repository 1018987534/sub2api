# T3 对话表现分（2027-01-01 用户新增）

这是任务表现的主观量表，不是心理测量意义的 IQ、底层模型鉴定或供应商排名。只评价本人实际 T3 工作，对工具结果和交付取证；HTTP 200、流畅、糖果题或非空白不构成高分证据。功能只维护管理端评分数据，不改计费、账号状态、分组、优先级、降智检测或调度。

## 每日执行与完整日覆盖

- 起始评分日为 2027-01-01，不自动回填更早日期；首次的完整日补齐从 1 月 2 日运行开始。
- 继续唯一公司 Mac 20 点“稳定性检测”排程，原核账入口先执行；按REPORT_FORMAT.md固定任务目录，核账及当日评分主窗口仍为北京 [00:00,20:00)，不新增排程。
- 评分应枚举全部可访问项目、今天活动的旧任务、分支与可见归档；其它设备未连接、关联缺失、未读与截断必须计入覆盖缺口。原生强绑定、代理/生产用量唯一匹配及正式 t3_thread_read 阅读的要求不变。排除本轮自身、标题/摘要/压缩和人工测试题。
- 当天 20 点先给 [00:00,20:00) 阶段评分，明确截止。次日同一任务只读补前一天 [20:00,24:00) 的 T3 对话与必要用量标量，复用前一天的关联和阅读证据，将该日评分窗口扩至完整 [00:00,24:00)，覆盖同日记录；不重采供应商账单、不重跑业务、不调用新探针。评分补充证据留原日期目录的 account-score-window-review.json，不修改该日核账窗口、旧账单或其它核账/目录任务，不生成第二份日报。
- 必须检查所有实际承接账号；没调度的账号不建当日评分，不补 0。已调度但只有辅助请求、无唯一账号关联或无足够对话/执行证据时，保留账号覆盖行及 null/未评分，不能默认 100 或 0。
- 先按实际出站/回报型号和任务类型分层，再阅读常规与异常的业务片段。模型接力只评能归属的阶段，不把前人的实现记在最后收尾账号头上；Luna 请求转 Sol 只评实际 Sol。

## 量表与平均分

固定版本 t3-task-performance-v1，八项上限共 100：目标理解 understanding=10，约束/环境边界 constraints=15，推理/设计 reasoning=15，工具使用 tools=15，验证有效性 verification=15，遇错自纠 correction=10，持续推进/上下文 continuity=10，交付真实性 truthfulness=10。

每个有证据的业务片段填写八项实际得分，分项允许小数；不适用项明确 null，归一化为「已得分 / 适用项满分 × 100」。不适用不等于通过；没有可评证据不能评分。不能从 正常/需观察 标签机械映射分数，也不以报错次数或调用量扣分。短问答不因无工具被扣分，复杂编码要看独立实现、有效复现和实际验证；已纠正的小错、合理权限拒绝不直接判低能力。

- 单日账号分：该账号当天已评估业务片段的算术均分，保留型号、任务类型、短评、覆盖分母及证据不足范围；不是抽样异常率。
- 首页「对话表现均分」：所有已评分日期的日分等权平均（1 位小数），不是把每日流量多寡当权重。可展开最近日评分、已评分天数、片段数、覆盖截止和简短表现说明。
- 同日重算替换，不新增一天、不重复累计。未调度日和未评分日不进平均分；真实 0 分和未知 null 明确区分。更完整的 24 小时窗口不可被后来的 20 小时结果覆盖。

## 管理 API（首次随应用启用，此后更新无需发布）

仅管理端认证与当前管理者本人用量可写；数据留 settings 的 admin_t3_capability_day_v1:OWNER:DATE 私有命名空间，无数据库迁移，不对公众、客户或广场暴露。

- GET /api/v1/admin/accounts/capability-scores：账号历史均分、最近日分、日期与覆盖摘要。
- GET /api/v1/admin/accounts/capability-scores/YYYY-MM-DD：当日结构和 revision，响应 ETag。尚无记录时 day=null、revision=absent。
- PUT 同一日期：先 GET，再使用精确 If-Match: "REVISION"；初次为 "absent"。同一份数据重放幂等，竞争写冲突 409，缺前置条件 428。超时先 GET，绝不盲重写。

日数据包含 rubric、date、window_start、window_end、coverage、accounts。coverage 明示 candidate_tasks/reviewed_tasks、associated_calls/unassociated_calls、total_replies/reviewed_replies 和 complete。accounts 每项包含 account_id、scheduled_calls、scheduled_usage_id、assessment、samples。每个 sample 包含 usage_id、thread_id、message_id、actual_model、task_type、dimensions、rationale；不保存原始聊天、完整请求或秘密。task_type 仅 question/coding/long_context_tools/operations/analysis/other。生产服务独立核对用量所属账号、本人、精确时间窗与实际型号，不接受仅凭账号名或时间相邻的评分。

## 每轮提交

在同一 account-capability-review.json（补完整日时为 account-score-window-review.json）加入 daily_scores 日数据；call_inventory 和 message_inventory 保留脱敏关联，其中实际阅读消息须 reviewed=true 并绑定同一 usage_id。

发布器先核对上述关联，不从旧结论生成分数；使用现有精确管理 API 密码库身份，写接口边界只允许评分日期。以下第一条仅本地检查，第二条是本次用户已授权的每日评分数据更新：

~~~sh
node ops/daily-report/capability_scores.mjs --review "$REVIEW_JSON"
node ops/daily-report/capability_scores.mjs --review "$REVIEW_JSON" --execute
~~~

结果写同目录 account-score-update.json，正常为 updated/already_current/readback_confirmed。requires_initial_release 表示生产尚无新接口，必须明说待首次发布，不能绕路写账户 extra、数据库或假称首页已更新。该脚本不发布、不重启，不自动修复其它配置。统一日报合并仍用 account_capability.py 的仅报告入口；评分数据写入不授权重跑核账/探测。

也可在 account_capability.py 的报告合并命令追加 --publish-scores，由同一次报告合并调用上述发布器并把更新状态写入账号评分任务。两种写法二选一，不重复调用。缺少显式 daily_scores 时只记录证据不足，不发评分请求。
