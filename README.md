# quota-mux

用 Go 聚合模型订阅额度，直接供 T3 Code 的 **HTTP 用量源**读取。空闲时缓慢刷新，有用量请求时进入一段时间的活跃刷新，并在额度重置后尽早采集。API 立即返回内存快照，不会因为 `agy` 或上游网络慢而阻塞。

- **Antigravity**：采集前先与 agy 的服务地址 `daily-cloudcode-pa.googleapis.com:443` 建立 TLS 连接并校验证书，最多等待 3 秒。预检使用匿名连接，握手后立即关闭，不向服务发送 HTTP 请求。它遵循 `HTTPS_PROXY` 和 `NO_PROXY`，并移除代理 URL 中的用户名和密码；需要认证的代理可能导致预检失败。通过后由官方 `agy usage --json` 查询额度，失败时跳过本次采集并沿用缓存规则。
- **MiniMax**：使用每个订阅源自己的 Token/Coding Plan Key，支持多个账号。
- **gingkoo** 使用 GingkooIAM 访问令牌自动登录，采集每周 credits 额度，无需浏览器。
- **GLM**：实验性适配 `bigmodel.cn`，支持多账号配置；没有真实 Key 验证，仅通过离线测试。

不代理模型调用、不轮换 Key、不汇总对话 token 消耗。这里的“用量”指订阅限额的已用比例。

## 构建与启动

需要 Go 1.27 或更新版本；命令行使用 Cobra。Antigravity 另外需要安装 1.5.22 或更新版本的 `agy` 并完成登录。

```bash
go build -o bin/quota-mux ./cmd/quota-mux
# 首次配置；已有 config.json 时不要覆盖
cp -n config.example.json config.json
chmod 600 config.json
# 编辑 config.json，启用需要的来源并填写 Key
./bin/quota-mux --config config.json
```

默认监听 `127.0.0.1:8787`，Ctrl-C / SIGTERM 停止。修改配置后重启；不安装后台服务。macOS、Linux 会取消 agy 整个进程组，其他平台仅取消直接子进程。

`--config` 可简写为 `-c`，默认读取 `config.json`；`--help` / `-h` 显示帮助。兼容旧的 `-config` 和 `-help` 写法。

## 配置

参见 [config.example.json](config.example.json)。所有凭据都保存在配置文件中，**不读取、不展开、不回退到环境变量**。`api_key` 必须填写实际凭据，不能填写 `${VAR}`、SOPS 密文或 `.env` 路径。SOPS 解密与变量引用解析需在配置工具外完成。

服务字段：

| 字段 | 默认值 | 说明 |
| --- | --- | --- |
| `listen` | `127.0.0.1:8787` | 必须是 IP:端口；IPv6 使用 `[::1]:8787` |
| `api_token` | 空字符串 | 本地监听可省略；设置后用于保护用量及诊断接口 |
| `refresh_interval` | `1m` | 每源两次采集之间的硬性最小间隔，从上次采集完成时起算 |
| `active_refresh_interval` | `5m` | 活跃期间的刷新间隔，从上次采集完成时起算 |
| `idle_refresh_interval` | `1h` | 空闲期间的刷新间隔，从上次采集完成时起算 |
| `activity_window` | `1h` | 每次有效用量请求之后持续活跃的时长 |
| `timeout` | `30s` | 单次采集超时；agy 登录初始化较慢时可设 `60s` |
| `max_stale` | `2h` | 成功结果的最大缓存年龄；应长于空闲间隔，避免正常慢刷新期间显示过期 |
| `cache_file` | `$XDG_CACHE_HOME/quota-mux/cache.json`，回退到 `~/.cache/quota-mux/cache.json` | 磁盘缓存文件；显式配置优先，相对路径基于配置文件目录，空字符串关闭 |
| `sources` | `[]` | 订阅源，按配置顺序展示 |

省略 `cache_file` 时遵循 [XDG Base Directory 规范](https://specifications.freedesktop.org/basedir/latest/)：使用绝对路径的 `XDG_CACHE_HOME`，未设置、为空或是相对路径时使用 `~/.cache`，再追加 `quota-mux/cache.json`。macOS 也使用这套规则。这里读取的环境变量仅用于缓存目录，不用于凭据。

例如配置 `"cache_file": "state/usage.json"` 可将缓存保存到配置文件旁的 `state/usage.json`；也可以填写绝对文件路径。`"cache_file": ""` 关闭磁盘缓存。配置值不展开 `~` 或环境变量。

源字段：

| 字段 | 说明 |
| --- | --- |
| `id` | 唯一、稳定的账号 ID，返回为 T3 Code 的 account.id |
| `type` | `antigravity`、`minimax`、`gingkoo`、`glm` |
| `label` | 账号显示名称，默认使用 id。T3 Code 线程详情会同时显示实例名和账号名，实例名为 `MiniMax` 时可将账号名设为 `个人` 或 `团队` |
| `enabled` | 默认 true；未配置凭据的示例来源默认 false |
| `api_key` | MiniMax、GLM、gingkoo 启用时必填，每个账号独立。gingkoo 填写 GingkooIAM 访问令牌原文，省略 `Bearer ` 前缀 |
| `endpoint` | 可省略；MiniMax 默认 `https://www.minimaxi.com/v1/token_plan/remains`，GLM 默认 `https://bigmodel.cn/api/monitor/usage/quota/limit`。覆盖值要求 HTTPS，本机测试允许 HTTP loopback |
| `binary` | 可省略；先从 PATH 查找 agy，找不到再尝试常见路径；不通过 shell 执行 |
| `provider_instance_id` | 可选，省略时默认使用 `id`；显式值覆盖默认，显式空字符串表示不关联 provider |

MiniMax、gingkoo 和 GLM 支持多账号，每个账号使用不同的源 ID，状态和缓存按源隔离。Antigravity 使用本机 agy 的登录状态，多份相同 binary 配置并不代表多个登录账号，初期不做账号切换。

`api_token` 为空时只允许监听字面量 loopback IP。跨机器使用必须设置 token，远程访问时在服务前配置 HTTPS。本服务自身不提供 TLS。配置中的凭据只发往指定来源，HTTP 客户端不自动跟随重定向。

省略 `binary` 时，查找顺序为 PATH → `/opt/homebrew/bin/agy` → `/usr/local/bin/agy` → `/usr/bin/agy` → `~/.local/bin/agy` → `~/bin/agy`，跳过不存在或不可执行的文件。显式配置 `binary` 时只使用指定值，失败不会偷偷换成另一份程序。

解析会拒绝未知字段、重复 JSON 键、null、重复源 ID、非法时长与缺少凭据。刷新间隔须满足 `refresh_interval <= active_refresh_interval <= idle_refresh_interval`。真实配置已在 `.gitignore` 中忽略；不要将它加入版本控制。

### gingkoo

在 [GingkooIAM 访问令牌](https://iam.gingkoo.com/security/tokens) 页面为 quota-mux 单独创建令牌。将示例中的 `gingkoo` 条目加入本地配置的 `sources`，把访问令牌填入 `api_key`，将 `enabled` 改为 `true` 后重启。模型 API Key 无法用于这项查询。该来源使用固定的 HTTPS 地址，不支持自定义 `endpoint`。

首次采集时，quota-mux 只向 GingkooIAM 的 OIDC 授权入口发送 IAM 令牌，逐步校验跳转地址和 `state`，再用一次性票据换取门户会话。查询 `/portal-api/credits` 时只发送门户令牌。会话按账号在内存中复用，不写入磁盘。已观测到的有效期为 8 小时，实际以门户响应为准。已有会话被拒绝时，本次采集最多重新登录一次。若 IAM 令牌过期或被撤销，需替换配置中的令牌并重启。

## 接入 T3 Code

在 T3 Code 的用量源设置中添加 **HTTP** 来源：

- URL：`http://127.0.0.1:8787/v1/usage`
- 管理 Key / Token：本地默认配置留空；如果设置了 `api_token`，填入相同值

对应 T3 Code 服务端配置结构如下，仅作为字段说明，不应覆盖整个现有设置文件：

```json
{
  "usageLimitSources": {
    "quota-mux": {
      "kind": "http",
      "label": "Quota Mux",
      "url": "http://127.0.0.1:8787/v1/usage",
      "managementKey": "",
      "enabled": true
    }
  }
}
```

URL 由 **T3 Code 服务端**请求；如果 T3 Code 在另一台机器，127.0.0.1 指向那台机器，需要改为 quota-mux 实际地址。

### 关联 agent provider

每个订阅源省略 `provider_instance_id` 时，quota-mux 使用该源的 `id` 作为响应中的 `providerInstanceId`；显式填写则优先使用指定值。T3 Code 将它与线程所用 provider 的**实例 ID 精确匹配**，从匹配账号中取得额度窗口。关联 ID 必须符合 T3 协议：以英文字母开头，仅含英文字母、数字、下划线或连字符，最多 64 个字符。

本机实例 ID 是 `antigravity` 和 `claudeAgent_minimax`，本地配置与示例已使用这两个 `id`，无需重复配置 `provider_instance_id`；其他机器需要使用各自的实例 ID。已通过本机 T3 Code 能力接口确认新 ID 热加载可用，匹配逻辑已检查安装包客户端源码；尚未通过实际 UI 验证。

显式填写 `"provider_instance_id": ""` 时，额度只在独立 HTTP 用量源中展示。多个账号可保留各自唯一的源 `id`，并显式关联同一个 provider；T3 Code 会取得所有匹配账号的窗口，不会按本次模型请求所用 Key 自动选择账号。要区分不同账号，应分别配置 provider 实例并填写对应 ID。

### API

- `GET /healthz`：进程存活检查，不鉴权；不代表所有来源成功。
- `GET /v1/usage`：延长活跃期、唤醒调度器，并立即返回 T3 Code v1 原生额度快照。
- `GET /v1/status`：只读采集状态、最近尝试/成功时间、脱敏错误分类和 MiniMax 加成，不触发刷新。

配置 token 时，后两个接口要求 `Authorization: Bearer <api_token>`。

服务启动时先恢复磁盘缓存及调度时间，仅没有可用记录或已经到期的来源会采集；不会因重启重新计算缓存年龄或强制刷新。没有缓存且首次采集尚未完成时，API 可能返回“等待采集”。之后按以下规则自动调度：

- 没有用量请求时，每小时刷新一次。
- 每次通过鉴权的 `GET /v1/usage` 将活跃期延长到该请求之后 60 分钟。活跃期间每 5 分钟刷新；如果已有数据距上次采集完成超过 5 分钟，请求会立即触发异步刷新。停止收到请求满 60 分钟后恢复空闲间隔。
- 每个账号的所有窗口都参与重置调度，包括 5h、24h、weekly 等。已知的 `resetsAt` 到达后留出 1 秒余量，再尽早刷新该账号。重置时仍在最小间隔内，则保留需求，到冷却结束后自动补发，无需新的 HTTP 请求。相近窗口可以合并成一次采集。
- 每个来源最多同时采集一次，任何原因触发的采集都必须距上次完成至少 1 分钟，包括失败之后。慢采集跨越重置点但仍返回旧周期数据时，会安排补刷。已尝试过的旧重置时间不会反复触发；失败后按当前活跃/空闲间隔重试。

重置调度依据上游报告的时间，不凭窗口名称猜测周期。未提供未来重置时间的窗口（例如 agy 尚未使用的 1970 时间、MiniMax 的零倒计时）依靠普通刷新发现新周期；不会将零倒计时反复转换成新的重置点。`/healthz`、`/v1/status`、鉴权失败或非 GET 请求不会延长活跃期。**T3 Code 的后台轮询也算用量请求**：只要它持续请求此端点，就会保持活跃刷新；quota-mux 无法仅凭 GET 判断用户是否正在操作界面。

这些间隔均可配置；默认缓存期限同步调整为 2 小时以配合空闲刷新。用量读取始终返回当前快照，异步采集结果在下一次读取中体现。

磁盘缓存保存窗口、最近尝试和成功时间、失败分类、活跃期以及未完成采集的截止时间；成功、失败和启动采集的状态均持久化。临时文件以 0600 创建，写完后原子替换；磁盘 I/O 不持有 HTTP 快照锁。异常退出留下的在途采集，会等待记录的超时及最小间隔后重试。正常退出中取消的采集，也会保留最小间隔。

服务按最后一次成功采集的时间计算缓存年龄。超过 `max_stale`（默认 2 小时）后，即使没有用量请求或后续采集一直失败，也会自动清除内存和磁盘中的用量窗口及加成。停机期间过期的数据会在下次启动时清理。服务保留最近成功和尝试时间、失败状态、待处理的重置时间及重试期限。清理不会额外请求上游，调长 `max_stale` 也无法恢复已清除的用量。

缓存不保存任何明文凭据或完整订阅源配置，以来源 ID、类型、API Key 或 IAM 令牌、endpoint、binary 的摘要区分账号。服务启动时只恢复与当前启用来源匹配的记录。已删除、停用或因上述字段变化而无法匹配的记录，会在首次成功写入缓存时移除。修改 label 或 provider 关联不会丢失有效用量。文件缺失、损坏或无法读取时回退到采集，写入失败时继续使用内存缓存并输出脱敏警告。

默认缓存保存在用户缓存目录，不写入项目目录。每个配置应由一个 quota-mux 进程使用，多个配置请指定各自的缓存路径。旧版配置目录中的 `.quota-mux-cache.json` 不会自动迁移；需要继续使用时显式配置该路径。Antigravity 在相同 CLI 路径下切换登录账号无法仅凭配置识别，此时应先停止服务并删除对应磁盘缓存，再启动采集。

```json
{
  "version": 1,
  "accounts": [
    {
      "id": "claudeAgent_minimax",
      "label": "个人",
      "providerInstanceId": "claudeAgent_minimax",
      "windows": [
        {
          "id": "general-5h",
          "kind": "session",
          "label": "Session",
          "usedPercent": 25,
          "resetsAt": "2026-12-01T08:00:00Z"
        }
      ]
    }
  ]
}
```

响应遵循 T3 Code 0.1.13 的 `HttpQuotaResponse`；最大 1 MiB。没有数据时返回空数组，不返回 null。错误不会伪装成 0% 用量。

T3 Code HTTP 协议没有单账号错误字段，因此通过标签标记状态：

- 初次尚未采集：`（等待采集）`，窗口为空。
- 采集失败且缓存仍有效：`（缓存/采集失败）`，保留原窗口及原重置时间。
- 缓存过期 / 从未成功：`（缓存过期）` / `（采集失败）`，窗口为空。
- 恢复成功：显示原始标签。

`/v1/status` 的 state 为 `pending` / `ok` / `stale` / `error`，error 是 `timeout`、`http_failed`、`auth_failed`、`upstream_rejected`、`invalid_data`、`response_too_large`、`command_failed` 等固定分类。不会返回上游错误正文、命令 stderr 或凭据。

## 额度口径

- **Antigravity**：`(1 - remaining_fraction) × 100`，读取结构化 `command.data.groups[].buckets[]`。已知窗口按 `Gemini · 5h`、`Gemini · Weekly`、`Claude · 5h`、`Claude · Weekly` 展示，额外未知窗口保留在后面；原窗口 ID 不变。weekly 为周窗口，5h 为 session；1970-01-01 的重置时间不输出。
- **MiniMax** 使用 `100 - current_*_remaining_percent` 计算当前总额度的已用比例。加成 `*_boost_permille` 保留在诊断接口，例如 1500 表示基础额度的 1.5 倍。不能把按基础额度算出的 150% 直接发给 T3 Code（其范围为 0–100）。废弃的 `*_count` 字段不参与计算。优先根据 `start_time` 和 `end_time` 识别窗口长度，缺少窗口边界时按旧接口的 5h 口径。General 的 4h 和 5h 窗口均显示为 `Session`（`kind=session`），分别保留 `general-4h` 和 `general-5h` 两个 ID。Video 的 24h 窗口使用 `kind=other`。剩余毫秒换算为采集时刻的绝对重置时间。
  General 的周额度显示为 `Weekly`，方便 T3 Code 与 `Session` 并排展示。视频的 24 小时和周额度分别显示为 `Video 24h` 和 `Video 7d`。
- **gingkoo** 每个账号读取一个有效的 7 天窗口（`data.limits` 中的 `status=active`、`window_size=604800`），展示为 `Weekly`。按 `used / credit_amount × 100` 计算已用比例，保留小数，最高显示 100%。重置时间取自 `reset_at`，转换为 UTC。没有有效周窗口或出现多个有效周窗口时报告采集失败。
- **GLM**：`(usage - remaining) / usage × 100`，unit=3 为小时窗口、unit=6 为周窗口；不使用 percentage 字段。其余窗口暂不支持，数据无效时返回采集失败。

MiniMax 默认端点为 `https://www.minimaxi.com/v1/token_plan/remains`，依据[官方 Token Plan FAQ](https://platform.minimaxi.com/subscribe/coding-plan)。它取代初期设计参考脚本中的旧路径；旧响应结构仍可解析，也可显式配置其他 endpoint，但未验证的站点不承诺可用。GLM 默认端点为 `https://bigmodel.cn/api/monitor/usage/quota/limit`。

## 验证

```bash
go test -race ./...
go vet ./...
go build -o bin/quota-mux ./cmd/quota-mux
```

测试无需真实 Key，不访问外部 API；会启动本机临时 HTTP 服务及测试用子进程。真实采集与 T3 Code 协议验证范围见 [docs/validation.md](docs/validation.md)。

## License

[MIT](LICENSE)
