import { useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type FormEvent, type ReactNode } from 'react'
import { BottomSheet, RemoteWorkspace, type RemoteWorkspaceHandle, type RemoteWorkspaceTarget } from '@helico/remote-client'
import type { RpcClient } from '@helico/protocol'
import helicoLogo from '../../../../frontend/src/assets/helico.webp'
import type { Computer, MobileNative, NativeEvents } from './native-contract'
import { maxPairingLinkLength, type MobileSession } from './session'
import { base64FromImage, fileFromNative } from './images'
import { getLanguage, getLocale, strings, type Language, type Strings } from './strings'
import { UpdateSettings, useAndroidUpdates } from './updates'

const offlineRpc: Pick<RpcClient, 'call' | 'on'> = {
  async call() { throw new Error('Offline') },
  on() { return () => {} }
}

const glyphs = {
  back: 'm14 6-6 6 6 6',
  settings: 'M12 12a3.5 3.5 0 1 0 0-7 3.5 3.5 0 0 0 0 7Zm-6.5 7v-1a4 4 0 0 1 4-4h5a4 4 0 0 1 4 4v1',
  history: 'M20 10V5H4v12h3v3l4-3m7 4a4 4 0 1 0 0-8 4 4 0 0 0 0 8Zm0-6v2l1 1M7 9h9m-9 4h4',
  chats: 'M20 11.5a7.5 7.5 0 0 1-7.5 7.5 9 9 0 0 1-3.2-.6L4 20l1.6-4.6A7.5 7.5 0 1 1 20 11.5Z',
  tasks: 'M4 6h2m4 0h10M4 12h2m4 0h10M4 18h2m4 0h10',
  pending: 'M6 16h12l-1.5-2.5V9.6a4.5 4.5 0 0 0-9 0v3.9L6 16Zm4 3a2.2 2.2 0 0 0 4 0M12 4V3',
  monitor: 'M3 5h18v12H3zM8 21h8m-4-4v4',
  add: 'M12 5v14M5 12h14',
  scan: 'M8 3H3v5m13-5h5v5M3 16v5h5m13-5v5h-5M5 12h14',
  lock: 'M5 10h14v11H5zm3 0V7a4 4 0 0 1 8 0v3m-4 4v3',
  next: 'm9 6 6 6-6 6'
}

function Icon({ name }: { name: keyof typeof glyphs }) {
  return <svg aria-hidden="true" viewBox="0 0 24 24" width="22" height="22" fill="none" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round" strokeLinejoin="round"><path d={glyphs[name]} /></svg>
}

function Toolbar({ title, back, action, text }: { title: string; back?: () => void; action?: ReactNode; text: Strings }) {
  return <header className="mobile-toolbar">
    {back ? <button className="icon-button" aria-label={text.back} onClick={back}><Icon name="back" /></button>
      : <img className="brand-mark" alt="" width="36" height="36" src={helicoLogo} />}
    <h1>{title}</h1>
    {action}
  </header>
}

type WorkspaceTab = 'chats' | 'tasks' | 'pending'

function Navigation({ active, text, pendingCount = 0, hasComputer = true, onTab, onSettings }: {
  active: WorkspaceTab | 'settings'; text: Strings; pendingCount?: number; hasComputer?: boolean
  onTab: (tab: WorkspaceTab) => void; onSettings: () => void
}) {
  return <nav className="mobile-navigation" aria-label={text.navigation}>
    {(['chats', 'tasks', 'pending', 'settings'] as const).map((entry) =>
      <button type="button" key={entry} aria-current={active === entry ? 'page' : undefined}
        disabled={!hasComputer && (entry === 'tasks' || entry === 'pending')}
        onClick={entry === 'settings' ? onSettings : () => onTab(entry)}>
        <span className="mobile-nav-icon">
          <Icon name={entry} />
          {entry === 'pending' && pendingCount > 0 && <span className="mobile-nav-count">{pendingCount > 99 ? '99+' : pendingCount}</span>}
        </span>
        <span>{text[entry]}</span>
      </button>
    )}
  </nav>
}

function HomeToolbar({ title, text, status, connected, onHistory, onComputers }: {
  title: string; text: Strings; status: string; connected: boolean; onHistory?: () => void; onComputers: () => void
}) {
  return <header className="mobile-home-toolbar">
    {onHistory && <button type="button" className="icon-button" onClick={onHistory} aria-label={text.history}><Icon name="history" /></button>}
    <div className="mobile-home-heading">
      <h1>{title}</h1>
      <p data-online={connected} role="status"><i aria-hidden="true" />{status}</p>
    </div>
    <button type="button" className="icon-button" onClick={onComputers} aria-label={text.computers}><Icon name="monitor" /></button>
  </header>
}

type ImageSource = 'camera' | 'photos'
type Theme = 'system' | 'light' | 'dark'
const themeKey = 'helico:mobile-theme'

function getTheme(): Theme {
  try {
    const saved = localStorage.getItem(themeKey)
    if (saved === 'light' || saved === 'dark') return saved
  } catch { return 'system' }
  return 'system'
}

function PairingCodeForm({ prompt, submitting, submit, text }: {
  prompt: NativeEvents['pairing']; submitting: boolean; submit: (code: string) => void; text: Strings
}) {
  const [code, setCode] = useState('')
  return <form className="pair-confirm pair-code-form" onSubmit={(event) => {
    event.preventDefault()
    submit(code)
  }}>
    <div className="panel-icon"><Icon name="lock" /></div>
    <label htmlFor="pair-code">{text.codeTitle}</label>
    <p className="confirmation-computer">{prompt.computer}</p>
    <p id="pair-code-help">{text.codeHelp}</p>
    <input id="pair-code" aria-describedby="pair-code-help" type="text" inputMode="numeric" pattern="[0-9]{6}"
      maxLength={6} autoComplete="off" disabled={submitting} value={code}
      onChange={(event) => setCode(event.target.value.replace(/\D/g, '').slice(0, 6))} />
    {prompt.state === 'incorrect-code' && <p className="mobile-error" role="alert">{text.codeIncorrect.replace('{count}', String(prompt.attemptsLeft ?? 0))}</p>}
    <button className="primary" type="submit" disabled={submitting || code.length !== 6}>{submitting ? text.codeSubmitting : text.codeSubmit}</button>
  </form>
}

type WebOptions = {
  target?: RemoteWorkspaceTarget
  matches?: (computer: Computer) => boolean
  scanAvailable: boolean
  normalizePairingLink: (value: string) => string
}

export function App({ session, native, web }: { session: MobileSession; native: MobileNative; web?: WebOptions }) {
  const state = useSyncExternalStore(session.subscribe, session.getState)
  const [language, setLanguage] = useState(getLanguage)
  const [theme, setTheme] = useState(getTheme)
  const [forgotten, setForgotten] = useState<Computer>()
  const [clipboardError, setClipboardError] = useState(false)
  const [imageChoice, setImageChoice] = useState<(source: ImageSource | null) => void>()
  const [landingTab, setLandingTab] = useState<WorkspaceTab>('chats')
  const [keyboardHeight, setKeyboardHeight] = useState<number>()
  const [webTarget, setWebTarget] = useState(web?.target)
  const backRef = useRef<RemoteWorkspaceHandle>(null)
  const locale = getLocale(language)
  const text = strings[locale]
  const selected = state.selected
  const workspaceTarget = selected && web?.matches?.(selected.computer) ? webTarget : undefined
  const connection = selected?.connection
  const rpc = useMemo(() => connection ? session.createRpc(connection) : offlineRpc, [connection, session])
  const online = selected?.status === 'online' && !!connection
  const update = useAndroidUpdates(native, state.androidUpdates && state.phase === 'ready' && state.foreground && !state.locked)

  useEffect(() => { void session.initialize() }, [session])

  useEffect(() => {
    if (state.phase === 'ready' && !state.locked && state.foreground && state.page === 'home' && state.computers.length > 0) {
      void session.openRecentComputer(webTarget ? web?.matches : undefined)
    }
  }, [session, state.phase, state.locked, state.foreground, state.page, state.computers.length, web, webTarget])

  useEffect(() => {
    if (workspaceTarget && state.page === 'workspace' && selected?.cacheReady) setWebTarget(undefined)
  }, [workspaceTarget, state.page, selected?.cacheReady])

  useEffect(() => {
    document.documentElement.lang = locale
    document.title = text.name
  }, [locale, text.name])

  useLayoutEffect(() => {
    const preference = window.matchMedia('(prefers-color-scheme: dark)')
    const apply = () => {
      const resolved = theme === 'system' ? (preference.matches ? 'dark' : 'light') : theme
      document.documentElement.dataset.theme = resolved
      document.querySelector('meta[name="theme-color"]')?.setAttribute('content', resolved === 'dark' ? '#131314' : '#fcfaf7')
    }
    apply()
    if (theme === 'system') {
      preference.addEventListener('change', apply)
      return () => preference.removeEventListener('change', apply)
    }
  }, [theme])

  useEffect(() => {
    const viewport = window.visualViewport
    let fullHeight = window.innerHeight
    let width = window.innerWidth
    const resize = () => {
      if (width !== window.innerWidth) {
        width = window.innerWidth
        fullHeight = window.innerHeight
      }
      const height = Math.round(viewport?.height ?? window.innerHeight)
      const typing = document.activeElement instanceof HTMLTextAreaElement || document.activeElement instanceof HTMLInputElement
      if (!typing) fullHeight = Math.max(height, window.innerHeight)
      setKeyboardHeight(typing && fullHeight - height > 100 ? height : undefined)
    }
    window.addEventListener('resize', resize)
    viewport?.addEventListener('resize', resize)
    document.addEventListener('focusin', resize)
    return () => {
      window.removeEventListener('resize', resize)
      viewport?.removeEventListener('resize', resize)
      document.removeEventListener('focusin', resize)
    }
  }, [])

  useEffect(() => {
    if (!state.locked && state.page === 'workspace') return
    if (imageChoice) {
      imageChoice(null)
      setImageChoice(undefined)
    }
    if (state.locked) setForgotten(undefined)
  }, [imageChoice, state.locked, state.page])

  function closeImageChoice(source: ImageSource | null) {
    imageChoice?.(source)
    setImageChoice(undefined)
  }

  function goBack() {
    if (state.locked) return false
    if (imageChoice) { closeImageChoice(null); return true }
    if (forgotten) { setForgotten(undefined); return true }
    if (state.page === 'pair') { void session.cancelPair(); return true }
    if (state.page === 'workspace') return backRef.current?.back() ?? false
    if (state.page !== 'home') { openHome(); return true }
    return false
  }

  function openHome(tab: WorkspaceTab = 'chats') {
    setLandingTab(tab)
    const computer = state.selected?.computer ?? state.computers[0]
    if (computer) session.select(computer.key)
    else session.showPage('home')
  }

  const handleBack = useRef(goBack)
  handleBack.current = goBack
  useEffect(() => {
    const stop = native.on('back', () => {
      const dialog = document.querySelector<HTMLDialogElement>('dialog[open]')
      if (dialog) dialog.dispatchEvent(new Event('cancel', { cancelable: true }))
      else handleBack.current()
    })
    const escape = (event: KeyboardEvent) => {
      if (event.key === 'Escape' && !event.defaultPrevented && !document.querySelector('dialog[open]') && handleBack.current()) event.preventDefault()
    }
    window.addEventListener('keydown', escape)
    return () => { stop(); window.removeEventListener('keydown', escape) }
  }, [native])

  function changeLanguage(value: Language) {
    setLanguage(value)
    try { localStorage.setItem('helico:mobile-language', value) } catch { return }
  }

  function changeTheme(value: Theme) {
    setTheme(value)
    try { localStorage.setItem(themeKey, value) } catch { return }
  }

  async function paste() {
    setClipboardError(false)
    try {
      const value = (await native.readClipboard()).trim()
      if (value) session.setLink(web?.normalizePairingLink(value) || value)
    } catch {
      setClipboardError(true)
    }
  }

  async function pickImage() {
    if (!connection) return null
    const stillSelected = session.captureSelection()
    const source = await new Promise<ImageSource | null>((resolve) => setImageChoice(() => resolve))
    if (!source || !session.isCurrent(connection.connectionId)) return null
    const image = await (source === 'camera' ? native.takePhoto() : native.pickImage())
    if (!image) return null
    if (!stillSelected()) throw new Error(text.imageExpired)
    return fileFromNative(image, text.imageInvalid)
  }

  async function saveImage(name: string, image: Blob) {
    const data = await base64FromImage(image, text.imageInvalid)
    if (!connection || !session.isCurrent(connection.connectionId)) throw new Error(text.imageExpired)
    await native.saveImage(name, image.type, data)
  }

  const failure = state.failure === 'lock' ? text.lockFailed
    : state.failure === 'forget' ? text.forgetFailed : state.failure ? text[state.failure] : undefined
  const error = failure && <p className="mobile-error" role="alert">{failure}</p>
  const openComputers = () => session.showPage('computers')
  const openSettings = () => session.showPage('settings')
  const updateNotice = update.notice && <aside className="mobile-notice update-notice" aria-live="polite">
    <button className="quiet" onClick={openSettings}>{text.updateAvailable.replace('{version}', update.notice)}</button>
    <button className="quiet" onClick={update.dismissNotice}>{text.dismiss}</button>
  </aside>

  if (state.phase !== 'ready' || state.locked) {
    return <main className="mobile-shell">
      <Toolbar title={text.name} text={text} />
      <div className="mobile-content">
        <section className="mobile-panel mobile-private">
          <div className="panel-icon"><Icon name="lock" /></div>
          {state.phase === 'ready' && <h2>{text.locked}</h2>}
          {state.phase === 'loading' && <p role="status">{text.initializing}</p>}
          {error}
          {state.phase === 'error' && <button className="primary" onClick={() => void session.initialize()}>{text.retry}</button>}
          {state.phase === 'ready' && <button className="primary" disabled={state.authenticating || !state.foreground} onClick={() => void session.unlock()}>
            {state.authenticating ? text.authenticating : text.unlockButton}
          </button>}
        </section>
      </div>
    </main>
  }

  if (state.page === 'workspace' && selected) {
    return <div className="mobile-shell mobile-workspace" style={keyboardHeight ? { height: keyboardHeight } : undefined}
      data-keyboard-open={!!keyboardHeight || undefined}>
      {selected.status === 'offline' && <aside className="connection-strip" aria-live="polite">
        <span>{failure ?? (selected.cache ? text.offlineCache : text.offline)}</span>
        <button className="quiet" onClick={() => void session.connect()}>{text.tryConnection}</button>
      </aside>}
      {selected.cacheReady ? <div className="workspace-host">
        <RemoteWorkspace key={selected.computer.key}
          computer={selected.computer.name} computerId={selected.computer.key} online={online}
          inboxLayout={{ brandImage: helicoLogo, home: {
            brandTitle: text.name, slogan: text.slogan, initialTab: landingTab,
            renderHeader: ({ tab, connected, status, openHistory }) => <>
              <HomeToolbar title={tab === 'chats' ? text.name : text[tab]} text={text} connected={connected}
                status={`${selected.computer.name} · ${selected.status === 'connecting' ? text.connecting : status}`}
                onHistory={openHistory} onComputers={openComputers} />
              {updateNotice}
            </>,
            renderNavigation: ({ tab, pendingCount, switchTab }) => <Navigation active={tab} text={text} pendingCount={pendingCount}
              onTab={switchTab} onSettings={openSettings} />
          } }}
          access={online ? selected.computer.access : 'view'} rpc={rpc} cache={selected.cache}
          onCacheChange={web ? undefined : (cache) => { if (connection) session.saveCache(cache, connection.connectionId) }}
          locale={locale} onBack={openComputers} backRef={backRef}
          target={workspaceTarget}
          pickImage={pickImage} saveImage={saveImage}
        />
      </div> : <HomeToolbar title={text.name} text={text} connected={false} status={text.connecting} onComputers={openComputers} />}
      {imageChoice && <BottomSheet label={text.imageChoice} closeLabel={text.dismiss} onDismiss={() => closeImageChoice(null)}>
        <div className="hrw-sheet-actions">
          <button onClick={() => closeImageChoice('photos')}>{text.gallery}</button>
          <button onClick={() => closeImageChoice('camera')}>{text.camera}</button>
        </div>
      </BottomSheet>}
    </div>
  }

  if (state.page === 'pair') {
    const { link, status, confirmation, submitting } = state.pairing
    const submit = (event: FormEvent<HTMLFormElement>) => {
      event.preventDefault()
      setClipboardError(false)
      void session.startPair(web?.normalizePairingLink(link) || link)
    }
    return <main className="mobile-shell">
      <Toolbar title={text.pairTitle} text={text} back={goBack} />
      <div className="mobile-content">
        <section className="mobile-panel pair-content">
          {confirmation ? confirmation.state === 'verified'
            ? <p role="status">{text.codeVerified}</p>
            : <PairingCodeForm key={confirmation.attemptsLeft} prompt={confirmation} submitting={!!submitting}
              submit={(digits) => void session.submitPairingCode(digits)} text={text} />
            : status === 'connecting' || status === 'canceling' ? <p role="status">{status === 'canceling' ? text.canceling : text.waiting}</p>
            : <>
              <p>{web ? (web.scanAvailable ? text.webCameraPairHelp : text.webPairHelp) : text.pairHelp}</p>
              {(!web || web.scanAvailable) && <button className="primary" disabled={status !== 'idle'} onClick={() => { setClipboardError(false); void session.scan() }}>
                <Icon name="scan" />
                <span>{status === 'scanning' ? text.scanning : text.scanButton}</span>
              </button>}
              <form className="pair-form" onSubmit={submit}>
                <label htmlFor="pair-link">{text.link}</label>
                <div className="pair-input">
                  <input id="pair-link" type="text" inputMode="url" autoCapitalize="none" autoCorrect="off" autoComplete="off" spellCheck={false} maxLength={maxPairingLinkLength}
                    value={link} disabled={status !== 'idle'} onChange={(event) => { setClipboardError(false); session.setLink(event.target.value) }} />
                  <button type="button" className="quiet" disabled={status !== 'idle'} onClick={() => void paste()}>{text.paste}</button>
                </div>
                {clipboardError && <p className="mobile-error" role="alert">{text.clipboardError}</p>}
                <button className="secondary" disabled={!link.trim() || status !== 'idle'}>{text.pairButton}</button>
              </form>
            </>}
          {(status === 'connecting' || status === 'canceling') && <button className="secondary" disabled={status === 'canceling'} onClick={() => void session.cancelPair()}>{text.cancel}</button>}
          {error}
        </section>
      </div>
    </main>
  }

  if (state.page === 'settings') {
    return <main className="mobile-shell mobile-tab-page">
      <Toolbar title={text.settings} text={text} back={goBack} />
      <div className="mobile-content settings-content">
        {!web && <div className="settings-row">
          <label className="settings-name" htmlFor="native-lock"><strong id="lock-title">{text.lock}</strong><span id="lock-help">{text.lockHelp}</span></label>
          <div className="settings-switch">
            <input id="native-lock" type="checkbox" role="switch" aria-labelledby="lock-title" aria-describedby="lock-help" checked={state.lockEnabled}
              disabled={state.authenticating} onChange={(event) => void session.setLock(event.target.checked)} />
            <span aria-hidden="true" />
          </div>
        </div>}
        <div className="settings-row">
          <label htmlFor="language"><strong>{text.language}</strong></label>
          <select id="language" value={language} onChange={(event) => changeLanguage(event.target.value as Language)}>
            <option value="system">{text.system}</option><option value="zh-CN">简体中文</option><option value="en">English</option>
          </select>
        </div>
        <div className="settings-row">
          <label htmlFor="theme"><strong>{text.theme}</strong></label>
          <select id="theme" value={theme} onChange={(event) => changeTheme(event.target.value as Theme)}>
            <option value="system">{text.themeSystem}</option>
            <option value="light">{text.themeLight}</option>
            <option value="dark">{text.themeDark}</option>
          </select>
        </div>
        {state.androidUpdates && <UpdateSettings update={update} text={text} />}
        {state.computers.length > 0 && <section className="saved-computers">
          <h2>{text.manage}</h2>
          <ul>{state.computers.map((computer) => <li key={computer.key} className="settings-row">
            <div className="settings-name"><strong>{computer.name}</strong><span>{text[computer.access]}</span></div>
            <button className="quiet destructive" onClick={() => setForgotten(computer)} aria-label={`${text.forget} ${computer.name}`}>{text.forget}</button>
          </li>)}</ul>
        </section>}
        {error}
      </div>
      <Navigation active="settings" text={text} hasComputer={state.computers.length > 0} onTab={openHome} onSettings={openSettings} />
      {forgotten && <BottomSheet label={text.forgetTitle} closeLabel={text.dismiss} onDismiss={() => setForgotten(undefined)}>
        <div className="forget-details">
          <p className="confirmation-computer">{forgotten.name}</p>
          <p>{web ? text.webForgetHelp : text.forgetHelp}</p>
          <div className="confirm-actions">
            <button className="secondary" onClick={() => setForgotten(undefined)}>{text.cancel}</button>
            <button className="danger" onClick={() => { void session.forget(forgotten.key); setForgotten(undefined) }}>{text.forget}</button>
          </div>
        </div>
      </BottomSheet>}
    </main>
  }

  if (state.page === 'home') {
    return <main className="mobile-shell mobile-tab-page">
      <HomeToolbar title={text.name} text={text} connected={false} status={text.notPaired} onComputers={openComputers} />
      {updateNotice}
      <div className="mobile-brand-home">
        <img src={helicoLogo} alt="" width="64" height="64" />
        <h2>{text.name}</h2>
        <p>{text.slogan}</p>
      </div>
      <div className="mobile-home-pair">
        <button type="button" className="primary" onClick={() => session.openPair()}><Icon name="scan" />{text.add}</button>
        {error}
        {state.migration && <p className="mobile-notice" role="status">{state.migration === 'imported' ? text.migrated : text.migrationRepair}</p>}
      </div>
      <Navigation active="chats" text={text} hasComputer={false} onTab={openHome} onSettings={openSettings} />
    </main>
  }

  return <main className="mobile-shell">
    <Toolbar title={text.computers} text={text} back={goBack} />
    <div className="mobile-content computers-content">
      {state.computers.length ? <>
        <div className="section-heading"><button className="secondary" onClick={() => session.openPair()}><Icon name="add" />{text.add}</button></div>
        <ul className="computer-list">{state.computers.map((computer) => <li key={computer.key}>
          <button className="computer-row" onClick={() => { setLandingTab('chats'); session.select(computer.key) }}>
            <span className="computer-glyph"><Icon name="monitor" /></span>
            <span className="computer-info">
              <strong>{computer.name}</strong>
              <span>{text[computer.access]}{computer.lastOnlineAt > 0 && <> · {text.lastSeen} {new Intl.DateTimeFormat(locale, { dateStyle: 'short' }).format(computer.lastOnlineAt)}</>}</span>
            </span>
            <Icon name="next" />
          </button>
        </li>)}</ul>
      </> : <section className="mobile-panel pair-empty">
        <div className="panel-icon"><Icon name="monitor" /></div>
        <h2>{text.empty}</h2>
        <p>{web ? text.webPairHelp : text.emptyHelp}</p>
        <button className="primary" onClick={() => session.openPair()}><Icon name="add" />{text.add}</button>
      </section>}
      {state.migration && <p className="mobile-notice" role="status">{state.migration === 'imported' ? text.migrated : text.migrationRepair}</p>}
      {error}
    </div>
  </main>
}
