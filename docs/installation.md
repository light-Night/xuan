# 安装与首次配置

建议先在 Mac 上用本地浏览器和 Ollama 跑通一次对话，再按需要开通工具、云模型或远程访问。以下命令从仓库根目录执行。构建时需要网络下载依赖；下载模型还需要足够的可用磁盘和内存。

## 1. 准备本地模型

安装 [Ollama](https://ollama.com/)。如需严格本地推理，必须给 **Ollama 服务进程** 设置 `OLLAMA_NO_CLOUD=1`，并使用下载到本机的模型。仅给 Xuan 或 `ollama pull` 设置变量不生效。下面两种启动方式选一种，不要同时占用 `11434` 端口：

- 终端方式：先退出 Ollama 桌面应用，在独立终端运行 `OLLAMA_NO_CLOUD=1 ollama serve` 并保持运行。
- Mac 桌面方式：完全退出 Ollama，执行 `launchctl setenv OLLAMA_NO_CLOUD 1`，再执行 `open -a Ollama`。这个设置只作用于当前登录会话，重新登录后需再次设置并重启 Ollama。

另开一个终端下载模型并检查名称：

```sh
ollama pull qwen3.5:9b-mlx
ollama list
```

核对列表中的完整名称（含标签）。可换成适合这台 Mac 的本地模型；使用自动工具时要选支持工具调用的模型。Ollama 端点填写 `http://127.0.0.1:11434`，不带 `/api/chat`，不要把这个端口暴露到公网。

## 2. 选择一种启动方式

需要 Go ≥ 1.26、Node.js 22.13+ 与 npm、`make`。Mac 应用还需 macOS 13+ 和提供 Swift 5.9+ 的 Xcode 命令行工具（`xcode-select --install`）。本机编译的应用使用临时签名，并非经 Apple 公证的发行包。

### Mac 菜单栏（推荐）

```sh
bash apps/mac/bundle.sh
open apps/mac/.build/Xuan.app
```

脚本自动构建嵌入 Web 的 Go 服务和 Swift 应用，把两者放入 `apps/mac/.build/Xuan.app` 并临时签名。菜单栏应用负责启动 `xuand`，不必另启独立服务。同一数据目录和端口只运行一份服务。参见 [Mac 说明](../apps/mac/README.md)。

### 独立服务（本地调试）

```sh
make build
./bin/xuand -listen 127.0.0.1:8787
```

`make build` 会将生产 Web 页面嵌入 `bin/xuand`；直接 `go build ./cmd/xuand` 的产物则从当前目录读取 `apps/web/dist`。Linux 可用于本地开发与模拟测试，不提供 macOS 钥匙串和菜单栏。

默认数据目录为 `~/Library/Application Support/Xuan`。调试可传 `-data /自己的/专用目录`，后续管理命令也必须在 `admin` 前传相同的 `-data`。管理命令只通过此目录内的 `admin.sock` 连接本机服务，无需也不应开放管理端口。

## 3. 首次配对与撤销

1. 在 Mac 菜单栏生成邀请码。独立服务可在第二个终端运行：

   ```sh
   ./bin/xuand admin GET /admin/status
   printf '%s\n' '{}' | ./bin/xuand admin POST /admin/invites
   ```

2. 在 Mac 浏览器打开 `http://127.0.0.1:8787`。使用状态命令返回的原始地址，不要交替使用 `localhost` 和 `127.0.0.1`。填写设备名称和配对码；配对码为一次性，有效期 5 分钟，生成新码会替换未用的旧码。
3. 在 Mac 查看待确认请求，核对名称和两端短语。只有完全一致时才授权。独立服务使用下列命令，将示例中的 `ID` 换成该请求的 `id`；拒绝时设置 `allow` 为 `false`。

   ```sh
   ./bin/xuand admin GET /admin/pending
   printf '%s\n' '{"id":"ID","allow":true,"permissions":["chat"]}' | ./bin/xuand admin POST /admin/confirm
   ```

4. 浏览器进入会话后，输入问题、检查计划、开始执行。创建计划不会自动开始运行。关闭页面不是停止任务；需要取消时，请从发起任务的浏览器点击停止。
5. 会话属于当前浏览器配置，并非硬件身份。更换浏览器、清除 Cookie、会话到期后需重新配对。丢失设备时在 Mac 上立即撤销。这里的 `ID` 是**设备** ID，不是配对请求 ID：

   ```sh
   ./bin/xuand admin GET /admin/devices
   printf '%s\n' '{"id":"ID"}' | ./bin/xuand admin POST /admin/revoke
   ```

不要公开分享配对信息、管理命令输出或数据目录。远程访问另需[配置中继与 HTTPS](relay.md)，并在 Mac 上启用远程访问、通过公网域名单独配对。中继文档中的 `xuand` 命令在仓库根目录可用 `./bin/xuand` 代替；已使用菜单栏应用时，请直接在「服务与远程」配置，不要重复启动服务。关闭远程访问会撤销远程会话，不会关闭本地服务。

## 4. 按需授权

| 需求 | Mac 端 | 浏览器端 |
| --- | --- | --- |
| 检索资料 | 先添加仅含测试文档的只读目录，建立索引；授予设备 `read` | 在任务范围选读取和目录，核对回答引用的路径、段落 |
| 保存摘要 | 为指定目录开启可写，另授予设备 `write` | 本次任务选写入和目录，检查目标及差异后再批准 |
| 长期记忆 | 授予 `memory` | 主动创建、修改或删除，按任务选择是否使用 |
| 云模型 | 配置端点和模型，将密钥保存到钥匙串；授予 `cloud` | 关闭仅本地，选择模型；发送本地材料前核对目的地与范围 |
| 网络、命令或 MCP | 只启用可信服务、固定命令模板和指定工具，按需授予 `network`、`command`、`mcp` | 关闭仅本地，只选择必要能力，每次检查实际参数 |

设备必须有 `chat`；追加权限时可撤销后按新范围重新配对。目录只选用业务所需的最小范围，不要选择整个主目录、密钥或 Xuan 数据目录。删除目录授权后应停止相关检索，但已进入旧会话的文字不会随索引删除。只对可信程序授予命令权限，允许调用一个程序并不等于对其行为进行沙箱隔离。

独立服务可用 `./bin/xuand admin GET /admin/config` 查看配置，按[管理接口](api.md)修改后通过 `PUT /admin/config` 提交**完整**对象；不要传密钥。修改文档后可用 `printf '%s\n' '{}' | ./bin/xuand admin POST /admin/reindex` 重建索引。云模型的端点格式和凭据规则见[模型配置](../internal/providers/README.md)。

## 故障与恢复

- **页面打不开**：先确认 Mac 已唤醒，`admin GET /admin/status` 返回正常；若端口已被占用，检查是否同时运行了菜单栏应用和独立服务。仅公网访问异常时，按[中继排查](relay.md)检查域名、证书有效期、隧道与远程开关。
- **配对失败**：确认浏览器允许保存本站 Cookie，在 Mac 重新生成邀请码。重启服务会使未完成的配对失效，不能靠刷新旧短语继续授权。
- **没有模型输出**：检查 `ollama list`、模型标签、服务地址、模型能力和可用内存。仅本地模式不会自动转向付费模型。查询云端问题时核对端点与钥匙串授权，不要在浏览器或日志中粘贴密钥。
- **离线或崩溃**：浏览器恢复连接后查看状态。服务重启会将运行中或等待审批的任务标为已中断，不自动重放。先检查实际文件、外部服务和执行历史，再决定是否建立新任务；已发生的副作用不会自动回滚。
- **迁移与备份**：先退出应用或停止独立服务，限制备份访问权限，保留整个专用数据目录（含 SQLite 相关文件）。密钥、授权目录内的原始文件和 TLS 私钥需另行管理。恢复后检查设备列表，撤销不再需要的授权；旧备份可能包含过时的授权记录。
