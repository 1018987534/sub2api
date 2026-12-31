# GPT 分组首页空白输出统计

仅管理员首页 /admin/dashboard 展示，**不自动停号、不改账号、无模型探测**。
范围按分组真实 platform=openai 判断，不靠账号名、分组名或模型前缀；其他平台分组既不采集，也不计本模块总调用。

## 统计口径

- Responses 的完整独立助手文本消息已完成，文本为空字符串或只含空白，才算明确空白。首段空格、缩进、思考和工具参数不是。
- detector_version=3 另跟踪助手消息开始、文本分片完成与消息终态。出现文本事件或已开始的助手消息，却缺少对应完整文本消息时，记 missing_text_terminal；总览及每账号用 text_gap_calls（文本待核）单列，不混入确认空白或纯工具轮。完整消息中的空 content 数组仍保留结构缺口，不伪造正文。
- 仅有客户端本地空占位、服务端完全没有文本／消息事件时，本采集器无法识别；不能把工具轮全部判空，也不能用旧 non_text 摘要倒填历史。没有原始SSE时不得宣称历史具体请求已经通过新版重放。
- 空白调用 N 按精确用量 ID 去重，一次调用多条空白消息只算一次调用，消息条数另计。
- 总调用 T 是 GPT 分组已落用量；已检测 C 需要明确阳性或无缺口的完整判定。N<=C<=T；未采集不是零。已完成的纯工具、推理或压缩轮没有独立文本消息，计入已检测并以 non_text_calls 单列，不代表对话能力正常；Chat 的工具调用占位空白不计为独立空白消息。
- 精确请求号、API Key、账号、分组关联；未关联的明确空白单列，不猜配。异步/迟到用量以有界补查恢复。
- 日期沿用应用时区；首页只读同一水位快照。覆盖 Responses SSE/JSON、原生 Chat Completions SSE/JSON、Responses 到 Chat/Messages 的转换，以及原生 WS、HTTP/WS 桥接和多轮 WS 透传。未接入的原生其他协议、缺终态和未知格式仍显示缺口。
- coverage_gaps 按调用列出未关联采集、旧版不完整、缺终态、未知格式及资源预算缺口。current_detector 单列版本3采集起点之后入账调用的覆盖；旧版缺失没有原始内容，不能倒填为已检测。WS 每轮使用实际 response ID 关联，不复用连接的同一个 HTTP 请求号。

## 性能隔离

独立256槽预分配队列，不复用可能同步回落的计费池。请求读取时只在消息生命周期及完成事件归纳消息状态，不再复制整块正文、加密推理或工具参数到后台。取消常见4KiB/8帧限制；每次调用结束只投递一份摘要。仅保留最多1024个完成事件/文本身份、64个空白身份，极端超限留缺口。

普通 Responses 文本 token 只设置一次原子标记，仍在解析、加锁、分配和复制前返回；原生 Chat 只保留各 choice 的空白状态，不拼接正文。队列拥挤、并发取消或写入失败直接标缺口/丢弃采集，不等待、不回落到业务线程写盘。请求不查库/读盘/写日志，无逐请求 goroutine。判定及统计不修改转发字节、重试、调度、账号或计费。

一个后台消费者只写判定摘要，不保存原始正文/密钥，单条摘要上限16KiB。文件8MiB轮转，最多四份。历史进程日志至多保留7天，非现役文件超总128MiB时清理一小时前的旧文件，不删现役文件。

后台汇总每60秒有界增量处理，每轮最多读取8MiB私有摘要（而非原始正文）；业务 PostgreSQL 强制只读、单条750ms/锁100ms，最多五页与一页重叠补查。预算不足标补齐中，不扩大全表扫描。定时器20% CPU/256MiB/低CPU及IO权重，写入仅限本功能私有状态；页面只读快照，不触发业务数据库查询。

本机匹配结果先写入以用量ID为主键的临时表，再按主键汇总，避免SQLite对每条调用重复扫描全部检测结果。六万条用量、两千条检测和新增账号首条用量的回归使用SQLite虚拟机工作预算约束，不通过提高服务超时或CPU限制掩盖慢查询。

## 部署与关闭

按正式平滑发布流程，无数据库迁移/数据容器重启。通过现有固定 SSH 管理入口在真实主控运行本目录 install.py：

1. prepare 从标准输入接收本目录 aggregate.py，发现现役应用数据挂载、UID/时区/数据库；仅创建私有配置、脚本及只读汇总unit，不启动timer、不重启应用。
2. 新应用在启动时读取已有数据挂载下 private/output-quality/control.json。缺文件或enabled不为true则默认关闭。目录可由 GATEWAY_OUTPUT_QUALITY_DIRECTORY 指定，默认 ./data/private/output-quality。
3. 新版通过平滑发布后，enable 启动 sub2api-output-quality-stats.timer 并执行首轮；status返回真实水位和服务退出码。

后台每5秒读取采集开关，业务只读内存。关闭开关或停止timer只影响本功能，不改变任何账号状态。历史一字节候选不补造成实锤。

覆盖优化的发布顺序：先更新独立 aggregate.py，使其兼容旧摘要并接受 detector_version=3 及 missing_text_terminal，同时兼容版本1/2，再按正式平滑流程更新应用和前端。新增表及索引仅在本功能私有 SQLite 自动创建，不改生产 PostgreSQL schema。旧应用、旧摘要、历史原始结果保持可读；回退程序不删除私有统计或重算历史。

## 验证

后端：go test -race ./internal/pkg/outputquality；服务/handler竞态专项：go test -race -tags unit ./internal/service ./internal/handler/admin -run 'Test(OutputQuality|OpenAIWhitespacePreamble|OpenAILatencyTrace)'。

真实选号混合负载：GOMAXPROCS=8 go test -tags unit ./internal/service -run '^$' -bench '^BenchmarkOutputQualityScheduler$' -benchmem -benchtime=1s -count=10。

Python：python3 -B -m unittest discover -s ops/output-quality-stats -p 'test_*.py'。

前端：pnpm exec vitest run src/components/admin/__tests__/DashboardOutputQuality.spec.ts src/views/admin/__tests__/DashboardView.spec.ts src/i18n/__tests__/localeKeyCompleteness.spec.ts。

性能需同设备、同负载、无其他构建干扰对照 p95/p99、吞吐、分配。出现可重复调度回归不得启用；极端负载可漏采并显示缺口，不能堵请求。不将测试夹具当真实全流量或全协议验收。
