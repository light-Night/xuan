import { useEffect, useState, type FormEvent } from 'react'
import { CalendarClock, Pencil, Play, Plus, Trash2 } from 'lucide-react'
import { errorText, formatTime, grants, scheduleStatuses, type Project, type Schedule } from './api'
import { ErrorNote } from './Shared'
import type { PageProps } from './Workspace'

// Every task-level grant a schedule may request, mirroring the server.
const scheduleGrants = ['read', 'write', 'network', 'command', 'mcp', 'cloud', 'memory']
// An unattended run has nobody to approve an operation, so it stays read-only.
const unattendedGrants = ['read', 'memory']
const presets: [string, string][] = [
  ['每小时', '0 * * * *'],
  ['每天 9:00', '0 9 * * *'],
  ['每周一 9:00', '0 9 * * 1'],
  ['每月 1 日 9:00', '0 9 1 * *'],
]

type Draft = {
  id: string
  cron: string
  prompt: string
  model: string
  permissions: string[]
  roots: string[]
  projectId: string
  unattended: boolean
  localOnly: boolean
  enabled: boolean
}

function emptyDraft(): Draft {
  return {
    id: '', cron: '0 9 * * *', prompt: '', model: '', permissions: ['read'],
    roots: [], projectId: '', unattended: true, localOnly: true, enabled: true,
  }
}

function toDraft(sc: Schedule): Draft {
  return {
    id: sc.id, cron: sc.cron, prompt: sc.prompt, model: sc.model,
    permissions: [...sc.permissions], roots: [...sc.roots], projectId: sc.projectId ?? '',
    unattended: sc.unattended, localOnly: sc.localOnly, enabled: sc.enabled,
  }
}

const toggle = (list: string[], value: string) =>
  list.includes(value) ? list.filter(v => v !== value) : [...list, value]

// The zero time is serialized as year 1; treat anything before 2000 as "never".
const when = (at?: string) => at && new Date(at).getFullYear() > 2000 ? formatTime(at) : '—'

export function Schedules({ api, session }: PageProps) {
  const allowed = session.device.permissions.includes('chat')
  const canRead = session.device.permissions.includes('read')
  const available = scheduleGrants.filter(p => session.device.permissions.includes(p))
  const [items, setItems] = useState<Schedule[]>([])
  const [projects, setProjects] = useState<Project[]>([])
  const [draft, setDraft] = useState<Draft>()
  const [removing, setRemoving] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(true)

  useEffect(() => {
    if (!allowed) return
    let closed = false
    Promise.all([
      api<{ schedules: Schedule[] }>('schedules'),
      canRead ? api<{ projects: Project[] }>('projects') : Promise.resolve({ projects: [] as Project[] }),
    ])
      .then(([schedules, projectList]) => {
        if (closed) return
        setItems(schedules.schedules ?? [])
        setProjects(projectList.projects ?? [])
      })
      .catch(e => { if (!closed) setError(errorText(e)) })
      .finally(() => { if (!closed) setBusy(false) })
    return () => { closed = true }
  }, [allowed, canRead, api])

  function edit(next: Draft) {
    // Unattended runs may only keep the approval-free grants.
    setDraft(next.unattended
      ? { ...next, localOnly: true, permissions: next.permissions.filter(p => unattendedGrants.includes(p)) }
      : next)
  }

  async function save(e: FormEvent) {
    e.preventDefault()
    if (!draft || !draft.prompt.trim()) return
    setBusy(true)
    setError('')
    try {
      const path = draft.id ? `schedules/${encodeURIComponent(draft.id)}` : 'schedules'
      const saved = await api<Schedule>(path, draft.id ? 'PUT' : 'POST', {
        cron: draft.cron.trim(), prompt: draft.prompt.trim(), model: draft.model,
        permissions: draft.permissions, roots: draft.roots, projectId: draft.projectId,
        unattended: draft.unattended, localOnly: draft.localOnly, enabled: draft.enabled,
      })
      setItems(draft.id ? items.map(s => s.id === draft.id ? saved : s) : [saved, ...items])
      setDraft(undefined)
    } catch (e) {
      setError(errorText(e))
    } finally {
      setBusy(false)
    }
  }

  async function run(id: string) {
    setBusy(true)
    setError('')
    try {
      await api(`schedules/${encodeURIComponent(id)}/run`, 'POST')
      const data = await api<{ schedules: Schedule[] }>('schedules')
      setItems(data.schedules ?? [])
    } catch (e) {
      setError(errorText(e))
    } finally {
      setBusy(false)
    }
  }

  async function remove() {
    setBusy(true)
    setError('')
    try {
      await api(`schedules/${encodeURIComponent(removing)}`, 'DELETE')
      setItems(items.filter(s => s.id !== removing))
      setRemoving('')
    } catch (e) {
      setError(errorText(e))
    } finally {
      setBusy(false)
    }
  }

  if (!allowed) return <p className="hint">此设备没有对话权限，请在 Mac 上授权。</p>
  return <div className="stack">
    <p className="hint">定时任务在本机 Mac 上按计划执行；服务重启后不会补跑错过的任务。无人值守的运行只允许读取与记忆，并使用本地模型。</p>
    {draft ? <form onSubmit={save} className="stack project-form">
      <label>执行频率
        <input value={draft.cron} required disabled={busy} aria-label="执行频率"
          onChange={e => setDraft({ ...draft, cron: e.target.value })} />
      </label>
      <p className="hint">5 字段 cron（分 时 日 月 周），或使用 @daily、@hourly 等预设。</p>
      <div className="row">
        {presets.map(([label, value]) =>
          <button key={value} type="button" className="secondary" disabled={busy}
            onClick={() => setDraft({ ...draft, cron: value })}>{label}</button>)}
      </div>
      <label>任务内容
        <textarea rows={4} required disabled={busy} aria-label="任务内容" value={draft.prompt}
          placeholder="每次运行时要执行的指令"
          onChange={e => setDraft({ ...draft, prompt: e.target.value })} />
      </label>
      <label>模型
        <select value={draft.model} disabled={busy} aria-label="模型"
          onChange={e => setDraft({ ...draft, model: e.target.value })}>
          <option value="">自动选择</option>
          {session.models.map(m => <option key={m.id} value={m.id}>{m.name}{m.local ? '（本地）' : ''}</option>)}
        </select>
      </label>
      <h3>本次授权</h3>
      <div className="checks">
        {available.map(p => <label key={p}>
          <input type="checkbox" data-testid={`schedule-permission-${p}`} checked={draft.permissions.includes(p)}
            disabled={busy || (draft.unattended && !unattendedGrants.includes(p))}
            onChange={() => setDraft({ ...draft, permissions: toggle(draft.permissions, p) })} />
          {grants[p] || p}
        </label>)}
      </div>
      {!!session.roots.length && (draft.permissions.includes('read') || draft.permissions.includes('write')) && <div className="checks">
        {session.roots.map(r => <label key={r.id}>
          <input type="checkbox" data-testid={`schedule-root-${r.id}`} checked={draft.roots.includes(r.id)}
            onChange={() => setDraft({ ...draft, roots: toggle(draft.roots, r.id) })} />{r.name}
        </label>)}
      </div>}
      {!!projects.length && <label>项目（可选）
        <select value={draft.projectId} disabled={busy} aria-label="项目"
          onChange={e => setDraft({ ...draft, projectId: e.target.value })}>
          <option value="">不限定项目</option>
          {projects.map(p => <option key={p.id} value={p.id}>{p.name}</option>)}
        </select>
      </label>}
      <label className="row">
        <input type="checkbox" data-testid="schedule-unattended" checked={draft.unattended} disabled={busy}
          onChange={e => edit({ ...draft, unattended: e.target.checked })} />
        无人值守（强制仅本地，且仅限读取与记忆）
      </label>
      <label className="row">
        <input type="checkbox" data-testid="schedule-local-only" checked={draft.localOnly} disabled={busy || draft.unattended}
          onChange={e => setDraft({ ...draft, localOnly: e.target.checked })} />
        仅使用本地模型
      </label>
      <label className="row">
        <input type="checkbox" data-testid="schedule-enabled" checked={draft.enabled} disabled={busy}
          onChange={e => setDraft({ ...draft, enabled: e.target.checked })} />
        启用
      </label>
      <div className="row">
        <button type="button" className="secondary" disabled={busy} onClick={() => setDraft(undefined)}>取消</button>
        <button className="primary" disabled={busy || !draft.prompt.trim()}>保存计划</button>
      </div>
    </form> : <button className="secondary" disabled={busy || !!removing} onClick={() => edit(emptyDraft())}>
      <Plus />新建定时任务
    </button>}
    <ErrorNote message={error} />
    {!items.length && !busy && !draft && !error && <p className="hint"><CalendarClock />还没有定时任务</p>}
    {items.map(sc => <article className="memory" key={sc.id}>
      <p><strong>下次运行：{sc.enabled ? when(sc.nextRunAt) : '已停用'}</strong></p>
      <p>{sc.prompt}</p>
      <p className="hint">{sc.cron} · {sc.permissions.map(p => grants[p] || p).join('、') || '无额外授权'}
        {sc.unattended ? ' · 无人值守' : ''}{sc.localOnly ? ' · 仅本地' : ''}</p>
      <p className="hint">上次运行：{when(sc.lastRunAt)}{sc.lastStatus ? `（${scheduleStatuses[sc.lastStatus] || sc.lastStatus}）` : ''}</p>
      {removing === sc.id ? <div className="row">
        <button className="secondary" disabled={busy} onClick={() => setRemoving('')}>取消</button>
        <button className="danger" disabled={busy} onClick={remove}>确认删除</button>
      </div> : <div className="row">
        <button className="text-btn" disabled={busy || !!draft || !!removing} onClick={() => run(sc.id)}><Play />立即运行</button>
        <button className="text-btn" disabled={busy || !!draft || !!removing} onClick={() => edit(toDraft(sc))}><Pencil />编辑</button>
        <button className="text-btn" disabled={busy || !!draft || !!removing} onClick={() => setRemoving(sc.id)}><Trash2 />删除</button>
      </div>}
    </article>)}
  </div>
}
