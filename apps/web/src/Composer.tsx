import { useRef, useState, type FormEvent } from 'react'
import {
  ArrowUp, ChevronDown, FilePenLine, Folder, Lightbulb, ListChecks, LoaderCircle,
  LockKeyhole, Orbit, ShieldCheck, SlidersHorizontal,
} from 'lucide-react'
import { errorText, grants, projectPath, type Project, type Task } from './api'
import { Projects } from './Projects'
import { ErrorNote, Modal } from './Shared'
import type { PageProps } from './Workspace'

const examples = [
  { title: '整理笔记', icon: FilePenLine, text: '帮我把以下笔记整理成要点，并列出待办事项：\n' },
  { title: '制定计划', icon: ListChecks, text: '请为我制定一份循序渐进的学习计划，目标是：' },
  { title: '激发灵感', icon: Lightbulb, text: '请从不同角度为我提供五个创意，主题是：' },
]
const external = ['network', 'command', 'mcp', 'cloud']

function toggle(list: string[], value: string) {
  return list.includes(value) ? list.filter(v => v !== value) : [...list, value]
}

type Props = PageProps & { ready: boolean; created: (task: Task) => void; parent?: Task }

export function Composer({ api, session, parent, ready, created }: Props) {
  const textarea = useRef<HTMLTextAreaElement>(null)
  const [prompt, setPrompt] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [showScope, setShowScope] = useState(false)
  const [localOnly, setLocal] = useState(parent?.localOnly ?? true)
  const [permissions, setPermissions] = useState<string[]>(parent?.permissions ?? [])
  const [roots, setRoots] = useState<string[]>(parent?.roots ?? [])
  const [project, setProject] = useState(parent?.project)
  const [useMemory, setMemory] = useState(parent?.useMemory ?? false)
  const [selected, setSelected] = useState(parent?.model ?? '')
  const can = (name: string) => session.device.permissions.includes(name)
  const fixed = (name: string) => parent?.permissions?.includes(name) || (!!project && name === 'read')
  const models = session.models.filter(m => m.local || can('cloud'))
  const available = models.filter(m => !localOnly || m.local)
  const model = available.find(m => m.id === selected) ?? available[0]
  const files = permissions.includes('read') || permissions.includes('write')
  const activeRoots = files ? roots.filter(id => session.roots.some(r => r.id === id)) : []
  const count = permissions.length + Number(useMemory)
  const rootIssue = project && !activeRoots.length
    ? '项目文件夹不可用，请在 Mac 上检查授权或新建会话。'
    : files && !activeRoots.length
    ? (session.roots.length ? '请选择至少一个目录。' : '请先在 Mac 上授权目录。')
    : permissions.includes('write') && !session.roots.some(r => activeRoots.includes(r.id) && r.writable !== false)
      ? '请选择至少一个可写目录。' : ''

  function chooseProject(next?: Project) {
    setProject(next)
    setRoots(next ? [next.root] : [])
    const other = permissions.filter(p => p !== 'read' && p !== 'write')
    setPermissions(next ? [...other, 'read'] : other)
    setError('')
  }

  async function submit(e: FormEvent) {
    e.preventDefault()
    if (!prompt.trim() || !ready || busy || !model) return
    if (rootIssue) { setShowScope(true); return }
    setBusy(true)
    setError('')
    try {
      const task = await api<Task>('tasks', 'POST', {
        prompt: prompt.trim(), parentId: parent?.id || '', model: model.id, localOnly,
        permissions, roots: activeRoots, useMemory,
        ...(project && { projectId: project.id }),
      })
      created(task)
    } catch (e) {
      setError(errorText(e))
    } finally {
      setBusy(false)
    }
  }
  function toggleLocal() {
    if (!localOnly) {
      setPermissions(permissions.filter(p => !external.includes(p)))
      setSelected('')
    }
    setLocal(!localOnly)
  }

  return <div className={parent ? 'continue' : 'welcome'}>
    <div className="writer">
      {!parent && <div className="greeting">
        <img width="58" height="58" alt="" src="/xuan.svg" />
        <h1>今天想做些什么？</h1>
        <p>告诉我你的目标，确认计划后再开始执行。</p>
      </div>}
      {!parent && <Projects api={api} session={session} project={project} choose={chooseProject} disabled={busy || !ready} />}
      <form className="composer" onSubmit={submit}>
        <textarea name="prompt" aria-label="任务描述" data-testid="prompt"
          ref={textarea} rows={parent ? 1 : 3} value={prompt} disabled={busy}
          placeholder={parent ? '继续追问…' : '输入你的问题或任务…'} onChange={e => setPrompt(e.target.value)}
          onKeyDown={e => {
            if (e.key === 'Enter' && !e.nativeEvent.isComposing && !e.shiftKey &&
              (e.ctrlKey || e.metaKey || !matchMedia('(pointer: coarse)').matches)) {
              e.preventDefault()
              e.currentTarget.form?.requestSubmit()
            }
          }} />
        <div className="toolbar">
          <label className="model">
            <Orbit /><span className="truncate">{model?.model || '无可用模型'}</span><ChevronDown />
            <select value={model?.id ?? ''} aria-label="选择模型" data-testid="model"
              onChange={e => {
                if (e.target.selectedOptions[0]?.dataset.settings) window.dispatchEvent(new Event('xuan:manage-models'))
                else setSelected(e.target.value)
              }}>
              {!model && <option value="">无可用模型</option>}
              {models.map(m => <option key={m.id} value={m.id} disabled={localOnly && !m.local}>
                {m.name} · {m.model} · {m.local ? '本地' : '云端'}
              </option>)}
              <option data-settings="true" value="__settings__">管理模型与 API…</option>
            </select>
          </label>
          <button type="button" className="tool" data-testid="scope" onClick={() => setShowScope(true)}>
            <SlidersHorizontal />任务范围{count > 0 && <b>{count}</b>}
          </button>
          <span className="spacer" />
          <button type="button" aria-label={localOnly ? '仅本地模式' : '允许外部访问'} className="privacy"
            onClick={() => setShowScope(true)}>{localOnly ? <LockKeyhole /> : <ShieldCheck />}
            <span>{localOnly ? '仅本地' : '可外发'}</span></button>
          <button className="send" data-testid="create" title="生成计划" aria-label="生成计划"
            disabled={!ready || !model || !prompt.trim() || busy}>
            {busy ? <LoaderCircle className="spin" /> : <ArrowUp />}
          </button>
        </div>
      </form>
      {(!model || rootIssue) && <p className="hint">
        {rootIssue || '无可用模型，请检查任务范围或在「设置」中添加模型。'}
      </p>}
      {model && !model.local && <p className="hint">此任务将使用云端模型 {model.name}，请勿在问题中包含敏感信息。</p>}
      <ErrorNote message={error} />
      {!parent && <div className="examples">
        {examples.map(({ title, icon: Icon, text }) =>
          <button key={title} onClick={() => { setPrompt(text); textarea.current?.focus() }}><Icon />{title}</button>)}
      </div>}
    </div>
    {showScope && <Modal title="任务范围" close={() => setShowScope(false)}>
      <div className="stack">
        <label className="mode"><LockKeyhole />仅本地
          <input type="checkbox" className="switch" checked={localOnly} data-testid="local-only"
            onChange={toggleLocal} disabled={external.some(fixed)} />
        </label>
        <p className="hint">仅本地模式禁用云端模型、网络、命令和 MCP。关闭后可在输入框下方选择已授权的云端模型。</p>
        {parent && <p className="hint">追问会沿用上文的必要权限。如需缩小范围，请新建会话。</p>}
        <h3>本次授权</h3>
        <div className="checks">
          {['read', 'write', 'network', 'command', 'mcp'].map(p =>
            <label key={p}>
              <input type="checkbox" data-testid={`permission-${p}`} checked={permissions.includes(p)}
                disabled={!can(p) || fixed(p) || (localOnly && external.includes(p)) ||
                  (p === 'write' && !!project && !session.roots.find(r => r.id === project.root)?.writable)}
                onChange={() => setPermissions(toggle(permissions, p))} />
              {grants[p]}
            </label>)}
          <label><input type="checkbox" data-testid="use-memory" checked={useMemory}
            disabled={!can('memory') || parent?.useMemory} onChange={() => setMemory(!useMemory)} />使用记忆</label>
        </div>
        {files && <>
          <h3><Folder />{project ? '项目文件夹' : '选择目录'}</h3>
          {project ? <p className="hint">{project.name} · {projectPath(session, project)}（仅限此文件夹及其子目录）</p>
          : <div className="checks">
            {session.roots.map(r => <label key={r.id}>
              <input type="checkbox" data-testid={`root-${r.id}`} checked={activeRoots.includes(r.id)}
                onChange={() => setRoots(toggle(roots, r.id))} />{r.name}{r.writable === false && '（只读）'}
            </label>)}
          </div>}
          {rootIssue && <p className="hint">{rootIssue}</p>}
        </>}
        <p className="hint">未获设备授权的选项不可用。敏感操作在执行前需要单独审批。</p>
        <button className="primary" onClick={() => setShowScope(false)}>完成</button>
      </div>
    </Modal>}
  </div>
}
