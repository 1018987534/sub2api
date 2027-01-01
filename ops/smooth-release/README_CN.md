# OVH 平滑发布

本工具不调用应用重启。候选进程先提供完整控制 API，但不执行全局后台任务；旧实例继续负责后台任务及已有连接。入口只 reload 到已预热候选。旧连接全部自然结束并经过至少60秒观察后，执行已审查的数据清理，停止已排空旧进程，再通过私有 Unix socket 激活新进程的后台任务。

## 发布单位：完整正式分支

客户可见改动须有一次针对具体内容的明确授权。用户明确要求展示、修改或移除的结果直接实施，不重复索要第二次批准；笼统防刷或发布授权不允许自行增加客户功能、规则展示、验证或门槛。未具体授权的客户增项先说明影响并取得一次批准，需求外增项只限管理员范围。完整分支发布仍须核对这些边界，不夹带未授权内容。

默认发布已核准的整个 cdy/main，不是当前功能的文件或提交子集。发布前从线上活动提交核对主分支全部新增内容；其它窗口已经合入主分支的代码、前端、资源及迁移一并发布。未提交内容和未合入主题分支不带入，不强占或清理其它窗口的工作区。

构建和制品绑定远端分支头的完整 SHA。stage 与 switch 均重新读取 cdy/main；推进后审阅新增差异、重新构建，不选择较旧的本功能提交或绕过源码门槛。只有用户明确指定其它分支或固定版本时才改变目标。

## 边界

- 保留同一 PostgreSQL、Redis 和原入口鉴权；不备份、重启或重建数据容器。
- Pricing.DataDir 的通知凭据和自定义页面也随候选保留：qq-bot-rates.token、qq-bot-monitor.json、qq-activity-bridge.token、pages。优先当前发布目录，缺失时从原共享数据恢复，文件限制0600；不输出凭据。上线必须验证真实倍率只读接口，不能仅凭机器人WebSocket已连接。
- 候选跳过单实例启动时“删除其他进程并发槽位”的清理，已有并发额度继续共享；过期槽位仍按原 TTL 回收。
- API Key 鉴权、账户调度、计费、请求本地队列、审计写入、缓存失效订阅和安全审查照常工作。定时检查、恢复、全局消费者、批量任务等延迟到交接。
- 新容器IP可能不同于旧IP。切换前只向现有健康探测geo增加候选精确/32，不扩大业务鉴权；保留原探测地址。首轮发现旧172.30.189.6固定规则导致新172.30.189.4自检403，补齐后返回200并恢复origin_ready。
- 预热只允许暂缓五项已审查迁移。266 执行数据清理，253_group_image_price_8k.sql 新增可空 NUMERIC(20,8) 列，254_allow_8k_image_usage.sql 保留视频豁免并为图片尺寸 CHECK 增加 8K，270_intelligence_degraded_events.sql 归档管理员降智事件；255_recreate_ops_alert_silences.sql 仅用 CREATE TABLE/INDEX IF NOT EXISTS 恢复告警静默表，不删除或回填数据，同样在旧实例排空后应用。254 不回填或删除业务数据，使用 NOT VALID 避免扫描历史用量，新约束在交接前由正常迁移器应用，完成后才验收 8K 用量写入。270 提交前按原检测记录读取，提交后以同一检测 ID 分页读取快照，原实例交接期间的写入由触发器同步记录。候选交接仅在旧连接排空后应用这些迁移，其它未知待迁移项和任何 checksum 不符都拒绝启动。
- 已启用插件时预检拒绝，须先设计插件运行态交接；不在缺少插件进程的候选上接正式流量。
- 无限长 WS 不强杀。finish 返回 draining 时继续观察，旧实例及其任务保持运行。rollback 仅把新连接切回仍运行的旧实例，不杀候选在途连接。
- 激活标记逐字绑定提交，原子写入并同步文件及目录；重启后仍以已激活状态启动。此标记不是对旧进程排空的替代证明。

## 执行顺序

使用干净正式main、独立读回的完整cdy/main提交，以及同提交的嵌入前端linux/amd64制品。scripts/verify_release_artifact.sh 在stage之前执行。

    python3 release.py preflight --output PREFLIGHT.json
    python3 release.py stage --repo MAIN --commit FULL_SHA --binary BINARY --pricing-override REVIEWED_MERGED_OVERRIDE.json --output STAGE.json
    python3 release.py status --commit FULL_SHA
    python3 release.py switch --repo MAIN --commit FULL_SHA --output SWITCH.json
    python3 release.py finish --commit FULL_SHA --output FINISH.json

阶段状态位于服务器/etc/sub2api-releases/FULL_SHA/state.json；完成后active.json指向当前容器、受保护端口和提交。原挂载文件、原容器和逐字Nginx回退保留，不覆盖旧程序。执行结果不明先status和独立运行态核验，不重放stage或重启应用。

## 验证

- Python状态机测试：python3 -m unittest discover -s ops/smooth-release -p test_release.py
- Go候选隔离、失败重试、并发激活及重启持久性：go test -race ./internal/pkg/releasecontrol
- 同输入启动租约对照：TestReleaseOverlapMustKeepOldProcessSlots，旧版清理1次，新版0次。
- transport_probe.go使用独立Nginx、两个内存夹具，在连续HTTP、长SSE和多轮WS中切换及热回退。它不触及正式Nginx配置、数据库或收费推理。不能把夹具验收写成真实收费模型验收。
- 生产另外核对候选真实路由、模型目录、静态资源、自然请求实例标识、旧连接数、任务交接、目录字段不再写入以及数据容器身份不变。新实例ID带发布提交后缀，入口节点ID保持原值。

## 回退

旧实例仍运行且候选尚未激活后台任务时，可调用rollback。候选接收过的在途请求仍留在候选，不透明重放。旧实例已退出后不再称热回退：须核对兼容性与账务状态，另做冷启动恢复；程序回退不会还原schema。


## 价格覆盖的发布门槛

模型广场接管已退役。首次发布必须明确传入离线迁移并审阅的完整pricing.override_file；没有文件且当前实例没有PRICING_OVERRIDE_FILE时，stage在创建候选目录前拒绝，不会先接流量再发现特供型号缺价。
新文件随程序、目录一起传输并校验SHA，候选private目录独立保存为0600，环境仅覆盖候选。后续未另传时逐字携带当前生效的PRICING_OVERRIDE_FILE，并读回SHA；原实例和文件保持不变。只在config.yaml配置过路径而没有环境变量时，显式传入该文件，不猜测或从旧发布目录恢复。
本工具不自动采用仓库retained-prices.json快照，也不自动查询/改写广场数据。部署前重新导出当前价卡并合并已有覆盖；详见../pricing-extensions/README_CN.md。
