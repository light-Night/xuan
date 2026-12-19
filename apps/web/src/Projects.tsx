import { useEffect, useRef, useState, type FormEvent } from 'react'
import {
  Check, ChevronRight, Folder, FolderOpen, FolderPlus, Folders, HardDrive,
  LoaderCircle, MessageSquare, Monitor, ShieldCheck, X,
} from 'lucide-react'
import { errorText, projectPath, type Project } from './api'
import { ErrorNote, Modal } from './Shared'
import type { PageProps } from './Workspace'
import './projects.css'

type Props = PageProps & { project?: Project; choose: (project?: Project) => void }
type Listing = { folders: string[]; binding: string }

function Authorization({ read }: { read: boolean }) {
  return <div className="project-empty">
    <Monitor />
    <strong>{read ? '还没有可用的 Mac 文件夹' : '此浏览器还没有读取权限'}</strong>
    <p>在 Mac 的 Xuan 设置中打开「目录与工具」，点击「选择目录…」，选好文件夹后点击「应用更改」。</p>
    {!read && <p>请在 Mac 上重新配对此浏览器，确认配对时勾选「读取与检索」。</p>}
    <p>授权后刷新网页。也可以直接使用普通会话。</p>
  </div>
}

function SavedProjects({ api, session, project, choose }: Props) {
  const [items, setItems] = useState<Project[]>()
  const [error, setError] = useState('')
  useEffect(() => {
    let active = true
    api<{ projects: Project[] }>('projects')
      .then(data => { if (active) setItems(data.projects) })
      .catch(e => { if (active) setError(errorText(e)) })
    return () => { active = false }
  }, [api])
  return <>
    <p className="hint">选择项目后，会话可读取该文件夹及其子目录。写入需另行授权。</p>
    <ErrorNote message={error} />
    {!items && !error && <p className="pending"><LoaderCircle className="spin" />正在加载项目…</p>}
    {items?.length === 0 && <p className="hint">暂无可用项目。可以新建项目，或在 Mac 上检查原文件夹的授权。</p>}
    {!!items?.length && <div className="folder-list">
      {items.map(p => <button key={p.id} onClick={() => choose(p)}>
        <FolderOpen />
        <span><strong>{p.name}</strong><small>{projectPath(session, p)}</small></span>
        {project?.id === p.id ? <Check /> : <ChevronRight />}
      </button>)}
    </div>}
  </>
}

function NewProject({ api, session, choose }: Props) {
  const form = useRef<HTMLFormElement>(null)
  const [name, setName] = useState('')
  const [root, setRoot] = useState('')
  const [parts, setParts] = useState<string[]>([])
  const [listing, setListing] = useState<Listing>()
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState('')
  const path = parts.join('/')
  const selected = session.roots.find(r => r.id === root)
  const crumbs = [selected?.name || root, ...parts]
  function browse(id: string, next: string[]) {
    setListing(undefined)
    setError('')
    setRoot(id)
    setParts(next)
  }
  useEffect(() => {
    if (!root) return
    let active = true
    api<Listing>('folders', 'POST', { root, path })
      .then(data => { if (active) setListing(data) })
      .catch(e => { if (active) setError(errorText(e)) })
    return () => { active = false }
  }, [api, root, path])
  async function create(e: FormEvent) {
    e.preventDefault()
    if (!name.trim() || !listing || saving) return
    setSaving(true)
    try {
      const project = await api<Project>('projects', 'POST', { name: name.trim(), root, path, binding: listing.binding })
      if (form.current) choose(project)
    } catch (e) {
      setError(errorText(e))
      setSaving(false)
    }
  }
  return <form ref={form} className="stack project-form" onSubmit={create}>
    <label>项目名称
      <input placeholder="例如：春季读书会" value={name} maxLength={64} required
        disabled={saving} onChange={e => setName(e.target.value)} />
    </label>
    <div>
      <div className="row apart"><h3>选择文件夹</h3><span className="hint"><ShieldCheck />仅限 Mac 已授权目录</span></div>
      <div className="picker">
        <nav aria-label="文件夹路径">
          <button type="button" disabled={saving || !root} onClick={() => browse('', [])}><HardDrive />Mac</button>
          {root && crumbs.map((label, i) => <span key={i}>
            <ChevronRight /><button type="button" disabled={saving || i === parts.length}
              onClick={() => browse(root, parts.slice(0, i))}>{label}</button>
          </span>)}
        </nav>
        <div className="folder-list">
          {!root && session.roots.map(r => <button type="button" key={r.id} onClick={() => browse(r.id, [])}>
            <Folder /><span>{r.name || r.id}</span><small>{r.writable ? '可申请写入' : '只读'}</small><ChevronRight />
          </button>)}
          {root && !listing && !error && <p className="pending"><LoaderCircle className="spin" />正在读取文件夹…</p>}
          {listing?.folders.map(child => <button key={child} type="button" disabled={saving}
            onClick={() => browse(root, [...parts, child])}>
            <Folder /><span>{child}</span><ChevronRight />
          </button>)}
          {listing?.folders.length === 0 && <p className="hint">没有子文件夹，可直接使用当前文件夹。</p>}
        </div>
      </div>
    </div>
    <ErrorNote message={error} />
    <p className="hint">会话可读取所选文件夹及其子目录。写入需另行授权并逐次审批。</p>
    <div className="row apart">
      <span className="chosen-folder"><FolderOpen />{listing ? crumbs.join('/') : '尚未选择文件夹'}</span>
      <button className="primary" disabled={!listing || !name.trim() || saving}>
        {saving && <LoaderCircle className="spin" />}创建并使用
      </button>
    </div>
  </form>
}

export function Projects(props: Props & { disabled: boolean }) {
  const { project, session, disabled } = props
  const [panel, setPanel] = useState<'new' | 'saved'>()
  const read = session.device.permissions.includes('read')
  const authorized = read && session.roots.length > 0
  function choose(value?: Project) {
    setPanel(undefined)
    props.choose(value)
  }
  return <>
    <div className="project-bar">
      {project ? <>
        <button className="project-current" disabled={disabled} onClick={() => setPanel('saved')}>
          <FolderOpen /><span>{project.name}<small>{projectPath(session, project)}</small></span>
        </button>
        <button className="text-btn" disabled={disabled} onClick={() => choose()}><X />切回普通会话</button>
      </> : <>
        <span><MessageSquare />普通会话</span>
        <button disabled={disabled} onClick={() => setPanel('saved')}><Folders />选择项目</button>
        <button disabled={disabled} onClick={() => setPanel('new')}><FolderPlus />新建项目</button>
      </>}
    </div>
    {panel && <Modal title={panel === 'new' ? '新建项目' : '选择项目'} close={() => setPanel(undefined)}>
      {!authorized ? <Authorization read={read} />
        : panel === 'new' ? <NewProject {...props} choose={choose} />
        : <div className="stack">
          <SavedProjects {...props} choose={choose} />
          <button className="secondary" onClick={() => setPanel('new')}><FolderPlus />新建项目</button>
        </div>}
    </Modal>}
  </>
}
