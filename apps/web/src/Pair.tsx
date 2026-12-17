import { useEffect, useState, type FormEvent } from 'react'
import { ArrowRight, CircleHelp, KeyRound, LoaderCircle, MonitorSmartphone, ShieldCheck } from 'lucide-react'
import { errorText, HttpError, unauthenticated, type Pairing } from './api'
import { Brand, Countdown, ErrorNote, Modal } from './Shared'
import { PairArt } from './PairArt'

function deviceName() {
  const platform = navigator.userAgent.match(/iPhone|iPad|Android|Windows|Macintosh|Linux/)?.[0]
  const browser = /Edg/.test(navigator.userAgent) ? 'Edge'
    : navigator.userAgent.match(/Firefox|Chrome|Safari/)?.[0]
  return [platform, browser].filter(Boolean).join(' · ') || '我的浏览器'
}

export function Pair({ paired, message, initialCode }: {
  paired: () => void; message: string; initialCode: string
}) {
  const [code, setCode] = useState(initialCode)
  const [name, setName] = useState(deviceName)
  const [request, setRequest] = useState<Pairing>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState(message)
  const [help, setHelp] = useState(false)

  useEffect(() => {
    if (!request) return
    let disposed = false
    let timer: ReturnType<typeof setTimeout>
    function fail(reason: string) {
      setRequest(undefined)
      setError(reason)
    }
    async function poll() {
      try {
        const { status } = await unauthenticated<{ status: string }>('pair/poll', 'POST', { id: request!.id })
        if (disposed) return
        if (status === 'approved') return paired()
        if (status === 'denied') return fail('Mac 已拒绝配对，请使用新的配对码。')
        if (status !== 'pending') return fail('配对已过期，请在 Mac 上重新生成配对码。')
        setError('')
      } catch (e) {
        if (disposed) return
        if (e instanceof HttpError && e.status < 500) return fail('配对请求无效或已过期，请重新配对。')
        setError('暂时无法连接到 Mac，正在重试…')
      }
      timer = setTimeout(poll, 2000)
    }
    timer = setTimeout(poll, 2000)
    return () => { disposed = true; clearTimeout(timer) }
  }, [request, paired])

  async function submit(e: FormEvent) {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      const result = await unauthenticated<Pairing>('pair/start', 'POST', { code: code.trim(), name: name.trim() })
      setRequest(result)
      setCode('')
    } catch (e) {
      setError(e instanceof HttpError && e.status < 500
        ? (e.status === 429 ? '尝试次数过多，请稍后再试。' : '配对失败，请检查设备名称和配对码是否有效。')
        : errorText(e))
    } finally {
      setBusy(false)
    }
  }

  return <div className="pair-page">
    <header className="pair-header">
      <Brand />
      <button className="text-btn" onClick={() => setHelp(true)}><CircleHelp />配对帮助</button>
    </header>
    <main className="pair-main">
      <PairArt />
      <div className="pair-content">
        {request ? <>
          <h1>在 Mac 上确认</h1>
          <p>核对两端的校验短语和设备名称，确认一致后，在 Mac 上授权「{name}」。</p>
          <div className="phrase" data-testid="pair-phrase">{request.phrase}</div>
          <Countdown until={request.expiresAt}>{(expired, remaining) => <div className="pending">
            {!expired && <LoaderCircle className="spin" />}
            {expired ? '已到期，请重新配对' : `等待 Mac 确认 · ${remaining}`}
          </div>}</Countdown>
          <ErrorNote message={error} />
          <button className="secondary full" onClick={() => { setRequest(undefined); setError('') }}>返回配对</button>
        </> : <>
          <h1>配对到 Mac</h1>
          <p>输入 Mac 上 Xuan 生成的一次性配对码，<br />连接你的个人助手。</p>
          <form onSubmit={submit}>
            <label>配对码
              <span className="field"><KeyRound />
                <input placeholder="输入一次性配对码" data-testid="pair-code" autoComplete="one-time-code"
                  autoCapitalize="off" spellCheck={false} value={code} onChange={e => setCode(e.target.value)} required />
              </span>
            </label>
            <label>设备名称
              <span className="field"><MonitorSmartphone />
                <input placeholder="例如：我的手机" data-testid="pair-name" value={name}
                  onChange={e => setName(e.target.value)} required />
              </span>
            </label>
            <ErrorNote message={error} />
            <button className="primary full" data-testid="pair-start" disabled={busy || !code.trim() || !name.trim()}>
              {busy ? <><LoaderCircle className="spin" />正在连接</> : <>开始配对<ArrowRight /></>}
            </button>
          </form>
        </>}
        <small><ShieldCheck />仅授权当前浏览器，可随时在 Mac 上撤销</small>
      </div>
    </main>
    {help && <Modal title="如何配对" close={() => setHelp(false)}>
      <ol className="instructions">
        <li>在 Mac 菜单栏打开 Xuan，生成一次性配对码。</li>
        <li>在这里输入配对码和便于识别的设备名称，点击「开始配对」。</li>
        <li>核对两端校验短语，在 Mac 上选择权限并确认。短语不一致时请拒绝配对。</li>
      </ol>
      <p className="hint">请保持 Mac 唤醒并联网。配对码过期或已使用时，需要重新生成。</p>
    </Modal>}
  </div>
}
