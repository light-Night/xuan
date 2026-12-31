# 个人 Agent 改造方案（W1–W6）

> 定位：xuan 是**本机单用户的个人 AI agent**。所有改动遵循四条底线：
> 1. 本地优先，云端外发仍走审批；
> 2. 不破坏现有安全模型（三层权限 ∩ 审批 ∩ 审计）；
> 3. 数据只存本地 SQLite / 本地模型；
> 4. 单机、单人，不引入多用户、多设备同步、多 agent 协作。

## 本机可用模型

| 模型 | 用途 | 说明 |
| --- | --- | --- |
| `qwen3.5:9b-mlx` | 主对话 / 规划 | 工具调用、规划 |
| `gemma4:12b-mlx` | 备选对话 | 备选 / 长文 |
| `embeddinggemma-2:740m` | **向量嵌入** | 仅用于 W3 检索，不做生成 |

---

## W1 稳定性与安全兜底（P0）

### W1a 模型请求重试（同端点、不重放）
- 现状：`Router.Stream` 单次请求，失败直接返回 `ErrUpstream`（`internal/providers/stream.go`）。
- 设计约束：保留现有「interruptions never replay prompts on another model」审计承诺。
  重试**只在同一 endpoint、同一审批绑定内**，且**只针对尚未产生任何输出**的失败。
- 规则：
  - 记录 `emitted`，一旦向调用方 emit 过 Text/Thought/ToolCall/Usage 就不再重试；
  - 可重试：HTTP 429、HTTP 5xx、连接类传输错误；
  - 不可重试：协议错误（`ErrProtocol`）、调用方取消/超时、已 emit 后的任何错误；
  - 有限次 + 指数退避（默认 2 次 / 200ms 起），全程尊重 `ctx`。
- 不默认做「云端失败自动切本地」：跨模型重放会破坏审计承诺，`emitted==false` 时才允许作为可选开关。
- 配置：`providers.New(..., providers.WithRetry(retries, backoff))`，默认 `retries=2 / backoff=200ms`。
- 验收：`stream_test.go` 新增「503×2 后成功」「协议错误不重试」「已 emit 不重试」用例。

### W1b 浏览器 SSRF 补齐
- 现状：`browserURL()` 仅校验 scheme/host；`webURL()` 已有完整公网校验（`internal/tools/web.go`）。
- 改动：
  - 抽出共享的 host 判定，`webURL` 与 `browserURL` 复用；
  - `browser.open` 校验阶段 + `runBrowser("open")` 双重校验（防导航前被替换）；
  - 默认拒绝内网/环回/元数据地址（含 `169.254.169.254`）；
  - 本地调试用 `Config.AllowLocalhostBrowser`（默认 false）。
- 验收：`web_test.go` 式用例迁到 `browser_test.go`，覆盖元数据、回环、`.local` 域名。

### 横切：配置化
把散落硬编码（`maxTurns`、`taskBudget`、并发上限、每轮工具上限、回答上限、上下文阈值、`streamIdle`）下沉到 `Config`，默认值保持不变。

---

## W2 自动记忆沉淀（P0）

- 目标：任务完成后自动沉淀「值得长期记住」的少量事实，但不违背 `knowledge` 的「记忆须用户确认，绝不自动推断」硬约束。
- 方案：**候选 + 一键确认**。
  1. 任务 `completed` 后，用任务模型抽取 0–3 条候选，写入候选表（**不改** `knowledge_memories`）；
  2. 前端在对话结束处展示「是否记住这些？」卡片；
  3. 确认后才写入 `knowledge_memories`，进入 `RelevantMemories` 检索。
- 数据模型：新表 `knowledge_memory_candidates(id, task_id, text, created_at, status)`，`status ∈ pending/confirmed/dismissed`。
- 改动：`knowledge`（候选 CRUD）、`agent`（完成任务时 `suggestMemories`）、`server`（`/api/memory-candidates`）、`web`（候选卡片）。
- 成本控制：每任务一次、限 3 条、近 7 天相似去重；仅在设备有 `memory` 权限且非 `Fast` 时触发。
- 开关：`Config.MemoryAutoSuggest`（默认开）。

---

## W3 混合检索（P1）

- 现状：纯 FTS5 关键词；记忆检索为字符串包含。
- 设计：本地 embedding + 两段式检索。
  - `providers.Embed(ctx, model, texts)` 走 Ollama `/api/embeddings`，**仅本地**（本机用 `embeddinggemma-2:740m`）。
  - 索引写入新表 `knowledge_embeddings(chunk_key, model, vec BLOB)`；
  - 检索：FTS 粗排前 K=200 → 向量余弦重排 → RRF 融合；FTS 空命中走全量向量兜底；
  - `RelevantMemories` 同升为 embedding 打分。
- 降级：模型不可用/未配置时自动回退纯 FTS。
- 配置：`Config.Embedding{Enabled, Model}`（默认关，需显式选 `embeddinggemma-2:740m`）。

---

## W4 高频工具补齐（P1）

| 工具 | 说明 | 优先级 |
| --- | --- | --- |
| `grep` | 项目内正文搜索，返回 `path:行 + 片段`，只读预批准 | 高 |
| `delete` / `move` | 项目内文件删除/移动，走审批 + 写权限 + 审计 | 中 |
| `document` | 纯本地解析 PDF/Word/Excel/PPT 为文本，受 `MaxBytes` | 中 |

统一按现有模式扩展：`types.go` 加 `Kind` → `Permissions.allows` → `engine.go` 校验分支 → 实现文件 → `execute.go` 注册 schema → 对应 `*_test.go`。

---

## W5 定时/主动任务（P1）

- 单机本地 cron-like 调度，到点以一个已配对设备身份自动创建并运行任务。
- 安全：自动任务仍受三层权限 + 审批；写/网络/命令等敏感操作**仍人工审批**；无人值守仅限 read/search/本地模型。
- 数据模型：`schedules(id, device_id, cron, prompt, model, local_only, permissions, roots, project_id, enabled, next_run_at, last_run_at, last_task_id, unattended)`。
- 组件：`store`（CRUD + due）、`agent.Scheduler`（30s ticker，复用 `AutoRun` 路径）、`server`（`/api/schedules`）、`web`（面板）。
- 重启语义：对齐 `recover()`，重算 `next_run_at`，**不补跑**错过的任务。

---

## W6 前端体验补齐（P2）

- **附件上传**：`Composer` 附件/拖拽 → `/api/attachments` → `Spec.attachments[]` → `prepare()` 注入文本类附件；一期只做文本类（图片多模态留二期）。
- **编辑/重新生成**：复用现有 `ParentID/CarryFrom` 串联模型，改动小、收益高。
- **深色模式**：`:root` CSS 变量加 `[data-theme=dark]` + `localStorage` + 跟随 `prefers-color-scheme`。
- 二期工程化：`useApiCall` hook、Error Boundary、对话内搜索、代码块复制、导出对话。

---

## 落地顺序

1. **P0**：W1（重试 + SSRF）→ W2（记忆沉淀）
2. **P1**：W3 → W4（grep → delete/move → document）→ W5
3. **P2**：W6

每步验收：`go test ./...` + Playwright（`tests/*.spec.mjs`）。新增表统一 `CREATE TABLE IF NOT EXISTS`，行为开关默认值与现状一致，保证可灰度、可回滚。

## 明确不做
跨设备同步、多用户、多 agent 协作、默认跨模型重放、云向量库/云 embedding。
