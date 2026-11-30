# 验证记录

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
