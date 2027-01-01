# 小红豆 DMIT → OVH 整站迁移

Cloudflare 对 `xiaohondou.com/*` 统一选路。CN 和地区未知按有效权重使用 VMISS-01、VMISS-02、DMIT，再通过 WireGuard 回源到 OVH。海外沿用独立 OVH 比例。相同规则覆盖网页、管理后台、静态资源、API 和同域回调。OVH 接管前后端、PostgreSQL 和 Redis。Komari、Vaultwarden、QQ 机器人及客户端下载文件服务继续运行。

## 准备与验收

在仓库根目录执行。`run.mjs` 从 Vaultwarden 取得对应 Cloudflare 账户的凭据并注入子进程。OVH SSH 使用密码库与固定主机密钥，另三台使用本机已授权的固定 SSH 身份。

```bash
runner=ops/dmit-ovh-migration/run.mjs
node "$runner" plan
node "$runner" preflight --check-edge
python3 -B -m unittest discover -s ops/dmit-ovh-migration -v
node --test deploy/multi-node/worker/*.test.mjs
PG_BIN="$(pg_config --bindir)" bash ops/dmit-ovh-migration/rehearse-local.sh
python3 -B ops/dmit-ovh-migration/rehearse-ingress.py
```

`prepare-site` 可在本地生成 WireGuard、Nginx、Compose 模板和摘要。示例拓扑使用文档 IP 和占位公钥。实际节点使用预先分配并检查冲突的专用 WireGuard 地址。Nginx 按 Cloudflare 官方地址和批次密钥验证整站 Worker，使用固定 WireGuard 对端识别入口节点。证书私钥、运行凭据和授权规则保存在受限目录。

VMISS-01 的 `gateway-origin.xiaohondou.com` 另承载既有 Quantumult X 订阅转发。其私有精确路径由服务器上的 `/etc/nginx/snippets/qx-subscription-relay.conf` 独立维护，vhost 在 TLS server 结束前单独 include。生产配置生成器保留已有的这条 include；重复、嵌套、放在 HTTP server 或其它节点时拒绝生成。订阅地址和转发正文不进入仓库。改动源站配置后，同时核对订阅 GET/HEAD、拒绝其它方法、非订阅路径仍受原鉴权保护，并在手机刷新确认；主站健康不能替代订阅验收。

同一批次从建立链路持续到接管。已有 `run-id`、`links.json`、`source.json`、`data.json`、`ingress.json` 和 `worker.json` 时直接复用。重建隔离应用候选时使用相同批次和正式 `main` 的 Linux amd64 内嵌前端制品。

```bash
candidate_dir=/absolute/private/candidate
release_sha=$(git rev-parse HEAD)
artifact=/absolute/private/sub2api-control
node "$runner" prepare --directory "$candidate_dir" --binary "$artifact" --commit "$release_sha"
export SUB2API_MIGRATION_PROFILE="$candidate_dir/profile.json"
export SUB2API_MIGRATION_STATE="$candidate_dir/state"
node "$runner" stage --execute --confirm stage
node "$runner" status
```

`prepare` 在四台机器的实际 Nginx 配置副本中运行 `nginx -t`，生成受限的暂停和生产配置，核对 OVH 副本、应用只读连接、TLS、独立应用入口和 Cloudflare 状态。专用 WireGuard 服务启用开机启动，新接入 Nginx 时写入它的启动依赖。`stage` 使用新生成的审核清单核对当前正式 `main`、两个数据容器、四个原应用容器及活动 Cloudflare 基线，登记已有候选。`stage` 可以在维护窗之前完成。

当前准备批次上传的 Worker 版本标记为 `ovh-<run-id>`，保留了运行态密钥绑定。若需重新准备密码库凭据或继续复制、上传，可使用 `site_stage.py`、`prepare-data.mjs`、`prepare-worker.mjs`。各工具要求同一个 `run-id`，其中 `prepare-worker.mjs` 会按批次标签对账，避免遇到结果不明时重复上传。已有 journal 时跟随其当前阶段，保留原 state 目录。若 `main` 在正式交接前前进，用新提交重建制品，沿用原批次重跑 `prepare` 和 `stage`。进入交接后，后续阶段从已登记提交继续。

## 正式迁移

在用户指定的维护窗内从同一份干净的正式 `main` 执行。脚本按阶段读回状态，命令通过后再继续。

```bash
node "$runner" status
node "$runner" switch-origins --execute --confirm switch-origins
node "$runner" publish-edge --execute --confirm publish-edge
node "$runner" verify
node "$runner" cutover-data --execute --confirm cutover-data
node "$runner" verify
node "$runner" finalize --execute --confirm finalize
```

1. `switch-origins` 在四台启用维护，等待旧应用连接排空，保留原容器与挂载，交接持久应用文件和认证配置。OVH 主控先使用 DMIT 数据。四个入口转到 OVH 后恢复流量，原 DMIT 主站及控制源站提供 DNS 过渡兼容。客户端下载票据改由 OVH 应用验证，由 DMIT 按原限速和内部路径返回文件。主站 manifest 经私网从 DMIT 取得。当前制品包含新增可空列 `usage_logs.ingress_node_id` 的迁移，在 OVH 主控首次启动时应用到当时的 DMIT 主库。
2. `publish-edge` 把主站和控制源站 A 记录切到 OVH，读回代理状态与控制源站的真实 HTTPS 鉴权。从锁定版本启用单条 `xiaohondou.com/*`，并检查公开网页、配置 API、API 鉴权、品牌图片和下载 manifest。维护窗内用中国大陆和海外客户端验证地区实际命中，按既有验收账号检查登录、流式及回调。
3. `cutover-data` 在所有入口返回维护状态后，排空 OVH 主控，限制 DMIT 数据端口进入流量，核对活跃客户端和 PostgreSQL 预备事务，再比对 WAL 和 Redis 复制偏移。停掉两项源数据服务后再次对账，将 OVH 提升为主。脚本读回用量和订单高水位、Redis 持久化配置、schema、应用连接及 readiness，恢复业务访问。与应用无关的服务保持原有配置。`finalize` 记录验收，保留 DMIT 停用卷及原配置档案。

整站 Worker 为所有地区保留固定、带源站鉴权的 OVH 最后入口。普通入口全部摘流、权重归零、监控失效或快照缺失时直接走 OVH；正常分流仍使用现行权重和海外比例。带本次 nonce 的接入前并发拒绝、可识别的 Cloudflare 连接错误可以依次改投，最后到 OVH。只读页面连接失败也可改投。已经可能处理的模型请求或支付回调不重放，失败入口在当前 Worker 实例内暂避 30 秒，让后续请求选择其它入口或 OVH。小于等于 1 MiB 的 JSON 即使没有 Content-Length 也支持有界保留；大文件继续流式传送一次。OVH 自身不可用时如实返回失败，不无限重试。所有线路共用 OVH 应用和数据。

路由快照不设过期时间。`ROUTING_CONFIG_REFRESH_SECONDS=1` 仅决定何时触发后台更新；旧的 `ROUTING_CONFIG_TTL_SECONDS` 只作刷新间隔的兼容输入。业务请求同步读取内存快照，绝不等待配置 GET 或持久存储。`context.waitUntil` 承接共用的后台任务：恢复持久快照、读取当前配置，完整校验后原子替换。配置 GET 的 2 秒和 10 秒重试全部在后台；连接失败、鉴权失败、JSON 或节点校验失败均保留最近成功的快照。

`ROUTING_CONFIG_STORE` 绑定专用 Cloudflare KV，按配置 URL 保存最后成功的节点快照，不传 expiration 或 expirationTtl，只在路由字段变化时写入。KV 读写各限 1.5 秒，失败不影响内存快照和后续配置刷新。每个 Worker 版本另有已验证的 `ROUTING_CONFIG_SNAPSHOT` 作为冷启动兜底：新实例立即用该快照接请求，随后在后台恢复较新的 KV 副本。KV 为跨实例异步同步，停用节点等新规则随成功刷新传播；已经读到的停用状态不会因刷新失败被静态权重覆盖。长时间断开配置源时继续使用最后成功状态，不承诺此时能获知新的停用规则。

上传新版本前，用现用应用的受限本机 runtime 入口取实际配置，生成 `{schema_version:1,config_url,updated_at,nodes}`；只留规范化的路由字段，不放 Token。将该 JSON 作为 `ROUTING_CONFIG_SNAPSHOT` 的 `--var` 值注入 `wrangler versions upload --config deploy/multi-node/worker/wrangler.whole-site.toml`，保留既有密钥，读回 KV 绑定和完整快照。`Edge.check_candidate()` 会拒绝没有持久存储或有效启动快照的候选。仅上传 inactive version，核对正式提交及候选后再用既有版本部署 API 启用；不要用 `wrangler deploy` 重写路由。

2026-12-12 故障已证实：12月8日的部署快照仍给已退役 DMIT 分配50权重，冷启动首请求早于后台KV恢复，真实返回530。整站 Worker 的允许清单现在只有 VMISS01、VMISS02 和 OVH；部署快照、KV或控制源即便重新带回 DMIT，也只能走受鉴权的 OVH 应急入口。每次上传同时保留既有 `SOURCE_COMMIT` 等非密变量、密钥和KV绑定，逐项读回；对候选执行 `Edge.check_candidate(version, expected_snapshot=fresh_snapshot)`，用本轮实际runtime比较节点、权重及准入状态。不能以配置形状通过、网页健康200或Cloudflare版本未改变代替业务验收。切流前后实测完整模型SSE、长连接排空和客户实际入口的错误率；源站502、Worker530和客户端熔断503分别追溯，禁止一并归因为模型供应商。

上述调度属于本仓库的自定义入口层。整站迁移后，网页和模型 API 共用它。旧版缓存失效时同步拉取配置，读取失败会在业务请求转发之前返回 `Routing configuration is temporarily unavailable`；现在只有启动快照和内存快照均不可用的错误配置才会立即返回该错误。排查时同时比较 Worker 的 `edge_routing_wait_ms` / `edge_routing_source` 与控制应用该路径的 `latency_ms`，不要将监控调用的超时上限当作已发生的耗时。应用日志有时间及级别前缀，JSON 字段从首个 `{` 开始；只保留状态、耗时和请求 ID，不导出请求正文或凭据。Nginx 499 表示调用方提前关闭，须与实际请求时间和重试结果对齐，不能单凭它判定最终请求失败。

单主控部署的本机运行态探测使用已受限的 `127.0.0.1:18081/api/v1/gateway-routing/runtime` 和该应用的运行态 Token（见 `remote.py runtime`）。直接访问应用 8080 端口会被可信入口校验拒绝，不能用该拒绝判断正式配置读取失败。验证要覆盖配置挂起、失败、坏数据、冷启动及重启后恢复；业务请求应从 `snapshot_bootstrap`、`snapshot_persisted` 或 `snapshot` 立即转发，正文和重放保护沿用原合同。

## 公网 HTTP 强制 HTTPS

整站 Worker 在任何路由、鉴权、正文读取和配置请求前，将 xiaohondou.com 的所有 HTTP 路径返回 308 到同主机 HTTPS，保留完整路径和查询参数。308 让支持跳转的客户端保留原方法与正文；HTTPS 不再跳转，不信任转发头来决定目标。不新增 HSTS、不改变子域名或源站鉴权；API 客户端仍应直接配置 HTTPS，避免首个请求以明文发出。不需要重发源码未变化的应用或重启数据服务。

## 回退与后续

- `rollback-origins --execute --confirm rollback-origins` 用于交接过程出错且 OVH 对外入口尚未恢复的阶段。先停掉新主控，再恢复原应用和 Nginx。OVH 开始接收业务后，应用目录可能产生新写入，使用当前应用继续恢复。
- `rollback-edge --execute --confirm rollback-edge` 恢复旧 Worker 和五条路由，保留当前应用和数据权威。从 `status` 确定阶段后可重新 `publish-edge`。
- `rollback-before-promote --execute --confirm rollback-before-promote` 在从未尝试提升且 OVH 仍只读时恢复 DMIT 主库和 OVH 到 DMIT 的连接。首次提升请求前 journal 即记录潜在写入状态。
- `resume-after-promote --execute --confirm resume-after-promote` 读回 DMIT 停机隔离和 OVH 角色，接着完成部分成功的提升。此后若需将数据移回 DMIT，先停止写入并做反向同步及核账。
- 主站和控制源站候选使用现有可用 TLS 证书。切换后以 OVH 为部署位置，通过 DNS-01 续期并核对 Cloudflare 严格 HTTPS 回源。常规发布按单 OVH 主控拓扑执行，旧四节点应用发布脚本适用于原拓扑。
