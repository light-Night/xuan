import { useEffect, useRef, useState, type FormEvent } from 'react'
import {
  ArrowLeft, BarChart3, Check, Cloud, Cpu, FolderOpen, KeyRound, LoaderCircle, MonitorSmartphone,
  Orbit, Pencil, Plus, RefreshCw, ShieldCheck, Star, Trash2,
} from 'lucide-react'
import { errorText, HttpError, type Client, type Session } from './api'
import { ErrorNote } from './Shared'
import { TokenStats } from './TokenStats'
import type { PageProps } from './Workspace'
import './models.css'

const providers = {
  ollama: { label: 'Ollama', url: 'http://127.0.0.1:11434', example: 'qwen3.5:9b-mlx' },
  openai: { label: 'OpenAI 兼容', url: 'https://api.openai.com/v1', example: 'gpt-4.1' },
  anthropic: { label: 'Anthropic', url: 'https://api.anthropic.com/v1', example: 'claude-sonnet-4-5' },
  gemini: { label: 'Gemini', url: 'https://generativelanguage.googleapis.com/v1beta', example: 'gemini-2.5-flash' },
}
type Provider = keyof typeof providers
type Fields = { name: string; model: string; provider: Provider; url: string }
type Entry = Fields & { id: string }
type Settings = { models: Entry[]; revision: string }
type Change = { action: 'save'; fields: Fields; id?: string; key?: string } | { action: 'default' | 'remove'; id: string }
type Props = PageProps & { refresh: (s: Session) => void; folders: () => void; device: () => void }

function installedBase(models: Entry[]) {
  return models.find(m => m.provider === 'ollama')?.url.replace(/\/+$/, '') || providers.ollama.url
}

function Installed({ api, choose }: { api: Client; choose: (tag: string) => void }) {
  const [tags, setTags] = useState<string[]>()
  const [retry, setRetry] = useState(0)
  const [failed, setFailed] = useState(false)
  useEffect(() => {
    let active = true
    api<{ tags: string[] }>('settings/ollama')
      .then(data => { if (active) setTags(data.tags) })
      .catch(() => { if (active) setFailed(true) })
    return () => { active = false }
  }, [api, retry])
  return <div className="installed">
    <div className="row apart">
      <span>本机已安装{tags && ` · ${tags.length}`}</span>
      {tags || failed ? <button type="button" className="text-btn" onClick={() => {
        setTags(undefined); setFailed(false); setRetry(retry + 1)
      }}><RefreshCw />重新检测</button> : <LoaderCircle className="spin" />}
    </div>
    {failed && <p>未连接到 Ollama。请启动服务后重试，或手动填写模型名。</p>}
    {tags?.length === 0 && <p>暂未发现本地模型，请先在 Ollama 中下载。</p>}
    {!!tags?.length && <div>{tags.map(tag =>
      <button key={tag} type="button" onClick={() => choose(tag)}>{tag}</button>)}</div>}
  </div>
}

function Editor({ api, models, entry, cancel, save, busy, error }: {
  api: Client; models: Entry[]; entry: Entry; cancel: () => void
  save: (change: Change) => void; busy: boolean; error: string
}) {
  const [provider, setProvider] = useState(entry.provider)
  const [url, setURL] = useState(entry.url)
  const [model, setModel] = useState(entry.model)
  const [name, setName] = useState(entry.name)
  const key = useRef<HTMLInputElement>(null)
  const local = provider === 'ollama'
  const base = url.trim().replace(/\/+$/, '')
  const shared = !local && models.some(m => m.provider !== 'ollama' && m.url.replace(/\/+$/, '') === base)
  const changedTarget = entry.id && (entry.model !== model.trim() || entry.provider !== provider || entry.url.replace(/\/+$/, '') !== base)

  function submit(e: FormEvent) {
    e.preventDefault()
    if (busy) return
    const secret = key.current?.value
    if (key.current) key.current.value = ''
    save({ action: 'save', id: entry.id, fields: {
      name: name.trim() || model.trim(), model: model.trim(), provider, url: base,
    }, ...(secret && { key: secret }) })
  }

  return <form className="model-editor stack" autoComplete="off" onSubmit={submit}>
    <div className="row">
      <button type="button" className="icon" disabled={busy} onClick={cancel} aria-label="返回模型列表"><ArrowLeft /></button>
      <h3>{entry.id ? '编辑模型' : local ? '添加本地模型' : '添加在线模型'}</h3>
    </div>
    {!local && <div className="model-providers">
      {(['openai', 'anthropic', 'gemini'] as const).map(kind =>
        <button type="button" key={kind} aria-pressed={kind === provider} disabled={busy}
          onClick={() => {
            if (kind === provider) return
            setProvider(kind); setURL(providers[kind].url); setModel('')
          }}>{providers[kind].label}</button>)}
    </div>}
    {local && base === installedBase(models) && <Installed api={api} choose={setModel} />}
    <div className="model-fields">
      <label>模型名
        <input required autoCapitalize="none" spellCheck={false} value={model} onChange={e => setModel(e.target.value)}
          disabled={busy} placeholder={providers[provider].example} maxLength={256} />
      </label>
      <label>显示名称
        <input value={name} disabled={busy} onChange={e => setName(e.target.value)} placeholder="选填，默认使用模型名" maxLength={64} />
      </label>
    </div>
    <label>{local ? 'Ollama 地址' : 'API 地址（Base URL）'}
      <input type="url" required autoCapitalize="none" spellCheck={false} value={url} onChange={e => setURL(e.target.value)}
        maxLength={2048} disabled={busy} placeholder={providers[provider].url} />
    </label>
    <p className="hint">{local ? '仅支持本机回环 IP。请使用完整标签，并在 Ollama 开启 OLLAMA_NO_CLOUD=1。'
      : '可自定义 HTTPS 地址，包含版本路径，不含密钥、查询参数或请求路径。'}</p>
    {!local && <>
      <label>API 密钥
        <input ref={key} key={provider + url} type="password" disabled={busy} required={!shared}
          autoComplete="off" spellCheck={false} maxLength={4096} pattern="[!-~]+"
          title="仅填写密钥，不含空格、换行或 Bearer 前缀"
          placeholder={shared ? '留空沿用此地址的密钥，填写则替换' : '仅填写密钥，不含 Bearer 前缀'} />
      </label>
      <p className="hint"><KeyRound />密钥仅写入 Mac 钥匙串，同一地址的模型共用。请确认地址可信，调用可能产生费用。</p>
    </>}
    {changedTarget && <p className="hint">修改模型或地址后，使用旧模型的待执行计划需要重新创建。</p>}
    <ErrorNote message={error} />
    <div className="row">
      <button className="secondary" type="button" disabled={busy} onClick={cancel}>取消</button>
      <button className="primary" disabled={busy || !model.trim() || !base}>
        {busy && <LoaderCircle className="spin" />}保存模型
      </button>
    </div>
  </form>
}

export function ModelSettings({ api, session, refresh, folders, device }: Props) {
  const [tab, setTab] = useState<'models' | 'tokens'>('models')
  const [data, setData] = useState<Settings>()
  const [editor, setEditor] = useState<Entry>()
  const [remove, setRemove] = useState<Entry>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [message, setMessage] = useState('')
  const cloud = session.device.permissions.includes('cloud')
  const editable = session.manageModels
  useEffect(() => {
    if (!editable) return
    let active = true
    api<Settings>('settings/models').then(next => { if (active) setData(next) })
      .catch(e => { if (active) setError(errorText(e)) })
    return () => { active = false }
  }, [api, editable])

  function reset() { setTab('models'); setEditor(undefined); setRemove(undefined); setMessage(''); setError('') }
  async function change(input: Change) {
    if (busy || !data) return
    setBusy(true)
    setError('')
    setMessage('')
    try {
      const next = await api<Settings>('settings/models', 'POST', { ...input, revision: data.revision })
      setData(next)
      reset()
      setMessage({ default: '已设为默认模型', save: '模型已保存', remove: '模型已移除' }[input.action])
      // Keep the server's permission-filtered model list, including any folder
      // updates approved on the Mac while the credential dialog was open.
      refresh(await api<Session>('session'))
    } catch (e) {
      if (e instanceof HttpError && e.status === 409) setError('模型列表已更改，请关闭并重新打开设置。')
      else if (e instanceof HttpError && e.message === 'model credential unavailable in macOS Keychain') {
        setError('未能保存密钥。请检查 Mac 钥匙串是否已解锁并授权，再重新填写。')
      } else if (e instanceof HttpError && e.message === 'invalid model configuration') {
        setError('请核对模型名、服务地址和密钥格式。仅支持本机 Ollama 或 HTTPS 在线服务。')
      } else setError(errorText(e))
    } finally { setBusy(false) }
  }

  const models = data?.models ?? []
  const shown = editable ? models : session.models.map(m => ({ ...m, provider: m.provider as Provider, url: '' }))
  function group(local: boolean) {
    const list = shown.filter(m => (m.provider === 'ollama') === local)
    const provider = local ? 'ollama' : 'openai'
    return <section className="model-group">
      <div className="row apart">
        <h3>{local ? <Cpu /> : <Cloud />}{local ? '本地模型' : '在线模型'}<small>{list.length}</small></h3>
        {editable && <button className="secondary" disabled={busy} onClick={() => {
          reset()
          setEditor({ provider, id: '', name: '', model: '', url: local ? installedBase(models) : providers.openai.url })
        }}><Plus />{local ? '添加本地模型' : '添加在线模型'}</button>}
      </div>
      <div className="model-list">
        {!list.length && <p className="hint">{!editable ? '暂无可用模型' : local ? '连接 Mac 上的 Ollama，使用已安装的模型。'
          : '支持 OpenAI 兼容接口、Anthropic 和 Gemini。'}</p>}
        {list.map(m => <article key={m.id}>
          <div className="model-info">
            <strong>{m.name || m.model}{m === models[0] && <span><Check />默认</span>}</strong>
            <small>{providers[m.provider].label} · {m.model}</small>
          </div>
          {editable && <div className="row">
            {m !== models[0] && <button className="icon" title="设为默认" aria-label={`设为默认：${m.name}`} disabled={busy}
              onClick={() => change({ action: 'default', id: m.id })}><Star /></button>}
            <button className="icon" title="编辑" aria-label={`编辑：${m.name}`} disabled={busy}
              onClick={() => { reset(); setEditor(m) }}><Pencil /></button>
            <button className="icon" disabled={busy || models.length < 2} aria-label={`移除：${m.name}`}
              title={models.length < 2 ? '至少保留一个模型' : '移除'}
              onClick={() => { reset(); setRemove(m) }}><Trash2 /></button>
          </div>}
        </article>)}
      </div>
    </section>
  }

  return <div className="model-settings">
    <nav aria-label="设置分类">
      <button aria-current={tab === 'models' ? 'page' : undefined} disabled={busy} onClick={reset}><Orbit />模型与 API</button>
      <button aria-current={tab === 'tokens' ? 'page' : undefined} disabled={busy}
        onClick={() => { setTab('tokens'); setEditor(undefined); setRemove(undefined); setError(''); setMessage('') }}>
        <BarChart3 />Token 统计
      </button>
      <button disabled={busy} onClick={folders}><FolderOpen />项目目录</button>
      <button disabled={busy} onClick={device}><MonitorSmartphone />设备与权限</button>
    </nav>
    <div className="model-content stack" key={tab === 'tokens' ? 'tokens' : editor ? 'editor' : remove ? 'remove' : 'list'}>
      {tab === 'tokens' ? <TokenStats api={api} session={session} />
        : editor ? <Editor api={api} entry={editor} models={models} save={change} busy={busy} cancel={reset} error={error} />
        : remove ? <>
          <h3>移除「{remove.name}」？</h3>
          <p className="hint">所有设备将不再能选择它。已创建的计划可能需要重新创建。历史会话和钥匙串中的共用密钥会保留。</p>
          <ErrorNote message={error} />
          <div className="row"><button className="secondary" disabled={busy} onClick={reset}>取消</button>
            <button className="danger" disabled={busy} onClick={() => change({ action: 'remove', id: remove.id })}>确认移除</button></div>
        </> : <>
          <div><h3>模型与 API</h3>
            <p className="hint">{editable ? '更改对所有设备生效。新会话优先使用默认模型，「仅本地」时跳过在线模型。'
              : '远程连接仅可查看已授权模型。请在 Mac 本机浏览器中打开设置进行管理。'}</p>
          </div>
          <ErrorNote message={error} />
          {editable && !data ? !error && <p className="pending"><LoaderCircle className="spin" />正在读取模型…</p>
            : <>{group(true)}{group(false)}</>}
          {editable && <p className="hint"><ShieldCheck />{cloud
            ? '使用在线模型前，请在「任务范围」关闭「仅本地」。每次外发都需确认。'
            : '此浏览器可以配置模型。使用在线模型需在配对时授予「云端模型」权限。'}</p>}
          {message && <p className="pending" role="status"><Check />{message}</p>}
        </>}
    </div>
  </div>
}
