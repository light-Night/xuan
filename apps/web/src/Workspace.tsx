import { useCallback, useEffect, useMemo, useState } from 'react'
import {
  BookOpen, Brain, ChevronUp, Ellipsis, FolderOpen, History, LogOut, Menu, MessageSquare,
  MonitorSmartphone, PanelLeft, Plus, Settings, ShieldCheck, X,
} from 'lucide-react'
import { createClient, errorText, grants, statuses, type Client, type Session, type Task } from './api'
import { useTasks } from './useTasks'
import { Brand, ErrorNote, Modal } from './Shared'
import { Knowledge, Memories } from './Library'
import { Conversation } from './Conversation'
import { Composer } from './Composer'
import { FolderManager } from './FolderManager'
import { ModelSettings } from './ModelSettings'

type Panel = 'memory' | 'knowledge' | 'device' | 'settings'
export type PageProps = { api: Client; session: Session }
const connections = { connecting: '连接中', online: 'Mac 已连接', retry: '正在重连' }

function Device({ api, session, done }: PageProps & { done: () => void }) {
  const [confirm, setConfirm] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  async function logout() {
    setBusy(true)
    try {
      await api('logout', 'POST')
      done()
    } catch (e) {
      setError(errorText(e))
      setBusy(false)
    }
  }
  return <div className="stack">
    <h3><MonitorSmartphone />{session.device.name}</h3>
    <div className="tags">{session.device.permissions.map(p => <span key={p}>{grants[p] || p}</span>)}</div>
    <p className="hint">权限在 Mac 上配对时授予。解除配对会停止此浏览器正在执行的任务。</p>
    {confirm ? <div className="row">
      <button className="secondary" disabled={busy} onClick={() => setConfirm(false)}>取消</button>
      <button className="danger" disabled={busy} onClick={logout}>确认解除配对</button>
    </div> : <button className="danger" onClick={() => setConfirm(true)}><LogOut />解除配对</button>}
    <ErrorNote message={error} />
  </div>
}

export function Workspace({ session, refresh, unpair }: {
  session: Session; refresh: (session: Session) => void; unpair: (reason?: string) => void
}) {
  const api = useMemo(() => createClient(session.csrf, unpair), [session.csrf, unpair])
  const { tasks, connection, addTask } = useTasks(api, refresh)
  const [panel, setPanel] = useState<Panel>()
  const [sidebar, setSidebar] = useState(false)
  const [compact, setCompact] = useState(false)
  const [draft, setDraft] = useState(0)
  const [hash, setHash] = useState(location.hash)
  const current = tasks.find(t => hash === `#task=${encodeURIComponent(t.id)}`)
  const ready = connection === 'online'
  const dismiss = useCallback(() => { setPanel(undefined); setSidebar(false) }, [])
  useEffect(() => {
    const change = () => { setHash(location.hash); dismiss() }
    const settings = () => setPanel('settings')
    window.addEventListener('hashchange', change)
    window.addEventListener('xuan:manage-models', settings)
    return () => {
      window.removeEventListener('hashchange', change)
      window.removeEventListener('xuan:manage-models', settings)
    }
  }, [dismiss])

  function open(task?: Task) {
    location.hash = task ? `task=${encodeURIComponent(task.id)}` : ''
    dismiss()
    if (!task) setDraft(n => n + 1)
  }
  function created(task: Task) { addTask(task); open(task) }
  function show(panel: Panel) { setSidebar(false); setPanel(panel) }
  const nav = <aside>
    <header><Brand />
      <button className="icon desktop" aria-label="收起侧栏" onClick={() => setCompact(true)}><PanelLeft /></button>
      <button className="icon mobile" aria-label="关闭侧栏" onClick={dismiss}><X /></button>
    </header>
    <button className="primary new" data-testid="new-chat" onClick={() => open()}><Plus />新会话</button>
    <nav>
      <button onClick={() => show('knowledge')}><BookOpen />知识库</button>
      <button onClick={() => show('memory')}><Brain />长期记忆</button>
    </nav>
    <h3 className="history"><History />最近会话</h3>
    <div className="recent">
      {!tasks.length && <p className="hint">暂无会话</p>}
      {tasks.map(task => <button key={task.id} aria-current={current === task ? 'page' : undefined}
        title={task.prompt} onClick={() => open(task)}>
        {task.project ? <FolderOpen /> : <MessageSquare />}
        <span className="truncate">{task.project && <small className="truncate">{task.project.name}</small>}{task.prompt}</span>
        {task.status !== 'completed' &&
          <span className={`dot ${task.status}`} title={statuses[task.status]} aria-label={statuses[task.status]} />}
      </button>)}
    </div>
    <nav><button onClick={() => show('settings')}><Settings />设置</button></nav>
    <button className="device" onClick={() => show('device')}>
      <span className="avatar"><MonitorSmartphone /></span>
      <span className="truncate">{session.device.name}<small>设备与权限</small></span><ChevronUp />
    </button>
  </aside>

  return <div className={`workspace ${compact ? 'compact' : ''}`}>
    <div className="desktop">{!compact && !sidebar && nav}</div>
    {sidebar && <Modal title="导航" close={dismiss}>{nav}</Modal>}
    <FolderManager api={api} session={session} refresh={refresh}>
    <main>
      <header className="topbar">
        <button className="icon mobile" aria-label="打开侧栏" onClick={() => setSidebar(true)}><Menu /></button>
        {compact && <button className="icon desktop" aria-label="展开侧栏" onClick={() => setCompact(false)}><PanelLeft /></button>}
        <strong className="truncate">{current ? current.prompt : '新会话'}</strong>
        <span className={`connection ${connection}`} role="status"><span className="dot" />{connections[connection]}</span>
        <button className="icon" aria-label="设备与权限" onClick={() => show('device')}>
          <ShieldCheck className="desktop" /><Ellipsis className="mobile" />
        </button>
      </header>
      {current ? <Conversation key={current.id} api={api} session={session} task={current}
        tasks={tasks} ready={ready} created={created} open={open} />
        : hash.startsWith('#task=') ? <div className="center">{ready ? '找不到此会话' : '正在同步会话…'}
          <button className="secondary" onClick={() => open()}>新会话</button></div>
        : <Composer key={draft} api={api} session={session} ready={ready} created={created} />}
    </main>
    </FolderManager>
    {panel && <Modal title={{ memory: '长期记忆', knowledge: '知识库', device: '设备与权限', settings: '设置' }[panel]} close={dismiss}>
      {panel === 'settings' && <ModelSettings session={session} api={api} refresh={refresh}
        device={() => show('device')} folders={() => {
          dismiss()
          window.dispatchEvent(new Event('xuan:manage-folders'))
        }} />}
      {panel === 'knowledge' && <Knowledge session={session} api={api} />}
      {panel === 'memory' && <Memories session={session} api={api} />}
      {panel === 'device' && <Device session={session} api={api} done={() => unpair('')} />}
    </Modal>}
  </div>
}
