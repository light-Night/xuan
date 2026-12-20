export type Device = { id: string; name: string; permissions: string[] }
export type Model = { id: string; name: string; provider: string; model: string; local: boolean }
export type Session = {
  device: Device
  csrf: string
  models: Model[]
  manageModels?: boolean
  roots: { id: string; name: string; writable?: boolean }[]
}
export type Project = { id: string; name: string; root: string; path: string }
export function projectPath(session: Session, project: Project) {
  const root = session.roots.find(r => r.id === project.root)
  return [root?.name || project.root, project.path].filter(Boolean).join('/')
}
export type Citation = { root: string; path: string; paragraph: number; text: string }
export type Memory = { id: string; text: string }
export type Audit = { seq: number; at: string; type: string; summary: string }
export type Approval = { id: string; kind: string; summary: string; detail: string; expiresAt: string }
export type Pairing = { id: string; phrase: string; expiresAt: string }
export type Status = 'planned' | 'running' | 'waiting' | 'completed' | 'failed' | 'stopped' | 'interrupted'
export type TaskSpec = {
  prompt: string
  parentId: string
  localOnly: boolean
  model: string
  roots: string[]
  permissions: string[]
  useMemory: boolean
}
export type Task = TaskSpec & {
  id: string
  project?: Project
  deviceId: string
  steps: string[]
  status: Status
  reason: string
  answer: string
  error: string
  createdAt: string
  updatedAt: string
  citations: Citation[]
  approval: Approval | null
}
export type Snapshot = { tasks: Task[]; seq: number }
export type StreamEvent = { seq: number; taskId: string } & (
  | { type: 'task'; task: Task }
  | { type: 'delta'; text: string }
)

export const statuses: Record<Status, string> = {
  planned: '待执行', running: '执行中', waiting: '待审批', completed: '已完成',
  failed: '执行失败', stopped: '已停止', interrupted: '已中断',
}
export const grants: Record<string, string> = {
  chat: '对话', read: '读取文件', write: '写入文件', network: '网络访问',
  command: '白名单命令', mcp: 'MCP 工具', cloud: '云端模型', memory: '长期记忆',
  web: '读取网页', search: '联网搜索',
}

const errorLabels = new Map([
  ['invalid model configuration', '模型配置无效，请在 Mac 上检查配置。'],
  ['invalid model request', '模型请求无效。'],
  ['model unavailable', '所选模型暂不可用。'],
  ['model lacks required capabilities', '模型不支持此任务所需的能力或上下文长度。'],
  ['cloud models disabled in local mode', '仅本地模式下无法使用云端模型。'],
  ['cloud transfer requires approval', '未获准向云端发送数据。'],
  ['model credential unavailable in macOS Keychain', '无法读取钥匙串中的模型凭据，请在 Mac 上检查。'],
  ['model service request failed', '模型服务请求失败，请检查 Mac 上的模型配置和服务状态。'],
  ['invalid or incomplete model stream', '模型返回的数据无效或不完整。'],
  ['tool: denied', '工具操作未获授权。'],
  ['tool: invalid input', '工具参数无效。'],
  ['tool: approval expired', '操作审批已过期。'],
  ['tool: file changed; request a new approval', '文件已更改，请重新审批。'],
  ['tool: size limit exceeded', '工具输入或输出超过大小限制。'],
  ['tool: operation failed', '工具执行失败。'],
  ['invalid knowledge input', '内容无效，请检查长度和格式。'],
  ['memory not found', '记忆已不存在，请重新打开长期记忆。'],
  ['context deadline exceeded', '请求超时，请检查执行记录。'],
])

export function describeError(message: string) {
  return errorLabels.get(message) ?? message
}

export class HttpError extends Error {
  constructor(public readonly status: number, message: string) {
    super(message)
  }
}

export function errorText(error: unknown) {
  return error instanceof HttpError && error.message
    ? describeError(error.message)
    : '无法连接到 Mac，请检查网络和 Xuan 服务后重试。'
}

export function createClient(csrf?: string, onUnauthorized?: () => void) {
  return async function api<T>(path: string, method = 'GET', data?: object): Promise<T> {
    const headers = new Headers()
    if (method !== 'GET') {
      headers.set('Content-Type', 'application/json')
      if (csrf) headers.set('X-CSRF-Token', csrf)
    }
    const response = await fetch(`/api/${path}`, {
      method, headers, cache: 'no-store', credentials: 'same-origin', mode: 'same-origin', redirect: 'error',
      body: method === 'GET' ? undefined : JSON.stringify(data ?? {}),
      // The login Keychain may require confirmation on this Mac.
      signal: AbortSignal.timeout(path === 'settings/models' && method === 'POST' ? 90_000 : 20_000),
    })
    if (!response.ok) {
      if (response.status === 401 || (path === 'session' && response.status === 403)) onUnauthorized?.()
      const body = await response.json().catch(() => null)
      throw new HttpError(response.status, body?.error || `请求失败 (${response.status})`)
    }
    return response.json()
  }
}

export type Client = ReturnType<typeof createClient>
export const unauthenticated = createClient()
export const taskPath = (id: string) => `tasks/${encodeURIComponent(id)}`
export const formatTime = (at: string) => new Date(at).toLocaleString('zh-CN', {
  month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit', second: '2-digit',
})
