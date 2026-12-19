# Xuan

在自己的 Mac 上运行个人助手，用已配对的浏览器从电脑或手机访问。Mac 负责运行任务、调用模型和工具，并用 SQLite 保存会话、记忆、索引和审计。浏览器无需安装客户端；Mac 睡眠、退出或断网时，远程任务不可用。

## 用本地模型开始

在 macOS 13+ 上安装 Xcode 命令行工具（Swift 5.9+）、Go 1.26+、Node.js 22.13+ 和 Ollama。先启动 Ollama；严格本地模式需在 [Ollama 服务端设置 `OLLAMA_NO_CLOUD=1`](docs/installation.md#1-准备本地模型)。再从仓库根目录执行：

```sh
ollama pull qwen3.5:9b-mlx
bash apps/mac/bundle.sh
open apps/mac/.build/Xuan.app
```

在菜单栏选择「配对与本机设置…」→「浏览器配对」→「生成配对码」。打开 `http://127.0.0.1:8787`，填写设备名称和配对码。核对两端名称和短语后，在 Mac 勾选「已核对名称和短语」，保留默认权限，点击「确认配对」。试试输入「帮我列一份周末徒步清单」，检查并编辑计划，再开始执行。只需要本地服务或要换模型？见[安装与首次配置](docs/installation.md)。

## 使用边界

- 一个所有者可配对多个浏览器。不同浏览器能看到权限范围内的共享历史，不能当作隔离的多用户账号。只有任务发起端能审批和停止该任务。
- 默认仅用本地模型，不开放目录、联网、MCP 或命令。启用工具需同时满足 Mac 配置、设备授权和本次任务范围。写入前检查差异；停止不能撤销已经发生的操作。
- 可选 OpenAI 兼容、Claude、Gemini 端点。密钥在 Mac 钥匙串中管理；云端请求会把输入交给所选服务商，可能产生费用。
- 手机不能通过自己的 `127.0.0.1` 连接 Mac。远程访问需自有域名、证书、VPS 和反向隧道，浏览器 HTTPS 在 Mac 终止。不要将本机 HTTP 或管理接口映射到公网。

## 文档

- [安装、权限、撤销与恢复](docs/installation.md) · [Mac 菜单栏应用](apps/mac/README.md)
- [模型与钥匙串](internal/providers/README.md) · [中继和证书运维](docs/relay.md)
- [服务接口约定](docs/api.md) · [自动化测试与真机验收](docs/verification.md)
