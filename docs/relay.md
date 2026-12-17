# 自建中继：只把 HTTPS 转到 Mac

这是可选的手动配置，仓库不会安装 frp、申请证书、修改 DNS 或开放端口。只在 Mac 上使用时，不需要 VPS，也不要启用远程访问。

```text
浏览器 https://xuan.example.org:443
    → VPS frps TCP :443
    → 经 Mac frpc 主动连至 relay.example.org:7000 的双向 TLS 隧道
    → Mac xuand 127.0.0.1:8443（浏览器 HTTPS 在这里终止）

Mac 浏览器 → 127.0.0.1:8787（仅回环，仍需配对）
Mac 菜单栏 / xuand admin → 数据目录/admin.sock（仅本机 Unix 套接字）
```

VPS 能看到连接元数据、阻断或延迟流量，不应持有浏览器 HTTPS 私钥、聊天内容、模型凭据或设备会话。仍需信任 DNS、证书签发和主机管理链路；不要忽略浏览器证书警告。Mac 睡眠、断网或退出时中继不能代为工作。

## 准备两套独立证书

1. 自有域名 `xuan.example.org` 和 `relay.example.org` 的 A 记录指向 VPS 公网 IPv4。示例只监听 IPv4；未配置 IPv6 前不要发布 AAAA。浏览器域名应为纯 DNS 解析，不经过终止 HTTPS 的 CDN 或 HTTP 反向代理。
2. **浏览器证书只放在 Mac。** 在 Mac 通过支持 DNS-01 的 ACME 客户端申请 `xuan.example.org`，部署完整证书链 `fullchain.pem` 和私钥 `privkey.pem`。DNS 凭证仅授予所需记录的权限，交给 ACME 客户端保管，不交给 xuand、frp 或 VPS。禁止把私钥、令牌和实际配置提交到仓库。
3. **隧道用独立的私有 CA。** 使用专用 CA 签发 `relay.crt`（SAN `DNS:relay.example.org`，`serverAuth`）和 `mac.crt`（`clientAuth`）。每端在本机生成私钥和签名请求，只用 CA 签 CSR；CA 私钥离线保存。`tunnel-ca.crt` 是两端校验对方的 CA 公共证书，不能换成宽泛的公共信任库。仅为此隧道签发这两张终端证书。
4. 另外生成独立的随机隧道令牌（至少 32 个随机字节的十六进制文本），经安全渠道分发至两端的 `tunnel.token`。它不是配对码、模型密钥或浏览器令牌。目录仅运行用户可访问（`0700`），私钥和令牌文件仅该用户可读写（`0600`）。

## 模板与手动启用

两端使用同版 [frp](https://github.com/fatedier/frp/releases)（按 v0.72.1 的 TOML 字段编写，需要支持 `auth.tokenSource`）。校验发行包，复制模板到仓库之外，按实际情况更改域名、绝对路径和用户名：

| 机器 | 模板 | 同目录文件 |
| --- | --- | --- |
| VPS `/etc/frp/` | [frps.toml](../ops/relay/frps.toml) | `relay.crt`、`relay.key`、`tunnel-ca.crt`、`tunnel.token` |
| Mac `~/.config/xuan-relay/` | [frpc.toml](../ops/relay/frpc.toml) | `mac.crt`、`mac.key`、`tunnel-ca.crt`、`tunnel.token` |

VPS 防火墙仅为此服务开放 TCP `443`（浏览器）和 `7000`（隧道；可行时限制到 Mac 出口地址）。`443` 必须空闲。用无特权服务用户运行 frps，在服务管理器中仅授予绑定低端口所需权限。`allowPorts` 和 `maxPortsPerClient` 限制为一个 `443`；不要启用管理面板、HTTP 虚拟主机或额外代理。**绝不转发 `8787`、`admin.sock`、Ollama 或数据库。**

先在各自主机上检查配置，确认文件可读、证书用途及域名正确。`verify` 不等于真实握手测试。

```sh
# VPS
frps verify -c /etc/frp/frps.toml
# Mac
frpc verify -c "$HOME/.config/xuan-relay/frpc.toml"
```

在 Mac 用下列参数启动一份 xuand，不要与菜单栏已启动的实例共用同一数据目录并发运行。`-origin` 是浏览器实际访问的精确 HTTPS 来源（无末尾 `/`，标准端口不写 `:443`），不是隧道地址。

```sh
DATA="$HOME/Library/Application Support/Xuan"
TLS="$HOME/.config/xuan-https"
xuand -data "$DATA" -listen 127.0.0.1:8787 \
  -tls-listen 127.0.0.1:8443 -origin https://xuan.example.org \
  -cert "$TLS/fullchain.pem" -key "$TLS/privkey.pem"
```

经主机所有者确认后，分别用 `frps -c /etc/frp/frps.toml` 和 `frpc -c "$HOME/.config/xuan-relay/frpc.toml"` 运行。Mac 发起出站连接，无需在家庭路由器设置端口映射。在 Mac 另一终端设置相同的 `DATA`，检查和切换开关：

```sh
DATA="$HOME/Library/Application Support/Xuan"
xuand -data "$DATA" admin GET /admin/status
printf '%s' '{"enabled":true}' | xuand -data "$DATA" admin POST /admin/remote
```

首次配置默认关闭。关闭时即使 HTTPS 监听仍在，也会拒绝所有远端 HTTP 请求（403）。开关按公网来源持久化；移除或更改来源会清除旧远程授权，需要重新启用和配对。

## 配对、断线与撤销

- 在 Mac 生成邀请，手机打开 `https://xuan.example.org`，输入一次性配对码和设备名称。每次只保留一个未使用的邀请；5 分钟内必须完成配对，输错 5 次即作废。两端核对同一短语和设备名，再在 Mac 选择权限并确认。`chat` 必选，其余按需授权。名称由浏览器填写，不能作为身份凭据。不要分享邀请、待确认 ID 或会话 Cookie。
- 授权绑定浏览器配置和来源，不是硬件身份。浏览器持有 30 天有效的 `Secure`、`HttpOnly`、`SameSite=Strict` Cookie；本机 HTTP 回环使用独立的非 Secure Cookie。服务端仅持久化令牌摘要。清除 Cookie、过期或换浏览器需重新配对。管理接口只在用户私有目录的 `0600` 套接字上可用，同一系统用户下的进程仍需信任。
- 网络短暂中断后，仍有效的会话可重新拉取状态并按事件序号续读；不会因页面断开而自动停止任务。重启不恢复未完成的配对，也不会自动重放中断的写操作。接口详见 [API 约定](api.md)。
- 单台撤销会使其旧 Cookie 失效、断开事件流，并通知任务控制器取消活动任务和审批。关闭远程访问还会清除**所有远端设备、远端待配对、已批准未领取配对和未用邀请**，不影响已配对的本机浏览器。再次启用不会复活旧授权。已发生的外部操作不会回滚。

```sh
xuand -data "$DATA" admin GET /admin/devices
# 替换为实际设备 ID；不要填待配对 ID
printf '%s' '{"id":"DEVICE_ID"}' | xuand -data "$DATA" admin POST /admin/revoke
printf '%s' '{"enabled":false}' | xuand -data "$DATA" admin POST /admin/remote
```

若需完全停止公网连接，先关闭远程访问，再停用 frpc 和 VPS 入口。仅断开隧道不会撤销已有授权。

## 续期与验收

- 用 ACME 客户端的定时任务和 DNS-01 续期；签发成功后检查新证书的域名、有效期、证书链和配对私钥，使用临时文件和原子重命名替换 Mac 上的文件。xuand 至多每分钟在新 TLS 握手时重新读取一次；两文件不匹配或读取失败时暂留上一次可用证书。务必监控实际对外证书的到期日和序列号，失败时在旧证书过期前修复。隧道证书和令牌独立轮换，更新两端后重启相应 frp 进程。
- 用真实手机蜂窝网络核对浏览器看到的证书与 Mac 上一致；未配对访问 `/api/session` 应为 401，`/admin/status` 不可达。完成一轮配对，切换网络验证续读，再在 Mac 撤销：旧页应断流、旧会话不可重连；关闭远程开关后本机回环仍应可用。
- 无法连接先检查 Mac 唤醒状态、DNS、frp 证书链和隧道日志；403 检查开关和精确浏览器来源，401 检查是否过期或已撤销。不要为排障关闭证书验证、放宽来源检查或改为明文转发。Linux 单元测试不能替代这些公网和真机检查。
