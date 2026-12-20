# 模型端点与 macOS 钥匙串

SwiftUI 使用 `SecItemAdd` / `SecItemUpdate` / `SecItemDelete` 操作当前用户的
**登录钥匙串**（非沙盒、非 Data Protection Keychain），不要启用 iCloud 同步。
本机配对网页的模型设置通过 `xuand` 调用 Security.framework 写入同一通用密码（Darwin + CGO；其他构建不保存密钥），不经命令行或环境变量传递。Go 服务按以下字段读取：

| 字段 | 值 |
| --- | --- |
| `kSecClass` | `kSecClassGenericPassword` |
| `kSecAttrService` | `app.xuan.providers` |
| `kSecAttrAccount` | **端点 `url` 本身**：去掉末尾所有 `/`，其余按原字符串保留，含协议、主机、可选端口和版本路径 |
| `kSecValueData` | API key 的 UTF-8 字节，无空白或换行，不含 `Bearer ` 前缀 |

例如，同一个 `https://api.openai.com/v1` 下的模型共享密钥；把原模型 ID
改指其他主机、端口或路径后，不得自动复制或继续使用原端点的密钥。
不以模型 ID 作账号。保存密钥前先确认目标 URL；只在 Mac 端写入钥匙串，
不要经管理接口、环境变量、命令行参数、普通偏好或日志传递密钥。
首次读取可能触发 macOS 钥匙串授权提示；用户拒绝时服务直接报错，不回退。

网页只在本机直连的 `POST /api/settings/models` 请求体中提交密钥，不写入 SQLite 或浏览器存储，不提供回读。验证完整路由后先写钥匙串，写入失败不发布模型。钥匙串和 SQLite 不是同一事务；若随后连接中断或数据库写入失败，密钥可能已经更新，请核对地址和模型配置后重试。

| `provider` | `url` 示例（不含请求路径） | 实际请求 |
| --- | --- | --- |
| `ollama` | `http://127.0.0.1:11434` | `/api/chat`，不用密钥 |
| `openai` | `https://api.openai.com/v1` | `/chat/completions` |
| `anthropic` | `https://api.anthropic.com/v1` | `/messages` |
| `gemini` | `https://generativelanguage.googleapis.com/v1beta` | `/models/{model}:streamGenerateContent?alt=sse` |

`model` 是服务商模型名（Gemini 不带 `models/`）。云端必须使用 HTTPS，
URL 不允许有凭据、查询或片段；本地 Ollama 仅允许显式回环 IP。
仅使用自己控制的 Ollama 实例和本地模型；在 Mac 的 Ollama 服务上设置
`OLLAMA_NO_CLOUD=1` 并重启 Ollama，以禁止服务自行联网推理。

## 配置与调用

模型可声明 `capabilities`。未设置或全零时采用以下基线；这是管理员声明的
能力，不是服务探测结果。按实际模型调整，例如纯文本模型把 `tools` 设为
`false`。`contextTokens` 是总上下文预算，包含预留输出。

```json
{"id":"local","name":"本地 Ollama","provider":"ollama","model":"qwen3.5:9b-mlx","url":"http://127.0.0.1:11434","capabilities":{"streaming":true,"tools":true,"cancellation":true,"contextTokens":8192}}
```

1. `providers.New(endpoints, nil)` 固定本次配置。`Route(req)` 按 `ModelID`
   或配置顺序匹配流式、取消、工具、上下文和 `LocalOnly`。指定模型不满足
   要求直接报错；发送失败、中断或超时均不会向其他模型重发。
2. 编排层必须把已拼入提示词的本地材料（记忆、文档、历史等）写入 `Scope`。
   `Route` 还会检查历史助手消息、工具声明和工具返回值。云端预览若包含
   `ApprovalDigest`，先向当前设备展示目标、范围及实际外发内容，经本任务
   限时单次批准后，由服务端填写 `req.Approval`。摘要只用于绑定请求，
   不是授权令牌；不可从浏览器接受，也不要跨任务复用。
3. `Stream(ctx, req, emit)` 复核绑定后才通过 `/usr/bin/security`
   读取密钥。取消 `ctx` 或让 `emit` 返回错误可停止流。文本实时交付；
   工具调用在流正常结束、参数完整且名称已声明后才交付，不执行工具。
   工具仍须经过独立授权，回填结果后重新路由和审批。

`go test -race ./internal/providers` 仅访问本地模拟服务器。跨平台测试不验证
真实登录钥匙串的访问提示，也不代表付费服务的实际模型可用。
