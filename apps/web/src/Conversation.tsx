import { useEffect, useMemo, useRef, useState } from 'react'
import Markdown from 'react-markdown'
import remarkGfm from 'remark-gfm'
import {
  AlertTriangle, Check, ChevronDown, Circle, FileClock, FolderOpen, ListChecks, LoaderCircle,
  Minimize2, PencilLine, Play, Plus, RefreshCw, ShieldAlert, Square, Trash2, X,
} from 'lucide-react'
import {
  describeError, errorText, formatCompactTokens, formatTime, grants, projectPath,
  statuses, taskPath, type Audit, type Client, type PlanStep, type Project, type Task,
} from './api'
import { Citations, CopyButton, ErrorNote, Modal } from './Shared'
import { Composer } from './Composer'
import { findThread, getContextStatus } from './threads'
import type { PageProps } from './Workspace'

const eventLabels: Record<string, string> = {
  ...statuses, retrieval: '知识检索', tool: '工具调用', result: '工具结果', tool_error: '工具返回错误',
  condense: '整理对话要点', condensed: '要点已整理',
  approved: '已批准', denied: '已拒绝',
}

function AuditLog({ api, task }: { api: Client; task: Task }) {
  const [events, setEvents] = useState<Audit[]>([])
  const [error, setError] = useState('')
  useEffect(() => {
    let closed = false
    api<{ events: Audit[] }>(`${taskPath(task.id)}/audit`)
      .then(data => {
        if (!closed) {
          setEvents(data.events ?? [])
          setError('')
        }
      })
      .catch(e => { if (!closed) setError(errorText(e)) })
    return () => { closed = true }
  }, [api, task.id, task.status, task.updatedAt])
  return <>
    <ErrorNote message={error} />
    <ol className="timeline">
      {events.map(ev => <li key={ev.seq}>
        <h3>{eventLabels[ev.type] ?? ev.type}<time>{formatTime(ev.at)}</time></h3>
        <p>{ev.summary}</p>
      </li>)}
    </ol>
  </>
}

function stepItems(task: Task): PlanStep[] {
  if (task.plan?.length) return task.plan
  const fallbackStatus = task.status === 'completed'
    ? 'completed'
    : task.status === 'failed'
      ? 'failed'
      : task.status === 'stopped' || task.status === 'interrupted'
        ? 'stopped'
        : task.status === 'running'
          ? 'running'
          : 'pending'
  return task.steps.map((title, i) => ({ id: `legacy-${i}`, title, status: fallbackStatus }))
}

function StepIcon({ status }: { status: PlanStep['status'] }) {
  switch (status) {
    case 'completed': return <Check />
    case 'running': return <LoaderCircle className="spin" />
    case 'waiting': return <ShieldAlert />
    case 'failed': return <X />
    case 'stopped': return <Square />
    default: return <Circle />
  }
}

function PlanStepList({ items }: { items: PlanStep[] }) {
  return <ol className="plan-steps">
    {items.map(step => <li key={step.id} className={`plan-step st-${step.status}`}>
      <span className="plan-step-icon" aria-hidden="true"><StepIcon status={step.status} /></span>
      <span className="plan-step-title">{step.title}</span>
      {step.detail && <span className="plan-step-detail">{step.detail}</span>}
    </li>)}
  </ol>
}

function ExecutionPlan({ task, isLatest, owner, disabled, run }: {
  task: Task
  isLatest: boolean
  owner: boolean
  disabled: boolean
  run: () => void
}) {
  const items = stepItems(task)
  if (!items.length) return null
  const done = items.filter(s => s.status === 'completed').length
  if (task.status === 'running' || task.status === 'waiting') {
    return <section className="exec-plan" data-testid={isLatest ? 'execution-plan' : undefined}>
      <div className="exec-plan-head">
        <h3><ListChecks />任务规划与执行</h3>
        <span className="exec-plan-progress">{done}/{items.length}</span>
      </div>
      <PlanStepList items={items} />
    </section>
  }
  if (task.status === 'planned') {
    return <section className="exec-plan" data-testid={isLatest ? 'execution-plan' : undefined}>
      <div className="exec-plan-head">
        <h3><ListChecks />任务规划</h3>
        <span className="exec-plan-progress">{items.length} 步</span>
      </div>
      <PlanStepList items={items} />
      {isLatest && owner && <div className="row apart exec-plan-actions">
        <span className="hint">此任务尚未启动</span>
        <button data-testid="run" className="primary" disabled={disabled} onClick={run}><Play />开始执行</button>
      </div>}
    </section>
  }
  return <details className="plan-summary" data-testid={isLatest ? 'execution-plan' : undefined}>
    <summary><ListChecks />规划与执行 · {items.length} 步{done > 0 && task.status === 'completed' ? '已完成' : ''}<ChevronDown /></summary>
    <PlanStepList items={items} />
  </details>
}

function Answer({ task, isLatest }: { task: Task; isLatest: boolean }) {
  // Avoid reparsing the entire Markdown document on every token. Even
  // after completion, output must not initiate requests to external URLs.
  if (task.status === 'running') {
    return <div className="answer streaming" data-testid={isLatest ? 'answer' : undefined}>{task.answer}</div>
  }
  return <div className="answer" data-testid={isLatest ? 'answer' : undefined}>
    <Markdown remarkPlugins={[remarkGfm]} skipHtml
      disallowedElements={['img', 'a', 'input']} unwrapDisallowed>
      {task.answer}
    </Markdown>
    <CopyButton text={task.answer} />
  </div>
}

type Props = PageProps & {
  task: Task
  tasks: Task[]
  ready: boolean
  created: (task: Task) => void
  open: (task?: Task) => void
  onDelete?: (ids: string[]) => void
  onNewChat?: (project?: Project, carry?: Task, prompt?: string) => void
}

export function Conversation({ task, tasks, api, session, ready, created, open, onDelete, onNewChat }: Props) {
  const [auditTask, setAuditTask] = useState<Task | null>(null)
  const [confirmDelete, setConfirmDelete] = useState(false)
  const [busy, setBusy] = useState(false)
  const [deleting, setDeleting] = useState(false)
  const [error, setError] = useState('')
  const [editing, setEditing] = useState('')
  const scroller = useRef<HTMLDivElement>(null)
  const following = useRef(true)

  const thread = useMemo(() => {
    const merged = tasks.some(t => t.id === task.id)
      ? tasks.map(t => t.id === task.id ? task : t)
      : [task, ...tasks]
    return findThread(merged, task.id)!
  }, [tasks, task])

  const latest = thread.latest
  const { status, approval } = latest
  // A failed attempt to compress must not end the conversation.
  const parent = status === 'completed' ? latest
    : latest.compact && ['failed', 'stopped', 'interrupted'].includes(status)
      ? thread.turns.find(t => t.id === latest.parentId && t.status === 'completed') : undefined
  const planned = status === 'planned'
  const active = planned || status === 'running' || status === 'waiting'
  const owner = latest.deviceId === session.device.id
  const ctx = useMemo(() => getContextStatus(thread, session), [thread, session])

  useEffect(() => {
    setError('')
  }, [latest.id])

  useEffect(() => {
    const el = scroller.current
    if (el && !planned && following.current) el.scrollTop = el.scrollHeight
  }, [planned, status, latest.id, latest.answer, approval?.id, thread.turns.length])

  async function action(target: Task, name: string, body?: object) {
    setBusy(true)
    setError('')
    try {
      await api(`${taskPath(target.id)}/${name}`, 'POST', body)
    } catch (e) {
      setError(errorText(e))
    } finally {
      setBusy(false)
    }
  }

  async function deleteThread() {
    setDeleting(true)
    setError('')
    try {
      const res = await api<{ deleted: string[] }>(`${taskPath(latest.id)}?thread=1`, 'DELETE')
      setConfirmDelete(false)
      onDelete?.(res.deleted ?? thread.turns.map(t => t.id))
      open()
    } catch (e) {
      setError(errorText(e))
      setConfirmDelete(false)
    } finally {
      setDeleting(false)
    }
  }

  function startNewChat(carry?: Task, prompt?: string) {
    if (onNewChat) onNewChat(thread.project, carry, prompt)
    else open()
  }

  async function compress() {
    setBusy(true)
    setError('')
    try {
      created(await api<Task>('tasks', 'POST', {
        prompt: '压缩上下文', parentId: latest.id, compact: true, autoRun: true, model: latest.model,
        localOnly: latest.localOnly, permissions: latest.permissions, useMemory: latest.useMemory,
        roots: latest.roots.filter(id => session.roots.some(r => r.id === id)),
      }))
    } catch (e) {
      setError(errorText(e))
    } finally {
      setBusy(false)
    }
  }

  // A finished turn can be continued with the same question; a failed turn is
  // retried against the turn it hangs from. Either way the parent chain holds.
  function chain(turn: Task) {
    return turn.status === 'completed' ? turn : thread.turns.find(t => t.id === turn.parentId)
  }

  async function regenerate(turn: Task) {
    setBusy(true)
    setError('')
    try {
      created(await api<Task>('tasks', 'POST', {
        prompt: turn.prompt, parentId: turn.status === 'completed' ? turn.id : turn.parentId,
        model: turn.model, localOnly: turn.localOnly, permissions: turn.permissions,
        roots: turn.roots.filter(id => session.roots.some(r => r.id === id)),
        useMemory: turn.useMemory, autoRun: true,
        ...(turn.attachments?.length ? { attachments: turn.attachments } : {}),
        ...(turn.project && { projectId: turn.project.id }),
      }))
    } catch (e) {
      setError(errorText(e))
    } finally {
      setBusy(false)
    }
  }

  function submitEdit(next: Task) {
    setEditing('')
    created(next)
  }

  const disabled = busy || !ready
  const compressible = status === 'completed' && !latest.compact && ctx.completedTurns > 0
  return <>
    <div className="controls">
      <span className={`status ${status}`} data-testid="task-state" data-status={status}>
        <span className={`dot ${status}`} />{statuses[status]}
      </span>
      <span className={`context-pill ctx-${ctx.level}`} data-testid="context-meter"
        title={`上下文占用约 ${ctx.usedTokens} / ${ctx.limitTokens} tokens，已连续对话 ${ctx.completedTurns}/${ctx.maxTurns} 轮`}>
        上下文 {formatCompactTokens(ctx.usedTokens)}/{formatCompactTokens(ctx.limitTokens)} · {ctx.completedTurns}/{ctx.maxTurns} 轮
      </span>
      <span className="spacer" />
      {compressible && <button className="text-btn" data-testid="compress" disabled={disabled}
        title="把此前对话整理成要点，后续提问只带要点" onClick={compress}><Minimize2 />压缩上下文</button>}
      <button className="text-btn" data-testid="audit" onClick={() => setAuditTask(latest)}><FileClock />审计记录</button>
      {onDelete && <button className="text-btn delete-action" data-testid="delete-thread"
        disabled={thread.active || busy || deleting}
        title={thread.active ? '请先停止执行中的任务再删除' : '删除此对话'}
        onClick={() => setConfirmDelete(true)}><Trash2 />删除</button>}
      {active && owner &&
        <button className="danger" data-testid="stop" disabled={busy} onClick={() => action(latest, 'stop')}>
          <Square />{planned ? '取消计划' : '停止'}
        </button>}
    </div>
    <div className="transcript" ref={scroller} onScroll={e => {
      const el = e.currentTarget
      following.current = el.scrollHeight - el.clientHeight - el.scrollTop < 90
    }}>
      <div className="thread">
        {thread.project && <p className="chosen-folder" data-testid="project-context">
          <FolderOpen />项目：{thread.project.name} · {projectPath(session, thread.project)}
        </p>}
        {thread.turns.map((turn, idx) => {
          const isLatest = turn.id === latest.id
          const turnModel = session.models.find(m => m.id === turn.model)
          const turnPlanned = turn.status === 'planned'
          const turnActive = turnPlanned || turn.status === 'running' || turn.status === 'waiting'
          const turnOwner = turn.deviceId === session.device.id
          const prev = idx > 0 ? thread.turns[idx - 1] : undefined
          const showTags = idx === 0
            || JSON.stringify(turn.permissions) !== JSON.stringify(prev?.permissions)
            || turn.useMemory !== prev?.useMemory
            || JSON.stringify(turn.roots) !== JSON.stringify(prev?.roots)
            || turn.skill?.id !== prev?.skill?.id
          const chained = chain(turn)
          const reworkable = !turn.compact && !turnActive && !!chained
          return <div className="turn" key={turn.id} data-turn={idx + 1}>
            {idx > 0 && <div className="turn-sep" aria-hidden="true"><span>第 {idx + 1} 轮</span></div>}
            <div className="bubble">{turn.prompt}</div>
            <div className="identity">
              <img width="27" height="27" src="/xuan.svg" alt="" />Xuan
              <span>
                {turnModel?.model || turn.model} · {turn.localOnly ? '仅本地' : '允许外部访问'}
                {turn.usage && turn.usage.totalTokens > 0 &&
                  ` · ${formatCompactTokens(turn.usage.totalTokens)} tokens${turn.usage.estimated ? '（估算）' : ''}`}
              </span>
              <span className="turn-actions">
                {reworkable && <button className="text-btn turn-action" data-testid={`edit-turn-${idx + 1}`}
                  disabled={disabled} title="修改这一轮的内容，作为新一轮发出"
                  onClick={() => setEditing(id => id === turn.id ? '' : turn.id)}><PencilLine />编辑</button>}
                {reworkable && <button className="text-btn turn-action" data-testid={`regenerate-turn-${idx + 1}`}
                  disabled={disabled} title={turn.status === 'completed' ? '用同样的内容再问一次' : '重试这一轮'}
                  onClick={() => regenerate(turn)}><RefreshCw />重新生成</button>}
                {!isLatest && <button className="text-btn turn-audit" onClick={() => setAuditTask(turn)}>
                  <FileClock />审计
                </button>}
              </span>
            </div>
            {turn.reason && <p className="reason">{turn.reason}</p>}
            {showTags && <div className="tags">
              {turn.skill && <span className="skill-tag">技能：{turn.skill.name}</span>}
              {turn.permissions?.map(p => <span key={p}>{grants[p] ?? p}</span>)}
              {turn.useMemory && <span>使用记忆</span>}
              {!turn.project && turn.roots?.map(id => <span key={id}>{session.roots.find(r => r.id === id)?.name ?? id}</span>)}
            </div>}
            {turnActive && !turnOwner && <p className="hint">由其他设备发起，请在原设备上操作。</p>}
            <ExecutionPlan task={turn} isLatest={isLatest} owner={turnOwner} disabled={disabled}
              run={() => action(turn, 'run')} />
            {!!turn.citations?.length && <details>
              <summary>引用来源 · {turn.citations.length} 条<ChevronDown /></summary>
              <Citations items={turn.citations} session={session} />
            </details>}
            {turn.summary && !turn.compact && <details className="thinking-box" data-testid="carried-notes">
              <summary>{turn.carryFrom ? '已带入上一段对话的要点' : '此前对话已压缩为要点'}<ChevronDown /></summary>
              <div className="thinking-body">{turn.summary}</div>
            </details>}
            {turn.thinking && <details className="thinking-box" open={turn.status === 'running' && !turn.answer} data-testid={isLatest ? 'thinking' : undefined}>
              <summary>思考过程<ChevronDown /></summary>
              <div className="thinking-body">{turn.thinking}</div>
            </details>}
            {turn.answer && <Answer task={turn} isLatest={isLatest} />}
            {turn.status === 'running' && <p className="pending">
              <LoaderCircle className="spin" />
              {(() => {
                const runningStep = turn.plan?.find(s => s.status === 'running')
                return runningStep ? `正在${runningStep.title}…` : '正在执行…'
              })()}
            </p>}
            {turn.status === 'waiting' && turn.approval && <section className="approval" key={turn.approval.id}>
              <h3><ShieldAlert />操作审批 · {grants[turn.approval.kind] || turn.approval.kind}</h3>
              <p>{turn.approval.summary}</p>
              <pre dir="ltr">{turn.approval.detail}</pre>
              <p className="hint">仅对本次操作有效 · 等待你确认</p>
              {turnOwner && <div className="row">
                <button data-testid="deny" className="secondary" disabled={disabled}
                  onClick={() => action(turn, 'approve', { id: turn.approval!.id, allow: false })}><X />拒绝</button>
                <button data-testid="approve" className="primary" disabled={disabled}
                  onClick={() => action(turn, 'approve', { id: turn.approval!.id, allow: true })}><Check />批准本次</button>
              </div>}
            </section>}
            {turn.error && <ErrorNote message={describeError(turn.error)} />}
            {editing === turn.id && chained && <div className="turn-edit" data-testid="turn-edit">
              <div className="turn-edit-head">
                <span><PencilLine />编辑第 {idx + 1} 轮并重发</span>
                <button className="text-btn" onClick={() => setEditing('')}><X />取消</button>
              </div>
              <Composer key={turn.id} api={api} session={session} parent={chained}
                initialPrompt={turn.prompt} initialAttachments={turn.attachments} ready={ready} created={submitEdit} />
            </div>}
          </div>
        })}
        <ErrorNote message={error} />
        {ctx.level !== 'ok' && <div className={`context-banner ctx-${ctx.level}`} data-testid="context-banner">
          <AlertTriangle />
          <span>{ctx.reason}</span>
          {compressible && <button className={ctx.level === 'full' ? 'primary' : 'secondary'} disabled={disabled} onClick={compress}>
            <Minimize2 />压缩并继续
          </button>}
          <button className="secondary" data-testid="new-project-chat" disabled={active} onClick={() => startNewChat(latest)}>
            <Plus />{thread.project ? '带上要点，在项目下新建对话' : '带上要点，新建对话'}
          </button>
        </div>}
        {['stopped', 'interrupted', 'failed'].includes(status) && <>
          <p className="hint">未自动重试。已发生的外部操作无法回滚，请核对执行记录和实际结果。</p>
          <div className="row">
            {thread.project && onNewChat && <button className="primary" onClick={() => startNewChat(latest, latest.prompt)}>
              <Plus />在项目下发起新对话
            </button>}
            <button className="secondary" onClick={() => open()}>返回新会话</button>
          </div>
        </>}
      </div>
    </div>
    {parent && ctx.level !== 'full' &&
      <Composer key={parent.id} api={api} session={session} parent={parent} ready={ready} created={created} />}
    {auditTask && <Modal title="审计记录" close={() => setAuditTask(null)}><AuditLog api={api} task={auditTask} /></Modal>}
    {confirmDelete && <Modal title="删除对话" close={() => !deleting && setConfirmDelete(false)}>
      <div className="stack">
        <p>确定要删除对话「{thread.title}」吗？{thread.turns.length > 1 ? `将一并删除该对话中的全部 ${thread.turns.length} 轮记录。` : ''}</p>
        <p className="hint">删除后无法恢复。历史 Token 统计数据仍会保留。</p>
        <div className="row apart">
          <button className="secondary" disabled={deleting} onClick={() => setConfirmDelete(false)}>取消</button>
          <button className="danger" data-testid="confirm-delete-thread" disabled={deleting} onClick={deleteThread}>
            {deleting && <LoaderCircle className="spin" />}确认删除
          </button>
        </div>
      </div>
    </Modal>}
  </>
}
