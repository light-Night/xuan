export type Device = { id: string; name: string; permissions: string[] }
export type Model = { id: string; name: string; provider: string; model: string; local: boolean; contextTokens?: number }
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
export type Attachment = { name: string; text: string }
export type Memory = { id: string; text: string }
export type MemoryCandidate = { id: string; taskId: string; text: string; createdAt: string; status: string }
export type Skill = {
  id: string
  name: string
  description: string
  keywords: string[]
  instructions: string
  scaffold?: string
  builtin: boolean
}
export type Audit = { seq: number; at: string; type: string; summary: string }
export type Schedule = {
  id: string
  deviceId: string
  cron: string
  prompt: string
  model: string
  localOnly: boolean
  permissions: string[]
  roots: string[]
  projectId?: string
  unattended: boolean
  enabled: boolean
  nextRunAt: string
  lastRunAt?: string
  lastTaskId?: string
  lastStatus?: string
  createdAt: string
}
export type Approval = { id: string; kind: string; summary: string; detail: string }
export type Pairing = { id: string; phrase: string; expiresAt: string }
export type Status = 'planned' | 'running' | 'waiting' | 'completed' | 'failed' | 'stopped' | 'interrupted'
export type PlanStepStatus = 'pending' | 'running' | 'waiting' | 'completed' | 'failed' | 'stopped'
export type PlanStep = {
  id: string
  title: string
  status: PlanStepStatus
  detail?: string
}
export type TokenUsage = {
  promptTokens: number
  completionTokens: number
  totalTokens: number
  contextTokens?: number
  estimated?: boolean
}
export type TaskSpec = {
  prompt: string
  parentId: string
  localOnly: boolean
  model: string
  roots: string[]
  permissions: string[]
  useMemory: boolean
  attachments?: Attachment[]
  fast?: boolean
  compact?: boolean
  carryFrom?: string
}
export type Task = TaskSpec & {
  id: string
  project?: Project
  deviceId: string
  skill?: Skill
  steps: string[]
  plan?: PlanStep[]
  status: Status
  reason: string
  thinking?: string
  summary?: string
  answer: string
  error: string
  createdAt: string
  updatedAt: string
  citations: Citation[]
  approval: Approval | null
  usage?: TokenUsage
}
export type Snapshot = { tasks: Task[]; seq: number }
export type StreamEvent = { seq: number; taskId: string } & (
  | { type: 'task'; task: Task }
  | { type: 'delta'; text: string }
  | { type: 'thinking'; text: string }
  | { type: 'deleted' }
)
export type UsageSummary = {
  promptTokens: number
  completionTokens: number
  totalTokens: number
  requests: number
  estimatedRequests: number
}
export type ModelUsage = {
  modelId: string
  modelName: string
  model: string
  provider: string
  local: boolean
  promptTokens: number
  completionTokens: number
  totalTokens: number
  requests: number
}
export type DailyUsage = {
  date: string
  promptTokens: number
  completionTokens: number
  totalTokens: number
  requests: number
}
export type UsageModel = {
  modelId: string
  modelName: string
  model: string
  provider: string
  local: boolean
}
export type TokenStats = {
  summary: UsageSummary
  byModel: ModelUsage[]
  daily: DailyUsage[]
  models: UsageModel[]
}

export const statuses: Record<Status, string> = {
  planned: '待执行', running: '执行中', waiting: '待审批', completed: '已完成',
  failed: '执行失败', stopped: '已停止', interrupted: '已中断',
}
export const grants: Record<string, string> = {
  chat: '对话', read: '读取文件', write: '写入文件', network: '网络访问',
  command: '白名单命令', mcp: 'MCP 工具', cloud: '云端模型', memory: '长期记忆',
  web: '读取网页', search: '联网搜索', browser: '操作浏览器',
}
export const scheduleStatuses: Record<string, string> = {
  started: '已触发', unavailable: '设备不可用', busy: '忙碌跳过', error: '执行出错',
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
  ['tool: incorrect project root', '模型指定了错误的项目目录。请使用相对项目文件夹的路径。'],
  ['tool: path not found or wrong type', '找不到指定路径，或文件与目录类型不符。请核对相对路径和文件名。'],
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

const protocolReasons = new Map([
  ['invalid_frame', '模型响应格式错误。'],
  ['missing_done', '模型响应缺少结束标记。'],
  ['stream_limit', '模型响应超过大小限制。'],
  ['tool_index', '模型返回的工具调用序号无效。'],
  ['tool_id', '模型返回的工具调用标识重复或不一致。'],
  ['tool_arguments', '模型返回的工具参数不是完整的 JSON 对象。'],
  ['tool_not_declared', '模型请求了本次未提供的工具，请检查任务范围和模型的工具支持。'],
  ['tool_limit', '模型一次请求的工具数量过多。'],
])

export function describeError(message: string) {
  const code = /^invalid or incomplete model stream \[([a-z_]+)\]$/.exec(message)?.[1]
  if (code && protocolReasons.has(code)) return `${protocolReasons.get(code)}（${code}）`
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
export const formatTokens = (n: number) => Math.max(0, Math.round(n)).toLocaleString('zh-CN')
export function formatCompactTokens(n: number) {
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(n >= 10_000_000 ? 0 : 1)}M`
  if (n >= 10_000) return `${(n / 1_000).toFixed(0)}k`
  if (n >= 1_000) return `${(n / 1_000).toFixed(1)}k`
  return String(Math.max(0, Math.round(n)))
}
