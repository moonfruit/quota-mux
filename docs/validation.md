# 验证记录

## gingkoo（2026-12-25）

在 macOS arm64 上使用 Go 1.27.5 构建后，以临时回环端口、独立缓存和仅含 gingkoo 来源的配置运行。配置经管道传入，未修改本机常用配置。直接使用 IAM 访问令牌请求门户额度曾返回 HTTP 401。实际运行的 Go 采集器通过 OIDC 登录，无需浏览器或 Cookie，连续两次采集成功。`/v1/status` 返回 `ok`，`/v1/usage` 返回 `Weekly` 窗口，已用百分比保留小数，重置时间转换为 UTC。临时服务已正常停止，缓存文件权限为 0600，响应、缓存和服务日志未发现明文 IAM 令牌。

模拟 HTTP 测试覆盖会话复用、旧会话被拒绝后只重新登录一次、网络故障时保留会话、异常跳转、`state` 不匹配、不同账号与凭据轮换。未等待真实会话自然到期，未做 T3 Code 界面验证。

## 早期验证环境

日期：2026-11-30。机器：macOS / arm64；Go：go1.27.4。目标最低版本为 Go 1.24，尚未在最低版本或 Linux 真机运行。

## 自动化测试

- 配置严格校验、多个源的凭据独立、未知/重复字段和错误脱敏。
- Antigravity 四窗口解析、1970 重置时间、命令参数、失败/超时/输出上限。
- MiniMax 多账号 HTTP 鉴权、百分比/加成、毫秒重置、5h 文本与 24h 视频窗口；认证/业务/格式失败、重定向和大响应。
- GLM 构造响应的 credits 计算、小时/周窗口、不支持和畸形响应。
- 快照 pending→ok→stale→expired→recovery、账号隔离、返回值深拷贝、原重置时间不变。
- HTTP 认证、GET 限制、空数组、1 MiB 限制、慢源不阻塞快源、单源无重叠、超时与退出取消。

执行 `go test -race ./...`、`go vet ./...`、`go build -o bin/quota-mux ./cmd/quota-mux`。最终结果在实施计划的执行记录中登记。

## 真实来源及 HTTP 验证

使用构建出的二进制、临时 loopback 端口、配置文件中的 token，从 `/v1/status` 和 `/v1/usage` 读取真实结果。完成后临时进程已停止。

- Antigravity：真实 `agy -p '/usage' --output-format json`，2 组、4 个窗口，状态 ok。
- MiniMax：用户指定的 `claude-mini.env` 为 SOPS 文件；在工具外解密并解析文件内引用，将最终订阅 Key 写入本地 `config.json`。运行时不读取此 env 文件或凭据环境变量。
- MiniMax 成功返回 general / video 两组，共 4 个窗口；general 为 5h，video 为 24h。周加成为 1500，T3 Code 返回当前额度已用百分比，诊断接口单独保留加成。
- 本次快照读取约 0.56 ms，仅为本机一次采样，不是性能基准。
- 本地 config.json 权限为 0600，包含真实 Key 和随机 API token，不进入示例、日志、文档或测试 fixture。
- agy 首次初始化曾超过 30 秒，随后直接运行及服务内运行成功；实际本地配置 timeout 使用 60s，示例默认仍为 30s。API 读取不会等待该初始化。

MiniMax 默认端点根据[官方 Token Plan FAQ](https://platform.minimaxi.com/subscribe/coding-plan)更新为 `https://www.minimaxi.com/v1/token_plan/remains`。原有 hook 脚本未修改；旧路径返回失败时，最初使用了未解密的配置值，因此不能据此断言旧路径已不可用。

真实验证只使用一个 MiniMax 账号；两个不同账号的凭据及缓存隔离由本机 HTTP 测试证明，未声称拥有两个真实订阅账号。

## T3 Code 协议验证

从本机 `/Applications/T3 Code (Beta).app` 0.1.13 的 app.asar 提取实际 `HttpQuotaResponse` schema 与依赖到临时目录，通过其 `decodeUnknownSync` 解码本工具的真实 HTTP 响应。

结果：version=1，accounts=2，windows=8；另将 usedPercent 改成 101，解码器正确拒绝。

这是实际客户端协议解码验证。没有修改 T3 Code 设置，也没有操作 T3 Code UI，不声称 UI 已接入。

## 未验证范围

- GLM 没有真实 API Key，默认禁用，仅实验性实现。
- 没有真实第二个 MiniMax / GLM 订阅账号。
- 没有验证 MiniMax 国际站、Windows 子进程树退出、Linux 真机或跨主机 HTTPS 部署。

## 最终验收

最终修复后的 `go test -race -count=1 ./...`、`go vet ./...`、`go build -o bin/quota-mux ./cmd/quota-mux` 均退出 0。独立审阅发现的两项 Important（输出上限被 ReaderFrom 绕过、配置大小写别名覆盖）均已先通过失败测试复现再修复，并验证 4 MiB 边界。最终构建再次真实采集成功，T3 Code 解码器再次接受 2 个账号、8 个窗口；临时服务已停止。

## 历史阶段：请求触发与可省略配置（调度已被下节替代）

这一阶段取消启动采集和周期轮询，改为 `/v1/usage` 按需触发异步刷新。refresh_interval 表示最小采集间隔，当时默认 5m。loopback 监听可省略 api_token，MiniMax endpoint 有默认值，agy 未配置 binary 时从 PATH 和常见路径自动查找。

新增/更新测试覆盖空闲与只读诊断不采集、请求触发、冷却期间并发合并、冷却结束后无请求不采集、慢源与快源独立、失败冷却、未授权请求不触发、停止取消，以及 PATH 优先、回退跳过不可执行文件、显式路径错误不回退。完整 race 测试、vet 和构建通过。

真实请求验证：本地配置省略 api_token、MiniMax endpoint、agy binary，服务空闲及读取 status 时无采集；首次 usage 请求约 0.43 ms 返回并触发采集；两源最终 ok，共 8 个窗口；连续 15 次读取没有更新采集时间。临时服务已停止。独立只读审阅未发现重要问题。

## 当前调度：空闲、活跃和额度重置

按用户最终指定的频率实现：启动采集；空闲每 1h；每次有效用量 GET 后活跃 1h，期间每 5m；每源任何两次采集之间从完成起至少 1m。已知窗口重置后预留 1s 余量尽早刷新；处于冷却期时保留需求，到期自动补发。默认 max_stale 改为 2h。本地配置及公开模板均移除了 minimax-team、glm-personal 占位来源，本地只保留两个启用来源；公开模板的 MiniMax 因没有 Key 仍禁用。

自动化测试覆盖启动和空闲定时采集、请求激活后无后续 HTTP 请求仍定时采集、活跃期到期和延长、所有窗口中最早重置、冷却后自动补发、慢采集跨重置点、已尝试的过期边界不循环、并发请求合并、失败间隔、慢源与快源独立及取消退出。时间边界采用固定时间计算测试；实际定时器采用缩短时长测试，没有等待真实 1h 周期或供应商的真实重置点。

`go test -race -count=1 ./...`、`go vet ./...`、`go build -o bin/quota-mux ./cmd/quota-mux` 均退出 0（darwin/arm64）。

最终二进制真实验证（包含零倒计时修复）：临时 loopback 服务使用原有两源配置，未访问 usage 之前两源均已成功；省略 token、MiniMax endpoint、agy binary 的路径全部可用。首次 usage 读取约 0.42 ms，返回 2 个账号、8 个窗口，连续 15 次读取未改变采集时间。临时进程 SIGTERM 后退出码 0。T3 Code 0.1.13 安装包中实际 HttpQuotaResponse 解码器接受该响应。

T3 provider 关联：能力接口确认本机 MiniMax 实例 ID 为 claudeAgent_claude_minimax、Antigravity 为 antigravity；安装包 ThreadRouteView 客户端按 account.providerInstanceId 与 provider 实例 ID 精确匹配，未设置时仍在独立用量列表展示。本次没有修改 T3 Code 设置或自动填写本地 provider 关联，没有声称实际 UI 已接入。

凭据检查：32 个受版本控制或待加入的文件未发现本地真实 Key 或 Key 格式泄露；config.json 仍被忽略且权限 0600。

独立静态审阅发现一项 Important：MiniMax 持续返回零倒计时时，每次用当前时间构造 resetsAt，会使空闲源永久按最小间隔刷新。解析测试及模拟 HTTP→实际采集器→调度的回归测试均先复现失败（下一次间隔错误地为 1m），再修复为零倒计时不输出未来边界、保留额度百分比。其余审阅路径未发现重要问题；该修复由上述回归测试验证，没有声称 reviewer 再次审阅过修复。

## Provider 默认关联及本地 ID 更新

省略 provider_instance_id 时默认使用源 id，显式值优先，显式空字符串保持独立展示。配置解析校验 T3 ProviderInstanceId 的 ASCII 字母开头、字母数字/下划线/连字符、最长 64 字符约束。回归测试先确认旧实现未默认关联，再验证默认、覆盖、空字符串及非法 ID；完整 race 测试、vet 和构建通过。

本地配置和公开模板的源 ID 更新为 antigravity、claudeAgent_minimax。本地配置实际加载后生成的账号快照，通过安装包原生 HttpQuotaResponse 解码器校验；这是配置及协议验证，本轮未重复调用真实用量上游。

T3 的 MiniMax 实例同步改为 claudeAgent_minimax，更新收藏、模型偏好及文本生成选择，并复制对应的 6 个凭据存储项，原配置及原凭据保留备份。运行中的 T3 能力接口已返回新 ID 且 canRunChildTask=true，确认无需重启 T3 即可加载新实例；未发送实际模型请求。两个历史会话的当前选择已通过 T3 接口更新；另一个 full-access 会话超出当前 auto 调用者权限，接口拒绝修改，需用户在该会话中手动选择新实例。历史运行记录保持原样，未直接写数据库。

## 窗口展示及磁盘缓存

Antigravity 四个已知窗口使用 Gemini · 5h、Gemini · Weekly、Claude · 5h、Claude · Weekly 的名称和顺序，ID 与数值不变；未知窗口保留在后面。MiniMax 模型组首字母大写，周窗口使用 Weekly。

默认在配置文件旁保存 .quota-mux-cache.json，恢复快照、成功/尝试/开始时间、活跃期、失败分类及中断采集的重试时间。测试覆盖重启不重复采集、账号 Key 变更导致缓存隔离、展示配置更新不清空用量、冷却后重置补刷、异常/正常中断恢复、损坏/缺失/过期缓存及配置路径防覆盖。独立审阅发现的两项问题均已修复并回归：重置时间不能提前覆盖中断恢复截止时间；缓存截止时间必须与记录的时长及时间戳一致，防止损坏年份将采集推迟数百年。未宣称修复后的代码再次通过 reviewer 复审。

最终 go test -race -count=1 ./...、go vet ./...、go build 均退出 0。使用最终二进制及临时配置，连续启动两次：本机 mock MiniMax 与测试 agy 各只被调用一次；第二次响应与第一次完全相同，采集时间未变，标签顺序正确；缓存权限 0600，内容不含测试 Key。恢复后的 HTTP 响应通过安装包原生 T3 解码器。测试进程均已停止。本轮未重复访问真实上游，也未进行 T3 UI 验证。

## 默认缓存目录改用 XDG

默认路径改为 $XDG_CACHE_HOME/quota-mux/cache.json；XDG_CACHE_HOME 未设置、为空或是相对路径时回退到 ~/.cache/quota-mux/cache.json，macOS 同样适用。显式 cache_file 优先；相对路径基于配置文件目录；空字符串关闭。旧项目目录缓存不自动迁移。

路径测试先确认旧实现不满足新默认值，再验证 XDG 绝对路径、空值及相对路径回退、配置绝对/相对路径覆盖、关闭缓存和配置文件防覆盖。go test -race -count=1 ./...、go vet ./...、go build 均退出 0（darwin/arm64）。最终二进制使用临时 XDG_CACHE_HOME 连续启动两次：缓存位于指定目录，配置文件旁没有生成缓存；响应及采集时间一致，测试 agy 和本机 mock MiniMax 各仅调用一次，缓存权限 0600 且不含测试 Key。临时进程均已停止，没有访问真实上游或修改用户缓存目录。

## 升级至 Go 1.27 并迁移新语法与标准库 API

`go.mod` 与构建要求升级为 Go 1.27（`go 1.27.0`），移除二进制中 Go 1.24 兼容模式的 `DefaultGODEBUG` 降级项。代码迁移至 Go 1.25–1.27 支持的语法与标准库 API：配置解析、采集解码、HTTP 响应与磁盘缓存迁移至 `encoding/json/v2` 与 `encoding/json/jsontext`（缓存通过 `encoding/json.FormatDurationAsNano(true)` 与 `json.Deterministic(true)` 保持磁盘格式与状态比对兼容，`Status.Experimental` 及缓存时长字段改用 `omitzero`）；并发等待改用 `sync.WaitGroup.Go`；指针构造改用 `new(expr)`；测试迁移至 `httptest.NewTestServer` 与 `t.Context()`，并补充 `/v1/status` 对 `experimental` 字段 `omitzero` 行为的断言。

`go fix -diff ./...` 无额外建议，`go vet ./...`、`go test -race -count=1 ./...` 与 `go build` 均通过（go1.27.4，darwin/arm64）。
