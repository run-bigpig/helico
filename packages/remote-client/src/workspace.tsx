import { useEffect, useImperativeHandle, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type ReactNode, type Ref } from 'react'
import { agentDescriptor, conversationWorking, rpcSchemas, type AgentKind, type Conversation, type MobileAccess, type UiLocale } from '@helico/protocol'
import { BottomSheet } from './bottom-sheet'
import { Chat, emptyDraft, type Draft } from './chat'
import { conversationTitle, folderName, labelsFor } from './labels'
import { HandoffForm, readLaunchAgents } from './launch'
import { canHandOffConversation, remoteError, RemoteSession, type RemoteRpc, type RemoteWorkspaceCache } from './session'
import { CreationForm, TaskDetails, taskStatusLabel } from './task'
import type { SaveImage } from './content'
import { WorkspaceHome, type HomeChatChoice } from './workspace-home'

export type RemoteWorkspaceTarget = { conversationId?: string; requestId?: string; taskId?: string }
export type RemoteWorkspaceHandle = { back(): boolean }
type Tab = 'chats' | 'tasks' | 'pending'
type WorkspaceHomeLayout = {
  brandTitle: string
  slogan: string
  initialTab?: Tab
  renderHeader: (state: { tab: Tab; connected: boolean; status: string; openHistory: () => void }) => ReactNode
  renderNavigation: (state: { tab: Tab; pendingCount: number; switchTab: (tab: Tab) => void }) => ReactNode
}
export type RemoteWorkspaceProps = {
  rpc: RemoteRpc
  computer: string
  access: MobileAccess
  computerId?: string
  online?: boolean
  target?: RemoteWorkspaceTarget
  locale?: UiLocale
  onBack?: () => void
  inboxLayout?: { brandImage: string; home?: WorkspaceHomeLayout }
  backRef?: Ref<RemoteWorkspaceHandle>
  pickImage?: () => Promise<File | null>
  saveImage?: SaveImage
  cache?: unknown
  onCacheChange?: (cache: RemoteWorkspaceCache) => void
}

type Selection =
  | { kind: 'conversation'; id: string; requestId?: string; fromTask?: string; fromChat?: string; handoff?: boolean; initialError?: string }
  | { kind: 'task'; id: string }
  | { kind: 'newChat' | 'newTask' }

const fallbackConnectionIds = new WeakMap<RemoteRpc, number>()
let nextConnectionId = 0

export function RemoteWorkspace(props: RemoteWorkspaceProps) {
  let identity = props.computerId
  if (identity === undefined) {
    let connection = fallbackConnectionIds.get(props.rpc)
    if (connection === undefined) {
      connection = ++nextConnectionId
      fallbackConnectionIds.set(props.rpc, connection)
    }
    identity = `rpc:${connection}:${props.computer}`
  }
  return <Workspace key={identity} {...props} identity={identity} />
}

function targetSelection(target: RemoteWorkspaceTarget | undefined): Selection | null {
  if (target?.conversationId && rpcSchemas['conversations.get'].params.safeParse({ id: target.conversationId }).success) {
    const requestId = target.requestId && target.requestId.length <= 200 ? target.requestId : undefined
    return { kind: 'conversation', id: target.conversationId, requestId }
  }
  if (target?.taskId && target.taskId.length <= 200) return { kind: 'task', id: target.taskId }
  return null
}

function Workspace({ rpc, computer, access, identity, online = true, target, locale = 'zh-CN', onBack, inboxLayout, backRef,
  pickImage, saveImage, cache, onCacheChange }: RemoteWorkspaceProps & { identity: string }) {
  const [session] = useState(() => new RemoteSession(identity, cache))
  const state = useSyncExternalStore(session.subscribe, session.getSnapshot, session.getSnapshot)
  const [selection, setSelection] = useState<Selection | null>(() => targetSelection(target))
  const [tab, setTab] = useState<Tab>(target?.taskId && !target.conversationId ? 'tasks' : target?.requestId ? 'pending' : inboxLayout?.home?.initialTab ?? 'chats')
  const [query, setQuery] = useState('')
  const [historyOpen, setHistoryOpen] = useState(false)
  const [newDraft, setNewDraft] = useState(emptyDraft)
  const [homeAgents, setHomeAgents] = useState<AgentKind[] | null>(null)
  const [agentLoadAttempt, setAgentLoadAttempt] = useState(0)
  const [startingChat, setStartingChat] = useState(false)
  const [startError, setStartError] = useState<string | null>(null)
  const [drafts, setDrafts] = useState<ReadonlyMap<string, Draft>>(new Map())
  const [missingConversation, setMissingConversation] = useState<string | null>(null)
  const labels = labelsFor(locale)
  const home = inboxLayout?.home
  const showHome = !!home && tab === 'chats' && !historyOpen && !selection
  const connected = state.online && online
  const canOperate = connected && state.ready && access === 'operate' && state.access === 'operate'
  const returnsToDetail = selection?.kind === 'conversation' && (selection.handoff || selection.fromChat || selection.fromTask)
  const conversationId = selection?.kind === 'conversation' ? selection.id : null
  const conversation = conversationId ? state.conversations.get(conversationId) : undefined
  const task = selection?.kind === 'task' ? state.tasks.get(selection.id) : undefined
  const cacheCallback = useRef(onCacheChange)
  const cacheWrite = useRef<number | null>(null)
  const startingChatRef = useRef(false)
  const atHome = useRef(showHome)
  atHome.current = showHome

  useLayoutEffect(() => {
    if (online) return session.connect(rpc, access)
  }, [session, online, rpc, access])

  useEffect(() => {
    setHomeAgents(null)
    if (!showHome || !canOperate) return
    let active = true
    setStartError(null)
    void readLaunchAgents(session, labels.enabledAgentsUpgrade).then((agents) => {
      if (active) setHomeAgents(agents)
    }, (failure) => {
      if (active) setStartError(remoteError(failure))
    })
    return () => { active = false }
  }, [showHome, canOperate, session, agentLoadAttempt, labels.enabledAgentsUpgrade])

  useEffect(() => {
    const next = targetSelection(target)
    if (!next) return
    setSelection(next)
    setTab(next.kind === 'task' ? 'tasks' : target?.requestId ? 'pending' : 'chats')
  }, [target?.conversationId, target?.requestId, target?.taskId])

  useLayoutEffect(() => {
    session.watch(conversationId)
  }, [session, conversationId])

  useEffect(() => {
    if (!connected || !state.ready || !conversationId || conversation) return
    let active = true
    setMissingConversation(null)
    void session.getConversation(conversationId).then((found) => {
      if (active && !found) setMissingConversation(conversationId)
    }, () => { if (active) setMissingConversation(conversationId) })
    return () => { active = false }
  }, [session, connected, state.ready, conversationId, conversation])

  useEffect(() => { cacheCallback.current = onCacheChange }, [onCacheChange])
  useEffect(() => {
    if (!connected || !state.ready || !cacheCallback.current || cacheWrite.current !== null) return
    cacheWrite.current = window.setTimeout(() => {
      cacheWrite.current = null
      if (session.getSnapshot().online && session.getSnapshot().ready) cacheCallback.current?.(session.cache())
    }, 450)
  }, [connected, session, state.ready, state.conversations, state.tasks, state.chats])
  useLayoutEffect(() => () => {
    if (cacheWrite.current !== null) window.clearTimeout(cacheWrite.current)
    cacheWrite.current = null
  }, [connected])

  const back = () => {
    if (!selection) {
      if (home && tab !== 'chats') {
        setTab('chats')
        setQuery('')
        return true
      }
      if (!historyOpen) return false
      setHistoryOpen(false)
      setQuery('')
      return true
    }
    if (selection.kind === 'conversation' && selection.handoff) setSelection({ ...selection, handoff: false })
    else if (selection.kind === 'conversation' && selection.fromChat) setSelection({ kind: 'conversation', id: selection.fromChat, fromTask: selection.fromTask })
    else if (selection.kind === 'conversation' && selection.fromTask) setSelection({ kind: 'task', id: selection.fromTask })
    else setSelection(null)
    return true
  }
  const backLabel = returnsToDetail ? labels.back : labels.backToList
  const indexBack = inboxLayout && (selection || historyOpen) ? back : onBack
  const indexBackLabel = inboxLayout && selection ? backLabel : labels.computerBack
  const connectionStatus = !online ? labels.offline : !connected ? labels.loading : `${labels.online} · ${access === 'operate' ? labels.operate : labels.view}`
  const refresh = connected ? () => void session.refresh() : undefined
  const chatToolbar = inboxLayout && selection?.kind === 'conversation' && conversation
    ? {
        backLabel: selection.fromChat || selection.fromTask || (home && tab === 'chats' && !historyOpen) ? labels.back : labels.backToList,
        back,
        computer,
        connectionStatus,
        connected,
        onComputers: onBack,
        onRefresh: refresh,
      }
    : undefined
  useImperativeHandle(backRef, () => ({ back }))

  const switchTab = (next: Tab) => { setTab(next); setQuery(''); setSelection(null); setHistoryOpen(false) }
  const openConversation = (id: string, requestId?: string, fromTask?: string) => setSelection({ kind: 'conversation', id, requestId, fromTask })
  const { conversations, tasks, pendingCount } = useMemo(() => {
    const search = query.trim().toLocaleLowerCase(locale)
    const matches = (...values: string[]) => !search || values.some((value) => value.toLocaleLowerCase(locale).includes(search))
    const all = [...state.conversations.values()].filter((item) => !item.channel)
    const pending = all.filter((item) => item.sessionId && item.chat?.request)
    const conversations = (tab === 'pending' ? pending : all.filter((item) => !item.taskId && !item.parentConversationId && !item.squadRunId && !item.archivedAt))
      .filter((item) => matches(conversationTitle(item, locale), ...item.projectPaths, item.chat?.request?.title ?? ''))
      .sort((left, right) => (right.pinnedAt ?? 0) - (left.pinnedAt ?? 0) || right.updatedAt - left.updatedAt)
    const tasks = [...state.tasks.values()].filter((item) => matches(item.title, ...item.repos.map((repo) => repo.path)))
      .sort((left, right) => right.updatedAt - left.updatedAt)
    return { conversations, tasks, pendingCount: pending.length }
  }, [locale, query, state.conversations, state.tasks, tab])
  const chatMeta = (item: Conversation) => [agentDescriptor(item.agent, locale).label, ...item.projectPaths.slice(0, 1).map(folderName)].join(' · ')
  const handoff = selection?.kind === 'conversation' && selection.handoff && conversation ? (
    <HandoffForm key={conversation.id} session={session} conversation={conversation} usage={state.usage}
      enabled={canOperate && state.watchStatus === 'ready' && canHandOffConversation(conversation)}
      labels={labels} locale={locale} inSheet={!!inboxLayout} enabledAgentsOnly={!!home}
      onDone={() => setSelection((current) => current === selection ? { ...selection, handoff: false } : current)} />
  ) : null
  const setDraft = (id: string, change: (draft: Draft) => Draft) => setDrafts((current) => {
    const next = new Map(current)
    const draft = change(current.get(id) ?? emptyDraft)
    if (draft.text || draft.images.length) next.set(id, draft)
    else next.delete(id)
    return next
  })

  const sendFromHome = async ({ explicitAgent, ...choice }: HomeChatChoice) => {
    const text = newDraft.text.trim()
    const images = newDraft.images.map((image) => image.id)
    if (!showHome || !canOperate || startingChatRef.current || (!text && !images.length)) return
    startingChatRef.current = true
    setStartingChat(true)
    setStartError(null)
    try {
      const agentList = readLaunchAgents(session, labels.enabledAgentsUpgrade).catch((failure) => {
        setHomeAgents(null)
        throw failure
      })
      const [agents, [project]] = await Promise.all([agentList, session.call('projects.recent', {})])
      setHomeAgents(agents)
      if (!agents.includes(choice.agent) || (!explicitAgent && agents[0] !== choice.agent)) {
        throw new Error(agents.length ? labels.enabledAgentsChanged : labels.noEnabledAgents)
      }
      const { id } = await session.createConversation({ ...choice, projectPaths: project ? [project] : [], deferStart: true })
      let initialError: string | undefined
      try {
        const sent = await session.send({ id, text, images })
        if (!sent && !session.getSnapshot().deliveries.has(id)) setDraft(id, () => newDraft)
      } catch (failure) {
        setDraft(id, () => newDraft)
        initialError = remoteError(failure)
      }
      setNewDraft((latest) => latest === newDraft ? emptyDraft : latest)
      if (atHome.current) setSelection((current) => current ?? { kind: 'conversation', id, initialError })
    } catch (failure) {
      setStartError(remoteError(failure))
    } finally {
      startingChatRef.current = false
      setStartingChat(false)
    }
  }

  return <section className="hrw" lang={locale} data-detail={selection !== null} data-layout={inboxLayout ? 'inbox' : undefined} data-mobile-home={!!home || undefined}>
    {home && !selection && !historyOpen ? home.renderHeader({
      tab, connected, status: connectionStatus,
      openHistory: () => { switchTab('chats'); setHistoryOpen(true) }
    }) : !chatToolbar && <header className="hrw-top">
      {indexBack && <button type="button" className={inboxLayout ? 'hrw-host-back hrw-chat-back' : 'hrw-host-back'} onClick={indexBack}
        aria-label={indexBackLabel} title={inboxLayout ? indexBackLabel : undefined}>
        {!inboxLayout && <><span aria-hidden="true">‹</span> {indexBackLabel}</>}
      </button>}
      {inboxLayout && !selection && !historyOpen && <img className="hrw-workspace-brand" src={inboxLayout.brandImage} width="26" height="26" alt="" />}
      <div className="hrw-device-heading">
        <h1 title={historyOpen && !selection ? labels.chats : computer}>{historyOpen && !selection ? labels.chats : computer}</h1>
        <span className="hrw-connection" data-online={connected} role="status"><i />{connectionStatus}</span>
      </div>
      {refresh && <button type="button" className="hrw-refresh" onClick={refresh} aria-label={labels.refresh} title={labels.refresh}>
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true"><path d="M20 9A8 8 0 1 0 20 15M20 4v5h-5" /></svg>
      </button>}
    </header>}
    {state.listError && connected && <div className="hrw-note hrw-error hrw-list-error" role="alert"><span>{state.listError}</span><button type="button" onClick={() => void session.refresh()}>{labels.retry}</button></div>}
    {showHome && home && inboxLayout ? <WorkspaceHome
      brandImage={inboxLayout.brandImage} title={home.brandTitle} slogan={home.slogan} labels={labels}
      session={session} connected={connected} enabled={canOperate} locale={locale} draft={newDraft} setDraft={setNewDraft}
      agents={homeAgents} onRetryAgents={() => setAgentLoadAttempt((attempt) => attempt + 1)}
      pickImage={pickImage} saveImage={saveImage} onSend={sendFromHome} sending={startingChat} sendError={startError}
    /> : <div className="hrw-panels">
      <aside className="hrw-index">
        {!home && <nav className="hrw-nav" aria-label={computer}>
          {(['chats', 'tasks', 'pending'] as const).map((entry) => <button type="button" key={entry} aria-current={tab === entry ? 'page' : undefined}
            onClick={() => switchTab(entry)}>{labels[entry]}{entry === 'pending' && pendingCount > 0 ? ` (${pendingCount})` : ''}</button>)}
        </nav>}
        <div className="hrw-filter">
          <input type="search" aria-label={labels.search} placeholder={labels.search} value={query} onChange={(event) => setQuery(event.currentTarget.value)} />
          {canOperate && tab !== 'pending' && <button type="button" className="hrw-plus" aria-label={tab === 'chats' ? labels.newChat : labels.newTask}
            title={tab === 'chats' ? labels.newChat : labels.newTask} onClick={() => setSelection({ kind: tab === 'chats' ? 'newChat' : 'newTask' })}>+</button>}
        </div>
        <div className="hrw-index-list">
          {tab === 'tasks' ? tasks.map((item) => <button type="button" className="hrw-row" key={item.id}
            aria-current={selection?.kind === 'task' && selection.id === item.id ? 'true' : undefined}
            onClick={() => setSelection({ kind: 'task', id: item.id })}>
            <strong>{item.title}</strong>
            <span className="hrw-row-meta">{inboxLayout ? item.repos[0] && folderName(item.repos[0].path) : <>
              <span className="hrw-status" data-status={item.status}>{labels[taskStatusLabel[item.status]]}</span>{item.repos[0] && ` · ${folderName(item.repos[0].path)}`}
            </>}</span>
            {inboxLayout && <span className="hrw-row-state hrw-status" data-status={item.status}>{labels[taskStatusLabel[item.status]]}</span>}
          </button>) : conversations.map((item) => {
            const request = item.chat?.request
            const working = conversationWorking(item)
            return <button type="button" className="hrw-row" key={item.id}
              aria-current={selection?.kind === 'conversation' && selection.id === item.id ? 'true' : undefined}
              onClick={() => openConversation(item.id, tab === 'pending' ? request?.requestId : undefined)}>
            <strong>{conversationTitle(item, locale)}</strong>
            <span className="hrw-row-meta">{tab === 'pending' && request ? inboxLayout ? request.title : `${labels[request.kind]} · ${request.title}` : chatMeta(item)}</span>
            {inboxLayout && (request || working) && <span className="hrw-row-state" data-status={request ? 'review' : 'running'}>
              {request ? labels[request.kind] : labels.working}
            </span>}
          </button>})}
          {!(tab === 'tasks' ? tasks.length : conversations.length) && <p className="hrw-empty">{state.loading ? labels.loading
            : tab === 'chats' ? labels.noChats : tab === 'tasks' ? labels.noTasks : labels.noRequests}</p>}
        </div>
      </aside>
      <div className="hrw-detail">
        {selection && !inboxLayout && <div className="hrw-detail-nav"><button type="button" onClick={back}><span aria-hidden="true">‹</span> {backLabel}</button></div>}
        {selection?.kind === 'conversation' ? conversation ? handoff && !inboxLayout ? handoff
          : <Chat key={conversation.id} session={session} state={state} mobile={!!home}
            conversation={conversation} requestId={selection.requestId} canOperate={canOperate} labels={labels} locale={locale}
            toolbar={chatToolbar}
            draft={drafts.get(conversation.id) ?? emptyDraft} setDraft={(change) => setDraft(conversation.id, change)} pickImage={pickImage} saveImage={saveImage}
            initialError={selection.initialError}
            onHandoff={() => setSelection({ ...selection, handoff: true, initialError: undefined })}
            openRelated={(id, requestId) => setSelection({ kind: 'conversation', id, requestId, fromTask: selection.fromTask,
              fromChat: id === selection.fromChat ? undefined : selection.id })} />
          : <p className="hrw-empty">{!connected ? labels.unavailableOffline : missingConversation === selection.id ? labels.gone : labels.loading}</p>
          : selection?.kind === 'task' ? task ? <TaskDetails key={task.id} session={session} task={task} tasks={state.tasks} online={connected}
            canOperate={canOperate} labels={labels} locale={locale} openChat={(id) => setSelection((current) => current?.kind === 'task' && current.id === task.id
              ? { kind: 'conversation', id, fromTask: task.id } : current)} saveImage={saveImage} />
            : <p className="hrw-empty">{!connected ? labels.unavailableOffline : state.loading ? labels.loading : labels.gone}</p>
            : selection ? <CreationForm key={selection.kind} session={session} enabled={canOperate} usage={state.usage} labels={labels} locale={locale}
              kind={selection.kind === 'newTask' ? 'task' : 'chat'} enabledAgentsOnly={!!home}
              onCreate={(id, unsent, initialError) => {
                if (unsent) setDraft(id, () => ({ text: unsent, images: [] }))
                setSelection((current) => current !== selection ? current : selection.kind === 'newTask'
                  ? { kind: 'task', id } : { kind: 'conversation', id, initialError })
              }} />
              : <p className="hrw-empty hrw-detail-empty">{labels.select}</p>}
        {inboxLayout && handoff && <BottomSheet label={labels.handoff} closeLabel={labels.close} onDismiss={back}>{handoff}</BottomSheet>}
      </div>
    </div>}
    {home && !selection && !historyOpen && home.renderNavigation({ tab, pendingCount, switchTab })}
  </section>
}
