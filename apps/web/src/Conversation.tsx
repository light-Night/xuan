import { useEffect, useRef, useState } from 'react'
import Markdown from 'react-markdown'
import remarkGfm from 'remark-gfm'
import {
  Check, ChevronDown, CornerLeftUp, FileClock, FolderOpen, ListChecks, LoaderCircle,
  Play, Plus, ShieldAlert, Square, X,
} from 'lucide-react'
import { describeError, errorText, formatTime, grants, projectPath, statuses, taskPath, type Audit, type Client, type Task } from './api'
import { Citations, CopyButton, Countdown, ErrorNote, Modal } from './Shared'
import { Composer } from './Composer'
import type { PageProps } from './Workspace'

const eventLabels: Record<string, string> = {
  ...statuses, retrieval: '知识检索', tool: '工具调用', result: '工具结果', tool_error: '工具返回错误',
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

function EditablePlan({ task, disabled, run }: { task: Task; disabled: boolean; run: (steps: string[]) => void }) {
  const [steps, setSteps] = useState(task.steps)
  return <section className="plan">
    <h3><ListChecks />执行计划</h3>
    <p className="hint">可以直接编辑步骤，确认后由 Mac 执行。</p>
    {steps.map((step, i) => <div key={i} className="step">
      <span>{i + 1}</span>
      <textarea aria-label={`步骤 ${i + 1}`} data-testid={`step-${i}`} value={step} rows={1}
        onChange={e => setSteps(steps.map((s, j) => i === j ? e.target.value : s))} />
      <button className="icon" aria-label={`删除步骤 ${i + 1}`} disabled={steps.length === 1}
        onClick={() => setSteps(steps.filter((_, j) => j !== i))}><X /></button>
    </div>)}
    <div className="row apart">
      <button className="text-btn" disabled={steps.length >= 24}
        onClick={() => setSteps([...steps, ''])}><Plus />添加步骤</button>
      <button data-testid="run" className="primary" disabled={disabled || steps.some(s => !s.trim())}
        onClick={() => run(steps.map(s => s.trim()))}><Play />确认执行</button>
    </div>
  </section>
}

function Answer({ task }: { task: Task }) {
  // Avoid reparsing the entire Markdown document on every token. Even
  // after completion, output must not initiate requests to external URLs.
  if (task.status === 'running') {
    return <div className="answer streaming" data-testid="answer">{task.answer}</div>
  }
  return <div className="answer" data-testid="answer">
    <Markdown remarkPlugins={[remarkGfm]} skipHtml
      disallowedElements={['img', 'a', 'input']} unwrapDisallowed>
      {task.answer}
    </Markdown>
    <CopyButton text={task.answer} />
  </div>
}

type Props = PageProps & {
  task: Task; tasks: Task[]; ready: boolean; created: (task: Task) => void; open: (task?: Task) => void
}

export function Conversation({ task, tasks, api, session, ready, created, open }: Props) {
  const [audit, setAudit] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const scroller = useRef<HTMLDivElement>(null)
  const following = useRef(true)
  const { status, approval, citations } = task
  const planned = status === 'planned'
  const active = planned || status === 'running' || status === 'waiting'
  const owner = task.deviceId === session.device.id
  const parent = tasks.find(t => t.id === task.parentId)
  const model = session.models.find(m => m.id === task.model)

  useEffect(() => {
    const el = scroller.current
    if (el && !planned && following.current) el.scrollTop = el.scrollHeight
  }, [planned, status, task.answer, approval?.id])

  async function action(name: string, body?: object) {
    setBusy(true)
    setError('')
    try {
      await api(`${taskPath(task.id)}/${name}`, 'POST', body)
    } catch (e) {
      setError(errorText(e))
    } finally {
      setBusy(false)
    }
  }
  const disabled = busy || !ready
  return <>
    <div className="controls">
      <span className={`status ${status}`} data-testid="task-state" data-status={status}>
        <span className={`dot ${status}`} />{statuses[status]}
      </span>
      <span className="spacer" />
      <button className="text-btn" data-testid="audit" onClick={() => setAudit(true)}><FileClock />审计记录</button>
      {active && owner &&
        <button className="danger" data-testid="stop" disabled={busy} onClick={() => action('stop')}>
          <Square />{planned ? '取消计划' : '停止'}
        </button>}
    </div>
    <div className="transcript" ref={scroller} onScroll={e => {
      const el = e.currentTarget
      following.current = el.scrollHeight - el.clientHeight - el.scrollTop < 90
    }}>
      <div className="thread">
        {parent && <button className="text-btn parent" onClick={() => open(parent)}>
          <CornerLeftUp />上文：<span className="truncate">{parent.prompt}</span>
        </button>}
        <div className="bubble">{task.prompt}</div>
        <div className="identity"><img width="27" height="27" src="/xuan.svg" alt="" />Xuan
          <span>{model?.model || task.model} · {task.localOnly ? '仅本地' : '允许外部访问'}</span>
        </div>
        <p className="reason">{task.reason}</p>
        {task.project && <p className="chosen-folder" data-testid="project-context">
          <FolderOpen />项目：{task.project.name} · {projectPath(session, task.project)}
        </p>}
        <div className="tags">
          {task.permissions?.map(p => <span key={p}>{grants[p] ?? p}</span>)}
          {task.useMemory && <span>使用记忆</span>}
          {!task.project && task.roots?.map(id => <span key={id}>{session.roots.find(r => r.id === id)?.name ?? id}</span>)}
        </div>
        {active && !owner && <p className="hint">由其他设备发起，请在原设备上操作。</p>}
        {planned && owner
          ? <EditablePlan task={task} disabled={disabled} run={steps => action('run', { steps })} />
          : <details>
            <summary><ListChecks />执行计划 · {task.steps.length} 步<ChevronDown /></summary>
            <ol>{task.steps.map((s, i) => <li key={i}>{s}</li>)}</ol>
          </details>}
        {!!citations?.length && <details>
          <summary>引用来源 · {citations.length} 条<ChevronDown /></summary>
          <Citations items={citations} session={session} />
        </details>}
        {task.answer && <Answer task={task} />}
        {status === 'running' && <p className="pending"><LoaderCircle className="spin" />正在执行…</p>}
        {status === 'waiting' && approval && <section className="approval" key={approval.id}>
          <h3><ShieldAlert />操作审批 · {grants[approval.kind] || approval.kind}</h3>
          <p>{approval.summary}</p>
          <pre dir="ltr">{approval.detail}</pre>
          <Countdown until={approval.expiresAt}>{(expired, remaining) => <>
            <p className="hint">{expired ? '审批已过期' : `仅对本次操作有效 · 剩余 ${remaining}`}</p>
            {owner && <div className="row">
              <button data-testid="deny" className="secondary" disabled={disabled || expired}
                onClick={() => action('approve', { id: approval.id, allow: false })}><X />拒绝</button>
              <button data-testid="approve" className="primary" disabled={disabled || expired}
                onClick={() => action('approve', { id: approval.id, allow: true })}><Check />批准本次</button>
            </div>}
          </>}</Countdown>
        </section>}
        <ErrorNote message={error || describeError(task.error)} />
        {['stopped', 'interrupted', 'failed'].includes(status) && <>
          <p className="hint">未自动重试。已发生的外部操作无法回滚，请核对执行记录和实际结果。</p>
          <button className="secondary" onClick={() => open()}>返回新会话</button>
        </>}
      </div>
    </div>
    {status === 'completed' && <Composer api={api} session={session} parent={task} ready={ready} created={created} />}
    {audit && <Modal title="审计记录" close={() => setAudit(false)}><AuditLog api={api} task={task} /></Modal>}
  </>
}
