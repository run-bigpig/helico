import { useId, useLayoutEffect, useRef, useState } from 'react'
import {
  agentDescriptor, agentModeText, chatItemKey, conversationWorking, formatTokens, IMAGE_MIME_TYPES, isPlanApproval, isPreviewTool,
  previewRequest, takeImageMarkers, toolImagePath,
  MAX_ATTACHMENT_BYTES, MAX_CHAT_IMAGES, type ChatItem, type ChatOption, type ChatPermissionMode, type Conversation,
  type RpcParams, type UiLocale
} from '@helico/protocol'
import { cameraIconPath, enterIconPath, plusIconPath, sendIconPath } from '../../../shared/composer-icons'
import { BottomSheet } from './bottom-sheet'
import { Attachment, isLocalImageReference, RichText, type SaveImage } from './content'
import { conversationTitle, folderName, type WorkspaceLabels } from './labels'
import { QuotaWarning } from './launch'
import { canHandOffConversation, pendingChatRequests, remoteError, type RemoteSession } from './session'

export function ComposerIcon({ path }: { path: string }) {
  return <svg viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <path d={path} />
  </svg>
}

type Snapshot = ReturnType<RemoteSession['getSnapshot']>
type RequestItem = Extract<ChatItem, { kind: 'approval' | 'question' }>
type ChatState = Extract<ChatItem, { kind: 'state' }>
type Response = Omit<RpcParams<'conversations.respond'>, 'id' | 'requestId'>
export type Draft = { text: string; images: { id: string }[] }
export const emptyDraft: Draft = { text: '', images: [] }

type ChatProps = {
  session: RemoteSession; state: Snapshot; conversation: Conversation; requestId?: string; canOperate: boolean;
  labels: WorkspaceLabels; locale: UiLocale; draft: Draft; setDraft: (change: (draft: Draft) => Draft) => void;
  pickImage?: () => Promise<File | null>; saveImage?: SaveImage; initialError?: string; onHandoff: () => void; mobile?: boolean;
  toolbar?: {
    backLabel: string; back: () => void; computer: string; connectionStatus: string; connected: boolean;
    onComputers?: () => void; onRefresh?: () => void
  }
  openRelated: (id: string, requestId?: string) => void
}

export function Chat({ session, state, conversation, requestId, canOperate, labels, locale, draft, setDraft, pickImage, saveImage, initialError, onHandoff, mobile, toolbar, openRelated }: ChatProps) {
  const id = conversation.id
  const page = state.chats.get(id)
  const items = page?.items ?? []
  const live = state.watchStatus === 'ready' && state.activeChat === id
  const latestStage = items.at(-1)?.stageId
  const current = items.findLast((item): item is ChatState => item.kind === 'state' && item.stageId === latestStage)
  const pending = pendingChatRequests(page, conversation)
  const pendingKeys = new Set(pending.map(chatItemKey))
  const selectedRequest = requestId ? items.findLast((item): item is RequestItem =>
    (item.kind === 'approval' || item.kind === 'question') && item.requestId === requestId) : undefined
  const draftEnabled = canOperate && live && !conversation.archivedAt && !conversation.parentConversationId &&
    !conversation.squadRunId && !conversation.preparing && (!conversation.taskId || !!conversation.sessionId)
  const respondEnabled = canOperate && live && !conversation.archivedAt
  const working = !!conversation.sessionId && conversationWorking(conversation) && !conversation.chat?.betweenTurns
  const agent = agentDescriptor(conversation.agent, locale).label
  const [error, setError] = useState<string | null>(initialError ?? null)
  const [busy, setBusy] = useState(false)
  const [actionsOpen, setActionsOpen] = useState(false)
  const runningAction = useRef(false)
  const delivery = state.deliveries.get(id)
  const transcript = useRef<HTMLDivElement>(null)
  const transcriptContent = useRef<HTMLDivElement>(null)
  const follow = useRef(true)
  const [atEnd, setAtEnd] = useState(true)
  const targetElement = useRef<HTMLDivElement>(null)
  const lastTarget = useRef<string | null>(null)
  const selectedKey = selectedRequest ? chatItemKey(selectedRequest) : undefined
  const selectTarget = `${id}/${requestId ?? ''}/${selectedKey ?? ''}`

  useLayoutEffect(() => {
    const anchor = targetElement.current
    if (requestId && selectedKey && anchor && lastTarget.current !== selectTarget) {
      lastTarget.current = selectTarget
      follow.current = false
      anchor.scrollIntoView({ block: 'nearest' })
      return
    }
    if (follow.current && transcript.current) transcript.current.scrollTop = transcript.current.scrollHeight
  }, [items, requestId, selectedKey, selectTarget])

  useLayoutEffect(() => {
    const view = transcript.current
    const content = transcriptContent.current
    if (!view || !content) return
    const observer = new ResizeObserver(() => {
      if (follow.current) view.scrollTop = view.scrollHeight
    })
    // The composer changes the viewport. Images can resize the messages inside it independently.
    observer.observe(view)
    observer.observe(content)
    return () => observer.disconnect()
  }, [])

  const action = async (work: () => Promise<unknown>) => {
    if (runningAction.current) return
    runningAction.current = true
    setBusy(true)
    setError(null)
    try { await work() } catch (failure) { setError(remoteError(failure)) } finally {
      runningAction.current = false
      setBusy(false)
    }
  }
  const send = (steer = false) => void action(async () => {
    if (!draftEnabled || delivery || conversation.starting || (!draft.text.trim() && !draft.images.length)) return
    const sent = await session.send({ id, text: draft.text.trim(), images: draft.images.map((image) => image.id), queue: working && !steer, ...(steer ? { steer: true } : {}) })
    if (sent || session.getSnapshot().deliveries.has(id)) setDraft((latest) => latest === draft ? emptyDraft : latest)
  })
  const addImage = (image: File) => {
    if (!IMAGE_MIME_TYPES.some((mime) => mime === image.type) || image.size > MAX_ATTACHMENT_BYTES || image.size < 1) throw new Error(labels.invalidImage)
    return session.uploadImage(image).then((uploaded) => setDraft((latest) => latest.images.some((item) => item.id === uploaded.id) || latest.images.length >= MAX_CHAT_IMAGES
      ? latest : { ...latest, images: [...latest.images, uploaded] }))
  }
  const respond = (item: RequestItem, response: Response) => action(() => session.respond(item, { id, requestId: item.requestId, ...response }))
  const pick = async () => {
    if (!pickImage) return
    const image = await pickImage()
    if (image) await addImage(image)
  }
  const loadOlder = async () => {
    const view = transcript.current
    const height = view?.scrollHeight ?? 0
    const top = view?.scrollTop ?? 0
    follow.current = false
    await session.loadOlder()
    window.requestAnimationFrame(() => {
      if (view) view.scrollTop = top + view.scrollHeight - height
    })
  }
  const jump = () => {
    follow.current = true
    if (transcript.current) transcript.current.scrollTop = transcript.current.scrollHeight
  }
  const option = (kind: ChatOption, value: string) => action(() => session.call('conversations.setOption', { id, option: kind, value }))
  const stopped = !conversation.sessionId
  const permissionMode = stopped ? conversation.chatOptions?.permissionMode ?? current?.permissionMode : current?.permissionMode
  const modelId = (stopped ? conversation.chatOptions?.model : current?.model) ?? current?.model
  const model = current?.models.find((entry) => entry.id === modelId)
  const effort = stopped && conversation.chatOptions ? conversation.chatOptions.effort : current?.effort
  const context = current?.context ?? conversation.context
  const contextText = context && (context.window ? `${Math.round(Math.min(1, context.used / context.window) * 100)}%` : formatTokens(context.used))
  const allowOptions = draftEnabled && !conversation.workspaceReadOnly && !!current &&
    (current.permissionModes.length > 0 || current.models.length > 0)
  const allowHandoff = draftEnabled && canHandOffConversation(conversation) && !delivery
  const canSend = !busy && !delivery && !conversation.starting && (!!draft.text.trim() || draft.images.length > 0)
  const cannotAttach = busy || !!delivery || draft.images.length >= MAX_CHAT_IMAGES
  const submitLabel = working ? labels.queue : labels.send
  const hasDraft = draft.text.trim() !== '' || draft.images.length > 0
  const standaloneStop = !!toolbar && working && !hasDraft
  const canResume = draftEnabled && stopped && !busy && !delivery && !conversation.starting
  const canSteer = working && conversation.chat?.turn === 'running' && !!current?.steerable && !pending.some((item) => item.kind === 'approval' || !item.async)
  const caller = conversation.parentConversationId ? state.conversations.get(conversation.parentConversationId) : undefined
  const delegates = [...state.conversations.values()].flatMap((item) => {
    const request = item.chat?.request
    return item.parentConversationId === id && item.sessionId && request ? [{ conversation: item, request }] : []
  })
  const suggestion = !stopped && !working && !draft.text && !draft.images.length && !delivery ? conversation.chat?.suggestion : null
  const title = conversationTitle(conversation, locale)
  const metadata = [toolbar?.computer, agent, ...conversation.projectPaths.slice(0, 1).map(folderName), contextText && `${labels.contextUse} ${contextText}`,
    conversation.archivedAt ? labels.archived : null].filter(Boolean).join(' · ')
  const pendingCards = pending.map((item) => {
    const key = chatItemKey(item)
    return <div key={key} ref={selectedKey === key ? targetElement : undefined}>
      <Request item={item} labels={labels} locale={locale} agent={conversation.agent} canRespond={respondEnabled} busy={busy} onSubmit={(response) => void respond(item, response)} />
    </div>
  })
  const runAction = (run: () => void) => {
    setActionsOpen(false)
    run()
  }
  const { onComputers, onRefresh } = toolbar ?? {}

  return <section className="hrw-thread" aria-label={title} data-compact={toolbar ? true : undefined}>
    <header className="hrw-detail-header hrw-chat-heading">
      {toolbar && <button type="button" className="hrw-chat-back" aria-label={toolbar.backLabel} title={toolbar.backLabel} onClick={toolbar.back} />}
      <div className="hrw-chat-identity">
        <h2 title={toolbar ? title : undefined}>{title}</h2>
        {toolbar ? <div className="hrw-chat-subtitle">
          <span className="hrw-chat-link-status" data-online={toolbar.connected} role="status" title={toolbar.connectionStatus}>
            <i aria-hidden="true" />
            <span className={canOperate ? 'hrw-sr-only' : undefined}>{toolbar.connectionStatus}</span>
          </span>
          <p title={metadata}>{metadata}</p>
        </div> : <p>{metadata}</p>}
      </div>
      {toolbar ? <button type="button" className="hrw-chat-more" onClick={() => setActionsOpen(true)}
        aria-label={labels.chatActions} aria-haspopup="dialog" title={labels.chatActions} />
        : allowHandoff && <button type="button" onClick={onHandoff} disabled={busy}>{labels.handoff}</button>}
    </header>
    {toolbar && actionsOpen && <BottomSheet label={labels.chatActions} closeLabel={labels.close} onDismiss={() => setActionsOpen(false)}>
      <div className="hrw-sheet-actions">
        {onComputers && <button type="button" onClick={() => runAction(onComputers)}>{labels.computerBack}</button>}
        {onRefresh && <button type="button" onClick={() => runAction(onRefresh)}>{labels.refresh}</button>}
        {allowHandoff && <button type="button" disabled={busy} onClick={() => runAction(onHandoff)}>{labels.handoff}</button>}
        {draftEnabled && stopped && <button type="button" disabled={!canResume}
          onClick={() => runAction(() => void action(() => session.resumeConversation(id)))}>{labels.continue}</button>}
      </div>
    </BottomSheet>}
    {requestId && live && !selectedRequest && <div className="hrw-note" role="status">
      {conversation.chat?.request?.requestId === requestId || (page?.truncated && conversation.chat?.request) ? labels.requestMissing : labels.updated}
    </div>}
    {state.chatError && <div className="hrw-note hrw-error" role="alert">
      <span>{state.chatError}</span><button type="button" onClick={() => session.watch(id, true)}>{labels.retry}</button>
    </div>}
    <div className="hrw-transcript" ref={transcript} onScroll={(event) => {
      const view = event.currentTarget
      const near = view.scrollHeight - view.scrollTop - view.clientHeight < 72
      follow.current = near
      setAtEnd(near)
    }}>
      <div className="hrw-transcript-content" ref={transcriptContent}>
        {page?.before && live && <button className="hrw-older" type="button" onClick={() => void loadOlder()} disabled={state.historyBusy}>{state.historyBusy ? labels.loading : labels.older}</button>}
        {page?.truncated && <p className="hrw-empty">{labels.truncated}</p>}
        {!items.length && <p className="hrw-empty">{state.watchStatus === 'loading' ? labels.loading : !state.online && !page ? labels.unavailableOffline : labels.noMessages}</p>}
        {items.map((item) => {
          const key = chatItemKey(item)
          if (item.kind === 'state' || pendingKeys.has(key)) return null
          if (item.kind === 'approval' || item.kind === 'question') return <div key={key} ref={selectedKey === key ? targetElement : undefined}>
            <Request item={item} labels={labels} locale={locale} agent={conversation.agent} canRespond={false} busy={busy} onSubmit={() => {}} />
          </div>
          return <Message key={key} item={item} conversationId={id} agent={live && item.stageId === latestStage ? agent : labels.assistant} labels={labels} session={session} online={state.online} saveImage={saveImage}
            retry={draftEnabled ? (itemId) => void action(() => session.call('conversations.retryTurn', { id, stageId: item.stageId, itemId })) : undefined} />
        })}
        {working && !pending.length && <p className="hrw-working" role="status"><i />{conversation.chat?.doing?.title || current?.activity || labels.working}</p>}
        {!toolbar && pendingCards}
        {current?.queue.map((entry) => <div className="hrw-note" key={entry.ref}>
          <div><strong>{entry.held ? labels.held : labels.queued}</strong><p>{entry.text}</p></div>
          {draftEnabled && !stopped && <div className="hrw-actions">
            <button type="button" disabled={busy} onClick={() => void action(() => session.call('conversations.cancelQueued', { id, ref: entry.ref }))}>{labels.drop}</button>
            {entry.held && <button type="button" disabled={busy} onClick={() => void action(() => session.call('conversations.sendQueued', { id, ref: entry.ref }))}>{labels.release}</button>}
            {canSteer && <button type="button" disabled={busy} onClick={() => void action(() => session.call('conversations.sendQueued', { id, ref: entry.ref, now: true }))}>{labels.steer}</button>}
          </div>}
        </div>)}
      </div>
    </div>
    {!atEnd && <button className="hrw-latest" type="button" onClick={jump}>{labels.latest} ↓</button>}
    {(caller || delegates.length > 0) && <div className="hrw-related hrw-actions">
      {caller && <button type="button" onClick={() => openRelated(caller.id)}>{labels.caller} · {conversationTitle(caller, locale)}</button>}
      {delegates.map(({ conversation, request }) => <button type="button" key={conversation.id} onClick={() => openRelated(conversation.id, request.requestId)}>
        {labels[request.kind]} · {conversationTitle(conversation, locale)}
      </button>)}
    </div>}
    {error && <div className="hrw-note hrw-error" role="alert">{error}</div>}
    {delivery && delivery.status !== 'sending' && <div className="hrw-note" role="status">
      <span>{labels.messageUnknown}</span>
      {draftEnabled && <div className="hrw-actions">
        <button type="button" disabled={busy} onClick={() => session.watch(id, true)}>{labels.checkMessage}</button>
        {delivery.status === 'retryable' && <button type="button" disabled={busy} onClick={() => void action(() => session.retrySend(id))}>{labels.retryMessage}</button>}
        {!draft.text && !draft.images.length && <button type="button" disabled={busy} onClick={() => {
          const images = delivery.input.images?.map((imageId) => ({ id: imageId })) ?? []
          setDraft(() => ({ text: delivery.input.text, images }))
          session.dismissDelivery(id)
        }}>{labels.restoreDraft}</button>}
      </div>}
    </div>}
    {toolbar && pending.length > 0 && <section className="hrw-pending-dock" aria-label={labels.pending}>{pendingCards}</section>}
    {draftEnabled ? <form className="hrw-composer" onSubmit={(event) => { event.preventDefault(); send() }}>
      {!conversation.modelProvider && <QuotaWarning usage={state.usage} agent={conversation.agent}
        model={model ?? (modelId ? { id: modelId, label: modelId, description: null } : undefined)} account={conversation.chatOptions?.account} labels={labels} locale={locale} />}
      <div className="hrw-compose-card" data-compact-idle={!mobile && toolbar && !draft.text && !draft.images.length && !suggestion ? true : undefined}>
        {draft.images.length > 0 && <div className="hrw-images">
          {draft.images.map((image) => <div key={image.id}>
            <Attachment session={session} id={image.id} online={state.online} labels={labels} saveImage={saveImage} />
            <button type="button" disabled={busy || !!delivery} onClick={() => setDraft((latest) => ({ ...latest, images: latest.images.filter((entry) => entry.id !== image.id) }))}>{labels.removeImage}</button>
          </div>)}
        </div>}
        {suggestion && <button type="button" className="hrw-suggestion" disabled={busy} onClick={() => {
          setDraft((latest) => ({ ...latest, text: suggestion.slice(0, 100000) }))
        }}>{suggestion}</button>}
        <textarea rows={mobile ? 3 : 2} aria-label={labels.typeMessage} placeholder={labels.typeMessage} maxLength={100000} value={draft.text} disabled={busy || !!delivery}
          onChange={(event) => { const text = event.currentTarget.value; setDraft((latest) => ({ ...latest, text })) }} />
        <div className="hrw-compose-actions">
          {pickImage ? <button type="button" className="hrw-compose-attach" aria-label={labels.addImage} title={labels.addImage}
              onClick={() => void action(pick)} disabled={cannotAttach}><ComposerIcon path={mobile ? cameraIconPath : plusIconPath} /></button>
            : <label className="hrw-compose-attach" title={labels.addImage}><ComposerIcon path={plusIconPath} /><input type="file" accept={IMAGE_MIME_TYPES.join(',')} aria-label={labels.addImage}
              disabled={cannotAttach} onChange={(event) => {
                const image = event.currentTarget.files?.[0]
                event.currentTarget.value = ''
                if (image) void action(() => addImage(image))
              }} /></label>}
          {allowOptions && current && <details className="hrw-options">
            <summary><span>{[model?.label ?? modelId, permissionMode && (agentModeText(conversation.agent, permissionMode, locale)?.label ?? permissionMode)].filter(Boolean).join(' · ') || labels.options}</span></summary>
            <div>
              {current.permissionModes.length > 0 && <label>{labels.askMode}<select disabled={busy || working || conversation.starting} value={permissionMode ?? ''} onChange={(event) => void option('permissionMode', event.currentTarget.value)}>
                <option value="" disabled>—</option>{current.permissionModes.map((mode) => <option key={mode} value={mode}>{agentModeText(conversation.agent, mode, locale)?.label ?? mode}</option>)}
              </select></label>}
              {current.models.length > 0 && <label>{labels.model}<select disabled={busy || working || conversation.starting} value={modelId ?? ''} onChange={(event) => void option('model', event.currentTarget.value)}>
                <option value="" disabled>—</option>{current.models.map((entry) => <option key={entry.id} value={entry.id}>{entry.label}</option>)}
              </select></label>}
              {!!model?.efforts.length && <label>{labels.effort}<select disabled={busy || working || conversation.starting} value={effort ?? ''} onChange={(event) => void option('effort', event.currentTarget.value)}>
                <option value="" disabled>—</option>{model.efforts.map((effort) => <option key={effort} value={effort}>{effort}</option>)}
              </select></label>}
            </div>
          </details>}
          {working && !stopped && <button className={standaloneStop ? 'hrw-compose-stop' : 'hrw-compose-aux'} type="button"
            aria-label={labels.interrupt} title={labels.interrupt} disabled={busy} onClick={() => void action(() => session.call('conversations.interrupt', { id }))}>
            {standaloneStop ? <span aria-hidden="true" /> : labels.interrupt}
          </button>}
          {!toolbar && stopped && <button className="hrw-compose-aux" type="button" disabled={!canResume} onClick={() => void action(() => session.resumeConversation(id))}>{labels.continue}</button>}
          {canSteer && !standaloneStop && <button className="hrw-compose-aux" type="button" disabled={!canSend} onClick={() => send(true)}>{labels.steer}</button>}
          {!standaloneStop && <button type="submit" className="hrw-primary hrw-compose-send" aria-label={submitLabel} title={submitLabel} disabled={!canSend}>
            {working ? submitLabel : <ComposerIcon path={mobile ? sendIconPath : enterIconPath} />}
          </button>}
        </div>
      </div>
    </form> : state.online && live && (!toolbar || canOperate) && <p className="hrw-readonly">{canOperate ? labels.chatReadOnly : labels.view}</p>}
  </section>
}

function Message({ item, conversationId, agent, labels, session, online, saveImage, retry }: {
  item: ChatItem; conversationId: string; agent: string; labels: WorkspaceLabels; session: RemoteSession; online: boolean; saveImage?: SaveImage;
  retry?: (itemId: string) => void
}) {
  const renderImage = (path: string, name?: string) => <Attachment key={path} session={session}
    reference={{ id: conversationId, stageId: item.stageId, itemId: item.id, path }} name={name} online={online} labels={labels} saveImage={saveImage} />
  switch (item.kind) {
    case 'user':
    case 'assistant':
      return <article className={`hrw-message hrw-${item.kind}`}>
        <h3>{item.kind === 'user' ? labels.you : agent}</h3>
        {item.kind === 'user' ? <>
          {item.text && <p className="hrw-plain">{item.text}</p>}
          {item.images.length > 0 && <div className="hrw-images">{item.images.map((image) =>
            <Attachment key={image.id} session={session} id={image.id} online={online} labels={labels} saveImage={saveImage} />
          )}</div>}
        </> : <RichText text={item.text} streaming={item.streaming} renderImage={renderImage} previewLabels={labels} />}
      </article>
    case 'reasoning':
      return <details className="hrw-event"><summary>{labels.reasoning}</summary><RichText text={item.text} /></details>
    case 'tool': {
      const preview = item.status === 'done' && isPreviewTool(item.name)
      const output = preview && item.output ? takeImageMarkers(item.output) : null
      const storedImages = [...new Map([...(item.images ?? []), ...(output?.images ?? [])].map((image) => [image.id, image])).values()]
      const file = item.status === 'done' ? toolImagePath(item) : null
      const files = preview ? previewRequest(item.input, item.title).files.filter(({ path }) => isLocalImageReference(path)) : []
      const text = output?.text ?? item.output
      return <div>
        <details className="hrw-event"><summary>{item.display?.name || item.name}{item.title ? ` · ${item.title}` : ''} <small>{item.status === 'running' ? labels.toolRunning : item.status === 'done' ? labels.toolDone : labels[item.status]}</small></summary>
          {item.description && <p>{item.description}</p>}
          {item.input && <><strong>{labels.input}</strong><pre>{item.input}</pre></>}
          {text && <><strong>{labels.output}</strong><pre>{text}</pre></>}
          {item.diffs.map((diff, index) => <pre key={index}>{diff.path}{'\n'}{diff.patch}</pre>)}
        </details>
        {storedImages.length > 0 ? <div className="hrw-images">{storedImages.map((image) =>
          <Attachment key={image.id} session={session} id={image.id} online={online} labels={labels} saveImage={saveImage} />
        )}</div> : files.length > 0 ? <div className="hrw-images">{files.map(({ path, title }, index) =>
          <div key={index}>{renderImage(path, title ?? undefined)}</div>
        )}</div> : file && <div className="hrw-images">{renderImage(file)}</div>}
      </div>
    }
    case 'notice':
      return <div className={`hrw-note${item.level === 'error' ? ' hrw-error' : ''}`}><p>{item.text}</p>
        {item.action && retry && <button type="button" onClick={() => retry(item.action!.userItemId)}>{labels.retryTurn}</button>}
      </div>
    case 'usageLimit':
      return <div className="hrw-note"><p>{item.message || labels.usageLimit}</p>{item.error && <p>{item.error}</p>}</div>
    case 'turn':
      return item.state === 'completed' ? null : <p className="hrw-note">{item.error || labels[item.state]}</p>
    case 'todos':
      return <ul className="hrw-todos">{item.todos.map((todo, index) => <li key={index}>{todo.content} <small>{labels[todo.status === 'pending' ? 'pendingTask' : todo.status]}</small></li>)}</ul>
    default:
      return null
  }
}

function Request({ item, labels, locale, agent, canRespond, busy, onSubmit }: {
  item: RequestItem; labels: WorkspaceLabels; locale: UiLocale; agent: Conversation['agent']; canRespond: boolean;
  busy: boolean; onSubmit: (response: Response) => void
}) {
  const formId = useId()
  const [selected, setSelected] = useState<ReadonlyMap<string, string[]>>(new Map())
  const answersFor = (id: string) => item.kind === 'question' && item.answers && Object.hasOwn(item.answers, id)
    ? item.answers[id] ?? [] : selected.get(id) ?? []
  const runModes = item.kind === 'approval' ? item.runModes ?? [] : []
  const [mode, setMode] = useState<ChatPermissionMode | undefined>(runModes[0])
  const currentMode = mode && runModes.includes(mode) ? mode : runModes[0]
  const status = item.kind === 'approval' ? labels.approval : labels.question
  const editable = canRespond && item.resolution === null
  const choices = item.kind === 'approval' ? item.choices?.length ? item.choices
    : item.decisions.map((decision) => ({ id: undefined, label: labels[decision], decision })) : []
  return <article className="hrw-request" data-resolved={item.resolution !== null} tabIndex={-1}>
    <h3>{item.resolution ? labels[item.resolution] : status}</h3>
    {item.kind === 'approval' ? <>
      <p className="hrw-plain">{item.title}</p>
      {item.detail && item.detail !== item.title && <RichText text={item.detail} />}
      {item.reason && <p className="hrw-muted">{item.reason}</p>}
      {editable && <>
        {runModes.length > 0 && <label>{labels.askMode}<select value={currentMode} disabled={busy} onChange={(event) => setMode(runModes.find((entry) => entry === event.currentTarget.value))}>
          {runModes.map((entry) => <option key={entry} value={entry}>{agentModeText(agent, entry, locale)?.label ?? entry}</option>)}
        </select></label>}
        <div className="hrw-actions">{choices.map((choice) => <button key={choice.id || choice.decision} type="button" disabled={busy}
          className={choice.decision === 'allow' ? 'hrw-primary' : undefined} onClick={() => onSubmit({ decision: choice.decision, choice: choice.id,
            mode: choice.decision !== 'deny' && isPlanApproval(item) ? currentMode : undefined })}>{choice.label || labels[choice.decision]}</button>)}</div>
      </>}
    </> : <>
      {item.questions.map((question, index) => <fieldset key={question.id} disabled={!editable || busy}>
        <legend>{question.question || question.header}</legend>
        {question.options.length > 0 ? question.options.map((option, optionIndex) => {
          const value = option.id || option.label
          const values = answersFor(question.id)
          return <label className="hrw-question-option" key={`${optionIndex}/${value}`}>
            <input type={question.multiSelect ? 'checkbox' : 'radio'} name={`${formId}/${index}`} checked={values.includes(value) || !editable && values.includes(option.label)}
              onChange={(event) => {
                const checked = event.currentTarget.checked
                setSelected((current) => {
                  const previous = current.get(question.id) ?? []
                  const next = question.multiSelect ? checked ? [...previous, value] : previous.filter((entry) => entry !== value) : [value]
                  return new Map(current).set(question.id, next)
                })
              }} />
            <span>{option.label}{option.description && <small>{option.description}</small>}</span>
          </label>
        }) : <textarea aria-label={question.question || question.header} maxLength={2000} value={answersFor(question.id)[0] ?? ''}
          onChange={(event) => { const value = event.currentTarget.value; setSelected((current) => new Map(current).set(question.id, [value])) }} />}
      </fieldset>)}
      {editable && <button type="button" className="hrw-primary" disabled={busy || !item.questions.length || item.questions.some((question) => !selected.get(question.id)?.some((answer) => answer.trim()))}
        onClick={() => onSubmit({ decision: 'allow', answers: Object.fromEntries(selected) })}>{labels.answer}</button>}
    </>}
  </article>
}
