import type { Project, Session, Task } from './api'

export const MAX_HISTORY_TURNS = 12
const DEFAULT_CONTEXT_TOKENS = 262144

export type Thread = {
  id: string
  root: Task
  latest: Task
  turns: Task[]
  title: string
  project?: Project
  active: boolean
  updatedAt: string
  totalTokens: number
}

export type ContextStatus = {
  usedTokens: number
  limitTokens: number
  ratio: number
  completedTurns: number
  maxTurns: number
  level: 'ok' | 'warn' | 'full'
  reason: string
}

export type ProjectNewChatState = {
  allowed: boolean
  activeThread?: Thread
  reason: string
}

function estimateTextTokens(text: string): number {
  if (!text) return 0
  let nonAscii = 0
  let ascii = 0
  for (const ch of text) {
    if (ch.charCodeAt(0) > 0x7f) nonAscii++
    else ascii++
  }
  return nonAscii + Math.ceil(ascii / 4)
}

function parseMillis(iso: string): number {
  const value = Date.parse(iso)
  return Number.isNaN(value) ? 0 : value
}

// Groups related parent/child tasks into unified multi-turn conversations.
// Input tasks are ordered newest-first from the server snapshot.
export function buildThreads(tasks: Task[]): Thread[] {
  const byId = new Map<string, Task>()
  const order = new Map<string, number>()
  tasks.forEach((task, index) => {
    byId.set(task.id, task)
    order.set(task.id, index)
  })

  const rootCache = new Map<string, string>()
  function rootOf(task: Task): string {
    const cached = rootCache.get(task.id)
    if (cached) return cached
    const seen = new Set<string>([task.id])
    let cur = task
    while (cur.parentId && byId.has(cur.parentId) && !seen.has(cur.parentId)) {
      seen.add(cur.parentId)
      cur = byId.get(cur.parentId)!
    }
    for (const id of seen) rootCache.set(id, cur.id)
    return cur.id
  }

  const groups = new Map<string, Task[]>()
  for (const task of tasks) {
    const rootId = rootOf(task)
    const list = groups.get(rootId)
    if (list) list.push(task)
    else groups.set(rootId, [task])
  }

  const threads: (Thread & { rank: number })[] = []
  for (const [rootId, members] of groups) {
    const memberMap = new Map(members.map(t => [t.id, t]))
    const depthCache = new Map<string, number>()
    function depthOf(task: Task): number {
      const cached = depthCache.get(task.id)
      if (cached !== undefined) return cached
      let d = 0
      const seen = new Set<string>([task.id])
      let cur = task
      while (cur.parentId && memberMap.has(cur.parentId) && !seen.has(cur.parentId)) {
        seen.add(cur.parentId)
        cur = memberMap.get(cur.parentId)!
        d++
      }
      depthCache.set(task.id, d)
      return d
    }

    const turns = members.slice().sort((a, b) => {
      const da = depthOf(a)
      const db = depthOf(b)
      if (da !== db) return da - db
      const ta = parseMillis(a.createdAt)
      const tb = parseMillis(b.createdAt)
      if (ta !== tb) return ta - tb
      // Tasks arrive newest-first, so larger index means older turn.
      return (order.get(b.id) ?? 0) - (order.get(a.id) ?? 0)
    })

    const root = memberMap.get(rootId) ?? turns[0]
    const latest = turns[turns.length - 1]
    const active = turns.some(t => t.status === 'running' || t.status === 'waiting')
    let updatedAt = latest.updatedAt || latest.createdAt || ''
    let bestRank = order.get(latest.id) ?? Number.MAX_SAFE_INTEGER
    let totalTokens = 0
    for (const t of turns) {
      const r = order.get(t.id) ?? Number.MAX_SAFE_INTEGER
      if (r < bestRank) bestRank = r
      const ts = t.updatedAt || t.createdAt || ''
      if (parseMillis(ts) > parseMillis(updatedAt)) updatedAt = ts
      if (t.usage) totalTokens += t.usage.totalTokens
    }

    threads.push({
      id: root.id,
      root,
      latest,
      turns,
      title: root.prompt,
      project: latest.project ?? root.project,
      active,
      updatedAt,
      totalTokens,
      rank: bestRank,
    })
  }

  threads.sort((a, b) => {
    const ta = parseMillis(a.updatedAt)
    const tb = parseMillis(b.updatedAt)
    if (ta !== tb) return tb - ta
    return a.rank - b.rank
  })

  return threads.map(({ rank: _rank, ...thread }) => thread)
}

export function findThread(tasks: Task[], taskId: string): Thread | undefined {
  return buildThreads(tasks).find(thread => thread.turns.some(t => t.id === taskId))
}

export function getContextStatus(thread: Thread, session: Session): ContextStatus {
  const model = session.models.find(m => m.id === thread.latest.model)
  const limitTokens = model?.contextTokens && model.contextTokens > 0
    ? model.contextTokens
    : DEFAULT_CONTEXT_TOKENS
  // Turns before the latest notes are no longer sent to the model.
  const condensed = thread.turns.map(t => t.status === 'completed' && !!t.summary).lastIndexOf(true)
  const completedTurns = thread.turns.slice(Math.max(0, condensed))
    .filter(t => t.status === 'completed' && !t.compact).length

  let usedTokens = 0
  for (let i = thread.turns.length - 1; i >= 0; i--) {
    const u = thread.turns[i].usage
    if (u && (u.contextTokens || u.totalTokens)) {
      usedTokens = u.contextTokens || (u.promptTokens + u.completionTokens) || u.totalTokens
      break
    }
  }
  if (!usedTokens) {
    // Fallback estimate for legacy turns persisted before token tracking existed.
    const recent = thread.turns.slice(-MAX_HISTORY_TURNS)
    for (const turn of recent) {
      usedTokens += estimateTextTokens(turn.prompt) + estimateTextTokens(turn.answer)
    }
    if (usedTokens > 0) usedTokens += 256
  }

  const ratio = limitTokens > 0 ? Math.min(1, usedTokens / limitTokens) : 0
  const capabilityOverflow = thread.latest.status === 'failed' &&
    thread.latest.error === 'model lacks required capabilities'

  if (capabilityOverflow) {
    return {
      usedTokens: Math.max(usedTokens, limitTokens),
      limitTokens,
      ratio: 1,
      completedTurns,
      maxTurns: MAX_HISTORY_TURNS,
      level: 'full',
      reason: '当前对话上下文已超出模型限制，可带上要点发起新对话继续。',
    }
  }
  if (completedTurns >= MAX_HISTORY_TURNS) {
    return {
      usedTokens,
      limitTokens,
      ratio,
      completedTurns,
      maxTurns: MAX_HISTORY_TURNS,
      level: 'full',
      reason: `当前对话已达连续上下文上限（${MAX_HISTORY_TURNS} 轮），请压缩上下文，或带上要点发起新对话。`,
    }
  }
  if (ratio >= 0.9) {
    return {
      usedTokens,
      limitTokens,
      ratio,
      completedTurns,
      maxTurns: MAX_HISTORY_TURNS,
      level: 'full',
      reason: `上下文占用已达 ${Math.round(ratio * 100)}%，请压缩上下文，或带上要点发起新对话。`,
    }
  }
  if (ratio >= 0.75 || completedTurns >= MAX_HISTORY_TURNS - 2) {
    return {
      usedTokens,
      limitTokens,
      ratio,
      completedTurns,
      maxTurns: MAX_HISTORY_TURNS,
      level: 'warn',
      reason: completedTurns >= MAX_HISTORY_TURNS - 2
        ? `当前已连续对话 ${completedTurns}/${MAX_HISTORY_TURNS} 轮，上下文即将不足，可压缩上下文或发起新对话。`
        : `上下文占用已达 ${Math.round(ratio * 100)}%，即将不足，可压缩上下文或发起新对话。`,
    }
  }
  return {
    usedTokens,
    limitTokens,
    ratio,
    completedTurns,
    maxTurns: MAX_HISTORY_TURNS,
    level: 'ok',
    reason: '',
  }
}

export function getProjectNewChatState(projectThreads: Thread[], session: Session): ProjectNewChatState {
  if (!projectThreads.length) {
    return { allowed: true, reason: '' }
  }
  const latest = projectThreads[0]
  const ctx = getContextStatus(latest, session)
  const endedWithoutCompletion = ['failed', 'stopped', 'interrupted'].includes(latest.latest.status)
  if (ctx.level === 'warn' || ctx.level === 'full' || endedWithoutCompletion) {
    return {
      allowed: true,
      activeThread: latest,
      reason: ctx.reason || '上一轮对话已结束，可发起新对话。',
    }
  }
  return {
    allowed: false,
    activeThread: latest,
    reason: '当前项目已有可用对话且上下文充足，请在原对话中继续；上下文不足时可在此发起新对话。',
  }
}
