# Xuan v1 integration contract

`xuand -data DIR -listen 127.0.0.1:8787` (default DIR `~/Library/Application Support/Xuan`).
Default HTTP is loopback-only, origin `http://127.0.0.1:8787`, still requires pairing.
Optional **additional** HTTPS listener: `-tls-listen 127.0.0.1:8443 -cert FILE -key FILE -origin https://your.domain`.
Local admin uses HTTP over Unix socket `DIR/admin.sock` (0600), no browser access; for Swift and scripts `xuand -data DIR admin GET /admin/devices` or `xuand -data DIR admin POST /admin/invites` with JSON on stdin prints response JSON (nonzero on failure).
All endpoints use JSON; 2xx success (`{"ok":true}` unless noted), errors `{"error":"message"}`. Opaque string IDs, RFC3339 UTC timestamps. No keys in configuration or responses. The only credential input is the write-only field on the direct-local model settings route.

## Browser

Same-origin cookies, `Content-Type: application/json` and `Origin` on POST/PUT/DELETE. Include `X-CSRF-Token: <csrf>` for mutations except pairing. GET `/api/session` → `{"device":{"id":"…","name":"…","permissions":["chat","read","write","network","command","mcp","cloud","memory"]},"csrf":"…","models":[{"id":"local","name":"Local","provider":"ollama","model":"qwen3.5:9b-mlx","local":true}],"roots":[{"id":"notes","name":"Notes"}]}`; 401 unpaired. `chat` required for all paired endpoints.

* POST `/api/pair/start` `{"code":"…","name":"iPhone"}` → `{"id":"…","phrase":"…","expiresAt":"…"}`.
* POST `/api/pair/poll` `{"id":"…"}` every 2s → `{"status":"pending"}` or `{"status":"approved"}` (sets cookie; fetch session), `{"status":"denied"}` or `{"status":"expired"}`. Treat any 4xx as failed pairing. POST `/api/logout` `{}` revokes current device.
* GET `/api/tasks` → `{"tasks":[Task,…]}` newest first, shared across paired browsers. GET `/api/tasks/{id}` → Task. POST `/api/tasks` `{"prompt":"…","model":"local","localOnly":true,"permissions":["read","write"],"roots":["notes"],"useMemory":false,"parentId":""}` → Task in `planned` status; only `prompt` required. Default localOnly true; no optional permissions or roots by default. Optional `parentId` continues a completed task. Optional `carryFrom` starts a new conversation from notes on the one ending at that task, which may also have failed or stopped; it needs the same grants and project as `parentId` and cannot be combined with it. `compact: true` with `parentId` adds a turn that only condenses the conversation. No execution before run. Only initiating device may change/approve/stop.
* POST `/api/tasks/{id}/run` `{"steps":["…","…"]}` → `{"ok":true}` (edited plan). POST `/api/tasks/{id}/stop` `{}`. POST `/api/tasks/{id}/approve` `{"id":"approval-id","allow":true}`.
* GET `/api/events?after=0` SSE, supports `Last-Event-ID`, global increasing integer `id`, default `message` event, JSON data `{"seq":1,"taskId":"…","type":"task","task":Task}` (full replacement incl pending approval) or `{"seq":2,"taskId":"…","type":"delta","text":"…"}` (append to `answer`). Initial GET `/api/tasks` also returns `seq` for stream cursor. Re-fetch on reconnect if needed. GET `/api/tasks/{id}/audit` → `{"events":[{"seq":1,"at":"…","type":"planned","summary":"…"}]}` (no token deltas).
* GET `/api/memories` → `{"memories":[{"id":"…","text":"…"}]}`. POST `/api/memories` and PUT `/api/memories/{id}` `{"text":"…"}` → `{id,text}`; DELETE `/api/memories/{id}`. GET `/api/search?q=…&root=notes` → `{"citations":[Citation,…]}`.

```json
{"id":"…","deviceId":"…","parentId":"","prompt":"…","model":"local","localOnly":true,"permissions":["read"],"roots":["notes"],"useMemory":false,"steps":["…"],"status":"planned","reason":"…","answer":"","error":"","createdAt":"…","updatedAt":"…","citations":[{"root":"notes","path":"day.md","paragraph":2,"text":"…"}],"approval":{"id":"…","kind":"write","summary":"…","detail":"diff or outgoing data"}}
```

Task `approval` null when absent or viewed by a different device. Status `planned|running|waiting|completed|failed|stopped|interrupted`. Local only disables network, cloud, MCP and command. Each cloud request needs separate approval, including requests containing just the prompt and plan, and each follow-up containing tool results. Sharing and continuing a task require at least its task permissions and `memory` if used. `read` plus selected roots enables automatic retrieval. `memory` is required for memory CRUD; `read` for keyword search (omit `root` to search all authorized folders).

Ordinary chats use `read(root,path)`, `write(root,path,content)` and `edit(root,path,old_text,new_text)` with paths relative to an authorized root. Project chats instead use `list(path)`, `find(query)`, `read(path)`, `write(path,content)` and `edit(path,old_text,new_text)` relative to the pinned folder. The server binds the project root; an explicit legacy root must match its exact ID. `list(".")` returns one level of non-hidden names (`/` marks directories), excluding symlinks. The result has `entries` and `truncated` (up to 128 entries scanned and 2048 bytes of names). It requires project read permission. `find(query)` returns matching project-relative names. `edit` replaces one exact unique occurrence of `old_text` with `new_text` after confirmation.

When `read`, `list`, `find`, `web` or `search` fails (missing file, size limit, timeout, unavailable page), the task records a `tool_error` audit event and tells the model, which may try something else. This applies only to exchanges made up entirely of those tools, and the task fails after three consecutive exchanges in which every call failed. Paths outside the grant, denied or expired approvals, and any failed `write`, `command` or `mcp` call stop the task and are never retried automatically.

Condensing asks the task's own model for notes on the earlier turns, with the usual approval for cloud models, and stores them in the task's `summary`. Later requests send the latest `summary` instead of everything before it. A task also condenses first when more than 12 turns, or 70% of the model's context, would otherwise be sent. The original turns stay in the history.

Keyword search and automatic retrieval match file and folder names as well as text; a name match cites the file's first paragraph.

A task may use up to 24 model turns; the last one asks for an answer without further tools. It may work for one hour, excluding time spent waiting for approval. A model request fails after ten minutes without any data; there is no limit on the total length of a response that keeps streaming.

Other tools are `search(query)`, `web(url)`, `command(name,args)` and `mcp(server,name,arguments)`. Only the selected, authorized tools are advertised. An approval stays pending until you decide; stopping the task, revoking the device or restarting the daemon ends it, and it is not restored after restart. An interrupted task is never resumed automatically; verify external effects before retrying.

Stream failures may include a fixed reason in `Task.error` and the audit summary, e.g. `invalid or incomplete model stream [missing_done]`. Other codes are `invalid_frame`, `stream_limit`, `tool_index`, `tool_id`, `tool_arguments`, `tool_not_declared` and `tool_limit`. Reasons never include returned tool names, arguments or raw response bodies.

### Model settings

Session field `manageModels` is true only for direct local paired browsers. Access requires the local HTTP origin, loopback peer, origin-bound local cookie, no forwarding headers, and the usual CSRF checks on mutation. HTTPS (including tunnels with loopback peers) is denied on all three routes. Local `chat` grants model management, not extra task capabilities; `/api/session` still omits cloud models unless the device has `cloud`. Model mutations do not change grants, folders, indexes or active jobs' routing and approval snapshots.

* GET `/api/settings/models` → `{"revision":"…","models":[{"id":"…","provider":"ollama","name":"Local","model":"qwen3.5:9b-mlx","url":"http://127.0.0.1:11434"}]}`. First entry is preferred.
* POST `/api/settings/models` → same result. Send `{"revision":"…","action":"save","fields":{"provider":"openai","name":"Chat","model":"gpt-4.1","url":"https://api.openai.com/v1"},"key":"…"}`; include `id` to edit. `key` is required for a new cloud endpoint, omitted to reuse an existing address's Keychain entry, never accepted for Ollama. No key is copied when changing endpoints. Use `{"revision":"…","action":"default","id":"…"}` or `"action":"remove"` for an existing entry. Keep at least one model. Re-fetch on stale revision (409). Changing a model target allocates a fresh ID so old plans cannot silently use the new destination.
* GET `/api/settings/ollama` → `{"url":"http://127.0.0.1:11434","tags":["qwen3.5:9b-mlx",…]}` from the first configured local Ollama service, or its standard address. No arbitrary discovery target, redirects or API keys.

### Projects

Paired browsers with `read` share available projects in the Mac's SQLite database. Projects are immutable references to existing folders, not additional grants. The browser uses a root ID from `/api/session` and a slash-separated relative path, never the absolute Mac path.

* POST `/api/folder-requests` `{"action":"add"}` asks the Mac to open its folder picker, even with zero roots. For an existing root, send `{"action":"revoke","root":"notes"}` or use `read` (make read-only) or `write` (enable write requests; requires device `write`). The browser cannot send a path or grant consent. Returns `{"id":"…","status":"pending","expiresAt":"…"}`. One pending request per host, two minutes; device revocation or restart invalidates it.
* GET `/api/folder-requests/{id}` polls the requesting device's status (`pending|denied|failed|expired|approved`); DELETE cancels pending consent. After approval refresh `/api/session`; successful `add` returns `root` (new read-only ID or existing grant for the same folder). Grants affect all devices within their permissions; policy changes cancel running jobs. Revoking a grant removes its index, not files, history, or other grants.
* POST `/api/folders` `{"root":"notes","path":""}` → `{"folders":["spring",…],"binding":"…"}`. Empty path selects the root. Repeat with `path:"spring"` to enter a subdirectory. Only immediate directories are listed; absolute paths, dot components, backslashes and symlink selections are rejected. Send the opaque binding for the **current** folder when creating the project. It detects stale selections and is not a credential.
* POST `/api/projects` `{"name":"Spring","root":"notes","path":"spring","binding":"…"}` → Project `{"id":"…","name":"Spring","root":"notes","path":"spring"}`. Name must be nonblank, at most 64 characters after trimming. GET `/api/projects` → `{"projects":[Project,…]}`, newest first, excluding unavailable or rebound folders.
* POST `/api/tasks` may specify `projectId` together with `permissions` including `read` and `roots` containing only that project's root ID. Returned Task snapshots include `project` for project chats. Continuations inherit it and cannot change projects. Both planning and execution validate the binding and host policy. Ordinary chats omit `projectId`.

Project retrieval filters the index before ranking and verifies sources within the project. Citation paths returned to browsers remain root-relative; model file arguments are project-relative under that same root ID. Write previews identify the full root-relative target. Project commands use a pinned folder descriptor as cwd. Command templates, per-operation consent, local-only mode and device permissions are unchanged. This scope does not sandbox an external MCP service or restrict separately authorized browser-wide knowledge searches.

### Schedules

Paired browsers with `chat` manage scheduled tasks stored in the Mac's SQLite database, shared across the host's devices. A schedule fires only while the daemon is running; a window missed while it was down is skipped, not replayed. Each run starts an ordinary task that re-checks the owning device's live grants, permissions and approval rules.

* GET `/api/schedules` → `{"schedules":[Schedule,…]}` newest first. POST `/api/schedules` and PUT `/api/schedules/{id}` `{"cron":"0 9 * * *","prompt":"…","model":"local","permissions":["read"],"roots":["notes"],"projectId":"","unattended":true,"localOnly":true,"enabled":true}` → Schedule; DELETE `/api/schedules/{id}`. POST `/api/schedules/{id}/run` `{}` → Task, launched now under the requesting device's grants.
* `cron` is a five-field expression (minute hour day-of-month month day-of-week), accepting `*`, `a`, `a-b`, `a,b` and a `/step` suffix on any of them, plus `@hourly @daily @midnight @weekly @monthly @yearly @annually`. It is validated on write. Day-of-week accepts `0`–`7` where `0` and `7` both mean Sunday; when both day fields are restricted a day matches if either does.
* `permissions` must be a subset of the device's own grants and may only name `read`, `write`, `network`, `command`, `mcp`, `cloud` or `memory`; `roots` must be authorized root IDs, and any `projectId` must sit under them. Unattended runs are pinned to `localOnly: true` and may hold only `read` and `memory`, since nobody is present to approve an operation. An empty `model` uses automatic routing.
* `lastStatus` is a fixed code — `started`, `unavailable`, `busy` or `error` — and never carries paths, prompts or model output. `unavailable` means the owning device was revoked or no longer holds a required grant; `busy` means the host already had eight running tasks. `nextRunAt`, `lastRunAt` and `lastTaskId` describe the most recent attempt.

```json
{"id":"…","deviceId":"…","cron":"0 9 * * *","prompt":"…","model":"local","localOnly":true,"permissions":["read"],"roots":["notes"],"projectId":"","unattended":true,"enabled":true,"nextRunAt":"…","lastRunAt":"…","lastTaskId":"…","lastStatus":"started","createdAt":"…"}
```

## Local admin only

* GET `/admin/folder-request` → `{"pending":null}` or `{"pending":{"id":"…","action":"add","device":"…","remote":false,"expiresAt":"…"}}`; `?wait=1` waits up to 45 seconds. Existing-grant changes also include `target` (the host-only root record). POST `/admin/folder-request` `{"id":"…","allow":false}` denies; after explicit host consent use `allow:true`, including `path` (absolute resolved directory chosen on Mac) **only** for add. The Mac app uses this private socket even when its settings window is closed.
* GET `/admin/status` → `{"url":"http://127.0.0.1:8787","origin":"","remote":false}`. POST `/admin/remote` `{"enabled":false}` (HTTPS off by default).
* POST `/admin/invites` `{}` → `{"code":"…","expiresAt":"…"}`. GET `/admin/pending` → `{"pending":[{"id":"…","name":"…","phrase":"…","expiresAt":"…"}]}`. POST `/admin/confirm` `{"id":"…","allow":true,"permissions":["chat","read"]}`. GET `/admin/devices` → `{"devices":[{"id":"…","name":"…","permissions":["chat"],"expiresAt":"…"}]}`. POST `/admin/revoke` `{"id":"…"}`.
* GET `/admin/config` returns below object; PUT `/admin/config` replaces whole object, cancels active tasks, persists and applies immediately. POST `/admin/reindex` `{}` rebuilds authorized index. Provider names `ollama|openai|anthropic|gemini`; Keychain service `app.xuan.providers`, account = exact cloud `url` including version prefix with all trailing `/` removed. Empty search URL disables search. Search (`GET ?q=…`) and Streamable HTTP MCP service URLs require HTTPS or loopback and no configured query. Optional `embedding` `{"enabled":true,"model":"embeddinggemma-2:740m"}` enables local-only vector reranking of search results through the same loopback Ollama endpoint; it is off unless enabled with a downloaded model, a vector-model change rebuilds the index, and a missing model degrades silently to keyword search.

```json
{"models":[{"id":"local","name":"Local","provider":"ollama","model":"qwen3.5:9b-mlx","url":"http://127.0.0.1:11434"}],"roots":[{"id":"notes","name":"Notes","path":"/absolute/path","writable":false}],"commands":[{"name":"example","path":"/usr/bin/uname","args":["-a"]}],"mcp":[{"name":"example","url":"https://example.org/mcp","tools":["lookup"]}],"searchURL":"","embedding":{"enabled":false,"model":"embeddinggemma-2:740m"}}
```
