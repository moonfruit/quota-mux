# quota-mux 初期设计（已确认）

## 目标和范围

用 Go 实现一个独立的模型订阅额度聚合服务，供 T3 Code 已有 HTTP 用量源直接读取。首期完整实现 Antigravity 和 MiniMax；GLM 提供实验性适配器和离线测试，明确没有真实 Key 验证。用户列出的三类来源均纳入范围，前两类为完整交付对象。

订阅源与 API Key 全部由配置文件管理，不读取或回退到环境变量。MiniMax、GLM 允许配置多个账号；各账号有稳定 ID、独立 Key、采集状态及缓存。Antigravity 初期使用本机 agy 已登录账号，不实现自动登录或账号切换。

不实现模型请求代理、Key 轮换、用量计费、数据库、管理界面或修改 T3 Code 本身。初版已按用户要求建立本地 Git 仓库并提交；后续修改不自动推送或发布。

## 已核实的依据

- 本机 `T3 Code (Beta).app` 的 package.json 版本为 `0.1.13`。
- 应用内 `packages/contracts/src/providerUsageLimits.ts` 定义了 `HttpQuotaResponse`，响应必须包含 `version: 1` 和 `accounts` 数组。
- 应用内 `src/usage/UsageLimitSources.ts` 对配置 URL 直接发 GET；可使用 `Authorization: Bearer <managementKey>`；不跟随重定向；超时 10 秒；响应限制 1 MiB。
- 本机执行 `agy -p '/usage' --output-format json` 成功，返回 `status: SUCCESS` 和 `command.data.groups[].buckets[]`。实测包括 Gemini、Claude/GPT 两组，各有 weekly、5h 窗口。
- `/Users/moon/Workspace.localized/env/bin/claude-hooks/minimax-usage.py` 使用 `coding_plan/remains`，已弃用的次数字段不能作为用量依据。当前模型组为 `general`、`video` 等。
- 同目录 `glm-usage.py` 使用 `quota/limit`，按 unit 3 / 6 区分小时 / 周窗口。

以上 T3 Code 证据来自本机安装包源码检查，不等同于新服务已经通过 T3 Code 实际接入验证。

## 实现方式选择

1. **按 API 请求实时采集**：结构简单，但 agy 和网络请求可能触发 T3 Code 的 10 秒超时，并重复查询上游。
2. **异步采集、内存快照（采用）**：启动采集后采用空闲/活跃自适应刷新，并在已知额度重置后尽早采集；API 返回内存中的结果，订阅源之间互不阻塞。
3. **定时任务写文件、独立 HTTP 服务**：可跨进程共享，但增加部署和状态同步成本，当前没有需求。

用户于 2026-11-30 确认继续，按方案 2 及以下默认值实施。

## 配置

采用 JSON，使用 Go 标准库严格解析，拒绝未知字段、重复源 ID、非法时长、未知类型和启用来源缺少必要凭据等错误。配置在启动时加载，修改后重启生效；第一版不做热重载。

```json
{
  "listen": "127.0.0.1:8787",
  "refresh_interval": "1m",
  "active_refresh_interval": "5m",
  "idle_refresh_interval": "1h",
  "activity_window": "1h",
  "timeout": "30s",
  "max_stale": "2h",
  "sources": [
    {
      "id": "antigravity",
      "type": "antigravity",
      "label": "Antigravity",
      "enabled": true
    },
    {
      "id": "claudeAgent_minimax",
      "type": "minimax",
      "label": "MiniMax 个人",
      "enabled": false,
      "api_key": ""
    }
  ]
}
```

源省略 `provider_instance_id` 时默认使用源 `id`；显式配置优先，显式空字符串则独立展示。有效关联 ID 须满足 T3 的 64 字符 slug 约束。MiniMax / GLM 支持可选 `endpoint` 完整 URL，默认使用已核实的国内接口，其他站点仅表示可配置，不承诺已验证。

`binary` 可省略，运行时先从 PATH 查找 agy，失败再依次检查 `/opt/homebrew/bin/agy`、`/usr/local/bin/agy`、`/usr/bin/agy`、`~/.local/bin/agy`、`~/bin/agy`。显式配置时不回退。直接执行固定参数，不经过 shell，也不接收 API 调用者提供的命令。API Key 不从环境变量读取；agy 自身继续使用本机已有登录状态，而不是让 quota-mux 处理其凭据。

提供无真实 Key 的 `config.example.json`；真实 `config.json` 加入忽略规则，文档建议权限为 0600。日志和 HTTP 响应不输出 Key、Authorization、上游原始错误体或命令 stderr。

## T3 Code API

`GET /v1/usage` 返回 T3 Code 原生协议，无自定义外层包装：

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
          "label": "General · 5h",
          "usedPercent": 25,
          "resetsAt": "2026-11-30T08:00:00Z"
        }
      ]
    }
  ]
}
```

一个启用订阅源对应一个 account，源内的模型组对应不同 windows。window.kind 仅使用 `session` / `weekly` / `monthly` / `other`，usedPercent 必须为 0–100 的有限数。可选 providerInstanceId 来自显式配置或默认的源 id；时间使用 RFC 3339。不返回未知的模型绑定字段。

另提供 `GET /healthz` 表示进程可用，以及 `GET /v1/status` 查看各源 `pending` / `ok` / `stale` / `error`、最近成功与尝试时间、经脱敏的错误分类及 MiniMax 加成信息。诊断接口与额度接口共用 Bearer token；健康检查仅返回最少状态。配置了 api_token 时必须匹配，未配置仅允许绑定 loopback。

T3 Code 的配置示例：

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

这里只交付配置说明，不自动修改用户现有 T3 Code 设置。

## 各采集器

### Antigravity（完整）

使用有超时和输出大小限制的子进程执行指定命令，检查退出码、status 和 command.name，然后解析结构化 groups/buckets，不解析人类可读 response 文本。`usedPercent = (1 - remaining_fraction) × 100`；weekly 映射 weekly，5h 映射 session，其余明确映射 other。

保留 bucket.id 作为窗口稳定 ID；已知窗口按 Gemini · 5h、Gemini · Weekly、Claude · 5h、Claude · Weekly 排列并命名，未知窗口保留在后面。校验 fraction 在 0–1 范围内，异常数据作为失败而非伪装成 0%。缺失及 Unix epoch 的重置时间不输出（实测未使用的窗口可能返回 1970-01-01）。

### MiniMax（完整，多账号）

默认 GET `https://www.minimaxi.com/v1/token_plan/remains`，每个源使用自己的 Bearer Key。检查 HTTP 状态及 `base_resp.status_code == 0`，保留全部返回模型组。

5h 和 weekly 分别读取 `current_interval_remaining_percent`、`current_weekly_remaining_percent`，T3 Code 的 `usedPercent = 100 - remaining_percent`。这表示当前总配额已用比例；不能照搬旧脚本中按基础额度计算、加成后可能超过 100% 的展示值。

`*_boost_permille` 用于诊断数据，缺失按 1000；正值 `remains_time` / `weekly_remains_time` 按毫秒转换为采集时刻起算的绝对重置时间。零倒计时不提供未来重置点，防止每次读取都产生新边界而持续最小间隔刷新。已废弃的 *_count 字段完全不参与额度计算。缺失字段不默认成“额度耗尽”；没有任何有效窗口的响应视为失败。

### GLM（实验性，多账号）

默认 GET `https://bigmodel.cn/api/monitor/usage/quota/limit`，每源独立 Bearer Key，检查 success。读取 data.limits[]，unit=3 使用 number 表达小时窗口，unit=6 表达周窗口；`usedPercent = (usage - remaining) / usage × 100`，不采用可能口径不同的 percentage。nextResetTime 为 epoch ms。

usage 为零、字段缺失或无法解释的条目不能伪造额度；无有效窗口则返回诊断错误。默认禁用，仅提供脱敏构造数据的离线验证，README 明确标注没有真实 Key 验证。

## 调度与故障

启动时恢复用户缓存目录中的 quota-mux/cache.json，只有缺少有效记录或已到期的源才采集。默认目录取绝对路径的 XDG_CACHE_HOME，未设置、为空或是相对路径时回退到 ~/.cache（macOS 同样适用）。cache_file 显式配置优先，相对路径以配置文件目录为基准，空字符串关闭磁盘缓存；不展开配置值中的 ~ 或环境变量。缓存保存窗口、采集时间、失败分类、活跃期和中断恢复截止时间，并按记录继续原有调度。默认空闲间隔 1h；每次有效 `GET /v1/usage` 将活跃期延长到此后 1h，期间每 5m 刷新。定时器根据下一次周期刷新、活跃期结束和所有窗口的 resetsAt 调度，重置后预留 1s 余量尽早补刷。每源任何两次采集之间至少间隔 refresh_interval（默认 1m，从前次完成起算），每源最多一个在途任务；重置早于冷却结束时保留需求，到间隔结束自动补发。用采集开始时间判断是否已覆盖重置点，避免慢采集跨越重置却返回旧数据时漏刷。已经尝试过的旧边界不会造成重试风暴，失败后的普通重试也遵守当前刷新模式。

没有有效重置时间的窗口依靠普通刷新，不猜测未知周期。仅用量 GET 延长活跃期，诊断、健康、错误方法、未授权请求不延长；T3 Code 的自动用量 GET 同样计入请求。默认 max_stale 为 2h，以适应空闲间隔。所有时长必须为正，且 min <= active <= idle。

上游 HTTP、子进程分别受 timeout 限制，退出时通过 context 取消。内存快照由锁保护，HTTP 处理不等待上游；未完成首次采集时可以返回等待状态。

T3 Code HTTP 账号协议没有每账号 error 或 stale 字段，因此：

- 首次采集尚未完成：保留账号，windows 为空，label 加“等待采集”。
- 失败但有不超过 max_stale 的历史成功结果：保留历史窗口，label 加“缓存/采集失败”；不把旧重置时间重新起算。
- 无历史成功或历史数据过期：windows 为空，label 加“采集失败/缓存过期”。
- `/v1/status` 保留准确时间和错误类别，恢复成功后去掉临时标签。

一个源失败不影响其他源。正常返回 HTTP 200 和合法快照；服务内部无法生成合法响应或超出 T3 Code 的 1 MiB 上限时返回错误，绝不截断成损坏 JSON。结果按配置顺序稳定排列。

## 验证与交付标准

1. 真实 Antigravity 响应结构的脱敏 fixture，验证多组、两种窗口、零使用 epoch 时间、失败、超时、畸形 JSON 和输出上限。
2. MiniMax mock HTTP 服务验证两个账号各自收到正确 Key、并发时缓存不串号、加成归一化、毫秒重置、认证失败、业务失败、缺失字段和超时。
3. GLM 构造 fixture 验证解析，不将其称为真实可用性证明。
4. 服务测试覆盖 T3 Code 完整响应协议、认证、快速缓存读取、故障和过期、配置严格校验、关闭取消；执行 go test -race、go vet、构建。
5. 用本机 agy 和有效 MiniMax Key 执行新服务的真实采集和 HTTP 查询。MiniMax 凭据尚未确定，若现有配置没有可授权使用的 Key，则通过安全输入机制获取，不能以 mock 通过替代真实验证。
6. 若能直接调用安装包中 T3 Code 的实际 decoder，追加协议校验；无论是否执行，必须区分结构校验和实际 T3 Code UI 接入。未接入 UI 不声称 UI 验证通过。
7. 交付源代码、示例配置、中文 README（构建启动、T3 Code 接入、账号配置、字段口径、实验性范围）、测试和实际验证记录。真实凭据不进入测试数据或交付文档。

目录划分、错误类型命名、测试组织和 Go 最低版本等细节留给实现阶段决定；优先标准库，初期无运行期外部依赖。

## 实施期间按实测修订

- 用户后续要求命令行改用 Cobra：CLI 引入 Cobra 依赖，支持 `--config` / `-c`，兼容原 `-config`。采集器、配置解析与 HTTP 服务继续使用标准库。

- MiniMax 默认 URL 改为官方 Token Plan FAQ 当前记录的 `https://www.minimaxi.com/v1/token_plan/remains`，真实请求成功；不修改已有 hook 文件，也不假定原路径一定失效。
- MiniMax interval 根据 start_time/end_time 识别时长：实测 general=5h、video=24h。24h 映射 T3 Code 的 other；缺少边界时保留 5h 默认口径。
- 本机 agy 首次初始化曾超过 30s，因此本地真实配置 timeout 为 60s；示例和缺省值仍为 30s。
- 真实 MiniMax 配置文件使用 SOPS，并通过变量引用指向 Key。在一次性准备步骤中解密、解析引用，再将最终值写入 config.json；服务运行期不增加 SOPS、env 依赖。

## 磁盘缓存补充

缓存记录以源 ID、type、API Key、endpoint、binary 的 SHA-256 摘要隔离，不落盘原始 Key/Token。label/provider 关联仍使用当前配置。缓存采用有版本 JSON、8 MiB 上限、0600 临时文件和原子替换；解析或写入失败使用内存状态并输出固定错误。恢复在途采集时等待保存的超时及当前最小间隔，正常取消按最小间隔重试；重置任务不得绕过此下限。恢复时间还须与保存时长及时间戳一致，防止损坏日期让采集长期停住。Run 串行写入，磁盘 I/O 不持有快照锁。单进程使用一个缓存，CLI 内部更换登录账号需清除对应缓存。
