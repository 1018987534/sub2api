# GPT 分组首页空白输出统计

仅管理员首页 /admin/dashboard 展示，**不自动停号、不改账号、无模型探测**。
范围按分组真实 platform=openai 判断，不靠账号名、分组名或模型前缀；其他平台分组既不采集，也不计本模块总调用。

## 统计口径

- Responses 的完整独立助手文本消息已完成且只含空白，才算明确空白。首段空格、缩进、思考和工具参数不是。
- 空白调用 N 按精确用量 ID 去重，一次调用多条空白消息只算一次调用，消息条数另计。
- 总调用 T 是 GPT 分组已落用量；已检测 C 需要明确阳性或无缺口的完整阴性。N<=C<=T；未采集不是零。
- 精确请求号、API Key、账号、分组关联；未关联的明确空白单列，不猜配。异步/迟到用量以有界补查恢复。
- 日期沿用应用时区；首页只读同一水位快照。只覆盖 Responses SSE 两条解析路径，大帧、缺终态、超限及丢帧显示覆盖缺口，其他协议不冒充覆盖。

## 性能隔离

独立256槽预分配队列，不复用可能同步回落的计费池。每终态帧最多4KiB、每请求8帧。普通 token 不新增 JSON 解析；请求不查库/读盘/写日志、不等后台，无逐请求 goroutine。

一个后台消费者只写判定摘要，不保存原始正文/密钥。文件8MiB轮转，最多四份。历史进程日志至多保留7天，非现役文件超总128MiB时清理一小时前的旧文件，不删现役文件。

后台汇总每60秒有界增量处理；业务 PostgreSQL 强制只读、单条750ms/锁100ms，最多五页与一页重叠补查。预算不足标补齐中，不扩大全表扫描。定时器20% CPU/256MiB/低CPU及IO权重，写入仅限本功能私有状态；页面只读快照，不触发业务数据库查询。

本机匹配结果先写入以用量ID为主键的临时表，再按主键汇总，避免SQLite对每条调用重复扫描全部检测结果。六万条用量、两千条检测和新增账号首条用量的回归使用SQLite虚拟机工作预算约束，不通过提高服务超时或CPU限制掩盖慢查询。

## 部署与关闭

按正式平滑发布流程，无数据库迁移/数据容器重启。通过现有固定 SSH 管理入口在真实主控运行本目录 install.py：

1. prepare 从标准输入接收本目录 aggregate.py，发现现役应用数据挂载、UID/时区/数据库；仅创建私有配置、脚本及只读汇总unit，不启动timer、不重启应用。
2. 新应用在启动时读取已有数据挂载下 private/output-quality/control.json。缺文件或enabled不为true则默认关闭。目录可由 GATEWAY_OUTPUT_QUALITY_DIRECTORY 指定，默认 ./data/private/output-quality。
3. 新版通过平滑发布后，enable 启动 sub2api-output-quality-stats.timer 并执行首轮；status返回真实水位和服务退出码。

后台每5秒读取采集开关，业务只读内存。关闭开关或停止timer只影响本功能，不改变任何账号状态。历史一字节候选不补造成实锤。

## 验证

后端：go test -race ./internal/pkg/outputquality；服务/handler竞态专项：go test -race -tags unit ./internal/service ./internal/handler/admin -run 'Test(OutputQuality|OpenAIWhitespacePreamble|OpenAILatencyTrace)'。

真实选号混合负载：GOMAXPROCS=8 go test -tags unit ./internal/service -run '^$' -bench '^BenchmarkOutputQualityScheduler$' -benchmem -benchtime=1s -count=10。

Python：python3 -B -m unittest discover -s ops/output-quality-stats -p 'test_*.py'。

前端：pnpm exec vitest run src/components/admin/__tests__/DashboardOutputQuality.spec.ts src/views/admin/__tests__/DashboardView.spec.ts src/i18n/__tests__/localeKeyCompleteness.spec.ts。

性能需同设备、同负载、无其他构建干扰对照 p95/p99、吞吐、分配。出现可重复调度回归不得启用；极端负载可漏采并显示缺口，不能堵请求。不将测试夹具当真实全流量或全协议验收。
