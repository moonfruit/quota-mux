# quota-mux

用 Go 聚合模型订阅额度，直接供 T3 Code 的 **HTTP 用量源**读取。后台分别采集各账号，API 只读内存快照，不会因为 `agy` 或上游网络慢而阻塞。

- **Antigravity**：执行 `agy -p '/usage' --output-format json`，读取当前本机登录账号的所有模型组和额度窗口。
- **MiniMax**：使用每个订阅源自己的 Token/Coding Plan Key，支持多个账号。
- **GLM**：实验性适配 `bigmodel.cn`，支持多账号配置；没有真实 Key 验证，仅通过离线测试。

不代理模型调用、不轮换 Key、不汇总对话 token 消耗。这里的“用量”指订阅限额的已用比例。

## 构建与启动

需要 Go 1.24 或更新版本；命令行使用 Cobra。Antigravity 另外需要安装 `agy` 并完成登录。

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

参见 [config.example.json](config.example.json)。所有凭据都保存在配置文件中：**不读取、不展开、不回退到环境变量**。`api_key` 必须是最终明文 Key，不能填写 `${VAR}`、SOPS 密文或 `.env` 路径。SOPS 解密与变量引用解析需在配置工具外完成。

服务字段：

| 字段 | 默认值 | 说明 |
| --- | --- | --- |
| `listen` | `127.0.0.1:8787` | 必须是 IP:端口；IPv6 使用 `[::1]:8787` |
| `api_token` | 空字符串 | 保护用量及诊断接口；T3 Code 中填相同的管理 Key |
| `refresh_interval` | `60s` | 每个源完成采集后，等待多久再采集 |
| `timeout` | `30s` | 单次采集超时；agy 登录初始化较慢时可设 `60s` |
| `max_stale` | `15m` | 上游失败后，历史成功结果最长保留时间 |
| `sources` | `[]` | 订阅源，按配置顺序展示 |

源字段：

| 字段 | 说明 |
| --- | --- |
| `id` | 唯一、稳定的账号 ID，返回为 T3 Code 的 account.id |
| `type` | `antigravity`、`minimax`、`glm` |
| `label` | 显示名称，默认使用 id |
| `enabled` | 默认 true；未配置凭据的示例来源默认 false |
| `api_key` | MiniMax / GLM 启用时必填，每个账号独立 |
| `endpoint` | MiniMax / GLM 可选完整 URL；要求 HTTPS，本机测试允许 HTTP loopback |
| `binary` | Antigravity 可执行文件路径，默认 `agy`，不通过 shell 执行 |
| `provider_instance_id` | 可选，填写 T3 Code 已有的 provider instance ID；不填则独立展示 |

支持多个 MiniMax / GLM 条目，例如 `minimax-personal`、`minimax-team`。账号状态和缓存按源隔离。Antigravity 使用本机 agy 的登录状态，多份相同 binary 配置并不代表多个登录账号，初期不做账号切换。

`api_token` 为空时只允许监听字面量 loopback IP。跨机器使用必须设置 token，远程访问时在服务前配置 HTTPS；本服务自身不提供 TLS。配置中的 Key 只发往指定来源，不跟随上游 HTTP 重定向。

解析会拒绝未知字段、重复 JSON 键、null、重复源 ID、非法时长与缺少凭据。真实配置已在 `.gitignore` 中忽略；不要将它加入版本控制。

## 接入 T3 Code

在 T3 Code 的用量源设置中添加 **HTTP** 来源：

- URL：`http://127.0.0.1:8787/v1/usage`
- 管理 Key / Token：填写本工具配置的 `api_token`；未配置时留空

对应 T3 Code 服务端配置结构如下，仅作为字段说明，不应覆盖整个现有设置文件：

```json
{
  "usageLimitSources": {
    "quota-mux": {
      "kind": "http",
      "label": "Quota Mux",
      "url": "http://127.0.0.1:8787/v1/usage",
      "managementKey": "与 config.json 的 api_token 一致",
      "enabled": true
    }
  }
}
```

URL 由 **T3 Code 服务端**请求；如果 T3 Code 在另一台机器，127.0.0.1 指向那台机器，需要改为 quota-mux 实际地址。

### API

- `GET /healthz`：进程存活检查，不鉴权；不代表所有来源成功。
- `GET /v1/usage`：T3 Code v1 原生额度响应。
- `GET /v1/status`：采集状态、最近尝试/成功时间、脱敏错误分类和 MiniMax 加成。

配置 token 时，后两个接口要求 `Authorization: Bearer <api_token>`。

```json
{
  "version": 1,
  "accounts": [
    {
      "id": "minimax-personal",
      "label": "MiniMax 个人",
      "windows": [
        {
          "id": "general-5h",
          "kind": "session",
          "label": "general · 5h",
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

`/v1/status` 的 state 为 `pending` / `ok` / `stale` / `error`，error 是 `timeout`、`http_failed`、`upstream_rejected`、`invalid_data`、`response_too_large`、`command_failed` 等固定分类。不会返回上游错误正文、命令 stderr 或凭据。

## 额度口径

- **Antigravity**：`(1 - remaining_fraction) × 100`，读取结构化 `command.data.groups[].buckets[]`。weekly 为周窗口，5h 为 session；1970-01-01 的重置时间不输出。
- **MiniMax**：`100 - current_*_remaining_percent`，即当前总额度的已用比例。加成 `*_boost_permille` 保留在诊断接口，例如 1500 表示基础额度的 1.5 倍；不能把按基础额度算出的 150% 直接发给 T3 Code（其范围为 0–100）。废弃的 *_count 字段不参与计算。优先根据 start_time / end_time 识别窗口长度，当前实测 general 为 5h、video 为 24h，24h 使用 kind=other；缺少窗口边界时按旧接口的 5h 口径。剩余毫秒换算为采集时刻的绝对重置时间。
- **GLM**：`(usage - remaining) / usage × 100`，unit=3 为小时窗口、unit=6 为周窗口；不使用 percentage 字段。其余窗口暂不支持，数据无效时返回采集失败。

MiniMax 默认端点为 `https://www.minimaxi.com/v1/token_plan/remains`，依据[官方 Token Plan FAQ](https://platform.minimaxi.com/subscribe/coding-plan)。它取代初期设计参考脚本中的旧路径；旧响应结构仍可解析，也可显式配置其他 endpoint，但未验证的站点不承诺可用。GLM 默认端点为 `https://bigmodel.cn/api/monitor/usage/quota/limit`。

## 验证

```bash
go test -race ./...
go vet ./...
go build -o bin/quota-mux ./cmd/quota-mux
```

测试无需真实 Key，不访问外部 API；会启动本机临时 HTTP 服务及测试用子进程。真实采集与 T3 Code 协议验证范围见 [docs/validation.md](docs/validation.md)。
