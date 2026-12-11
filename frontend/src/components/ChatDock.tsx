import { useGitChanges } from '../git-changes'
import { t, tr } from '../i18n'
import { useContext, useMemo, useState, type ReactNode } from 'react'
import { focusPaneInput, selectConversation, setSchedulesOpen, useCore } from '../core-store'
import { composerDraft } from '../composer-drafts'
import { useShortcutLabel } from '../keyboard-shortcuts'
import { approvesPlan, cancelSchedule, openRunsForConversation, runAction, scheduleState } from '../schedules'
import { helperAllowsMode, isHelper, isPlanApproval, type ChatItem, type Conversation, type ScheduledRun } from '@helico/protocol'
import { itemKey } from '../chat-state'
import { toolLabel } from '../chat-tools'
import { useChatSurface } from './chat-surface'
import { ArchivedBar } from './ArchivedBar'
import { ChatComposer } from './ChatComposer'
import { archiveConversation } from './ConversationActions'
import { ChatMessageList, type SentMessage } from './ChatMessageList'
import { ChatPinnedCommands } from './ChatPinnedCommands'
import { ChatPlanCard } from './ChatPlan'
import { ChatProjects } from './ChatProjects'
import { ChatApprovalCard, ChatQuestionCard, type RequestItem } from './ChatRequestCards'
import { ChatPaths } from './ChatToolCard'
import { ChatTodosChip } from './ChatTodos'
import { useConversationPane, type ConversationPane } from './conversation-pane'
import { ArrowUpIcon, ClockIcon, CloseIcon } from './icons'
import { changeLineTotals } from './Inspector'
import { SourceUpdatesButton } from './SourceUpdatesPanel'

type ToolItem = Extract<ChatItem, { kind: 'tool' }>
type StateItem = Extract<ChatItem, { kind: 'state' }>

// What the project holds uncommitted, read again whenever a call finishes; a click opens the
// inspector with the files.
function ChangesChip({ conversation, finishedCalls }: { conversation: Conversation; finishedCalls: number }) {
  const surface = useChatSurface()
  const changes = useGitChanges(surface.changes?.kind ?? 'conversation', surface.changes?.id ?? null, conversation.updatedAt, { activity: finishedCalls })
  const { count, hasCounts, totals } = useMemo(() => {
    const files = changes?.flatMap((repo) => repo.files) ?? []
    // New and binary files have no line counts; a row of only those would read +0 −0.
    const counted = files.filter((file) => file.additions !== null && file.deletions !== null)
    return { count: files.length, hasCounts: counted.length > 0, totals: changeLineTotals(counted) }
  }, [changes])
  if (!count) return null
  return (
    <button
      type="button"
      className="chat-changes"
      data-tooltip={surface.changesHint}
      onClick={surface.showChanges}
    >
      <span>{tr('ChatDock.filesChanged', { value1: count })}</span>
      {hasCounts && (
        <span className="chat-diff-count mono">
          <span className="chat-diff-added">+{totals.added}</span>
          <span className="chat-diff-removed">−{totals.removed}</span>
        </span>
      )}
    </button>
  )
}

// What a waiting request is called on its tab: the call it asks about, or what it asks.
function RequestTabLabel({ item }: { item: RequestItem }) {
  const shorten = useContext(ChatPaths)
  if (item.kind === 'question') return <>{tr('ChatDock.question', { value1: item.questions[0]?.header ? ` · ${item.questions[0].header}` : '' })}</>
  if (isPlanApproval(item)) return <>{t('chatTools.plan')}</>
  return <>{toolLabel(item.tool)} <span className="mono">{shorten(item.title)}</span></>
}

// The requests waiting on the user, in the composer's place: one at a time, behind a tab each when
// there are several, so the newest cannot push the rest out of reach.
export function PendingRequests({ conversation, pending, tools, modes, escapeToSkip = true }: { conversation: Conversation; pending: readonly RequestItem[]; tools: ReadonlyMap<string, ToolItem>; modes: readonly string[]; escapeToSkip?: boolean }) {
  const [activeKey, setActiveKey] = useState<string | null>(null)
  const shown = pending.find((item) => itemKey(item) === activeKey) ?? pending[0]
  if (!shown) return null
  const at = pending.indexOf(shown)
  return (
    <div className="chat-intervention" data-pending-hotkey-scope>
      {pending.length > 1 && (
        <div className="chat-intervention-tabs" role="tablist" aria-label={t('ChatDock.requestsAwaitingYourResponse')}>
          {pending.map((item) => (
            <button
              key={itemKey(item)}
              type="button"
              role="tab"
              aria-selected={item === shown}
              className="chat-intervention-tab"
              onClick={() => setActiveKey(itemKey(item))}
            >
              <RequestTabLabel item={item} />
            </button>
          ))}
          <span className="chat-intervention-count">{at + 1} / {pending.length}</span>
        </div>
      )}
      {shown.kind === 'question'
        ? <ChatQuestionCard key={itemKey(shown)} conversationId={conversation.id} item={shown} escapeToSkip={escapeToSkip} />
        : isPlanApproval(shown)
          ? <ChatPlanCard key={itemKey(shown)} conversationId={conversation.id} item={shown} modes={modes} />
          : <ChatApprovalCard singleApproval={Boolean(conversation.helperOf)} key={itemKey(shown)} conversationId={conversation.id} item={shown} tool={shown.toolItemId ? tools.get(shown.toolItemId) : undefined} />}
    </div>
  )
}

// What is scheduled to go on in this chat later, above the composer, each to manage or cancel. A
// run that is to approve the waiting plan stands in for the plan card, so it offers the way back.
function ChatSchedules({ runs, planWaiting }: { runs: readonly ScheduledRun[]; planWaiting: boolean }) {
  if (runs.length === 0) return null
  const now = Date.now()
  return (
    <>
      {runs.map((run) => (
        <div key={run.id} className="chat-queue chat-queue-one chat-queued chat-scheduled">
          <span className="chat-queue-label">{tr('ChatDock.scheduled', { value1: scheduleState(run, now) })}</span>
          <span className="chat-queued-text" title={runAction(run)}>{runAction(run)}</span>
          <span className="chat-queued-actions">
            {planWaiting && approvesPlan(run) && (
              <button type="button" className="link-button" title={t('ChatDock.handlePlanNowHint')} onClick={() => void cancelSchedule(run.id)}>{t('ChatDock.handlePlanNow')}</button>
            )}
            <button type="button" className="chat-queued-action" aria-label={t('ChatDock.manageSchedule')} data-tooltip={t('ChatDock.manageSchedule')} data-tooltip-side="top-end" onClick={() => setSchedulesOpen(true)}><ClockIcon /></button>
            <button type="button" className="chat-queued-action" aria-label={t('ChatDock.cancelSchedule')} data-tooltip={t('ChatDock.cancelSchedule')} data-tooltip-side="top-end" onClick={() => void cancelSchedule(run.id)}><CloseIcon /></button>
          </span>
        </div>
      ))}
    </>
  )
}

// The other column's composer, folded to a line: what was being written there, if anything, and the
// keys that bring it to the front.
function PaneReply({ conversationId, pane }: { conversationId: string; pane: ConversationPane }) {
  const shortcut = useShortcutLabel(pane.index === 0 ? 'focus-left' : 'focus-right')
  const draft = composerDraft(conversationId).text.trim().split('\n')[0] ?? ''
  return (
    <button type="button" className="chat-pane-reply" onClick={() => { pane.focus(); focusPaneInput(pane.index) }}>
      <span className="chat-pane-reply-text" data-draft={draft ? true : undefined}>{draft ? t('ChatDock.draft', { draft: draft }) : t('ChatDock.replyInThisPane')}</span>
      {shortcut && <kbd>{shortcut}</kbd>}
    </button>
  )
}

// Everything that waits on the user sits here, above the composer, so it cannot scroll out of view.
export function ChatDock({ conversation, state, stageAccount, pending, tools, finishedCalls, onPrevious, sent, onJump, compact = false, waiting: others = null }: {
  compact?: boolean
  // What agents working for this chat wait on, answered here (AgentRequests).
  waiting?: ReactNode
  conversation: Conversation
  // The running stage's state; null for an older core or before the stage reports one.
  state: StateItem | null
  stageAccount?: string | null
  pending: readonly RequestItem[]
  tools: ReadonlyMap<string, ToolItem>
  finishedCalls: number
  onPrevious: () => void
  sent: readonly SentMessage[]
  onJump: (key: string) => void
}) {
  const surface = useChatSurface()
  const inspectable = surface.changes !== null
  const runs = openRunsForConversation(useCore((s) => s.schedules), conversation.id)
  const running = conversation.sessionId !== null
  const waiting = running && pending.length > 0
  const planWaiting = pending.some(isPlanApproval)
  // A plan whose approval is scheduled waits on that, not on the user: its card steps aside.
  const answerable = runs.some(approvesPlan) ? pending.filter((item) => !isPlanApproval(item)) : pending
  const archived = conversation.archivedAt != null
  // The column not in front keeps its composer, draft and all, behind a one-line way back to it.
  const pane = useConversationPane()
  const resting = pane !== null && !pane.active
  const composerHidden = waiting || archived || resting || Boolean(conversation.parentConversationId)
  return (
    <div className="chat-dock">
      {!compact && <div className="chat-dock-header">
        {(surface.inspector === 'task' || composerHidden) && <ChatProjects conversation={conversation} />}
        {running && state && <ChatTodosChip todos={state.todos} />}
        {inspectable && <ChangesChip conversation={conversation} finishedCalls={finishedCalls} />}
        <ChatPinnedCommands conversation={conversation} shown={!waiting && !archived && !resting && !conversation.parentConversationId} />
        {surface.sourceUpdates && <SourceUpdatesButton target={surface.sourceUpdates} />}
        <ChatMessageList messages={sent} onJump={onJump} />
        <button type="button" className="tool-button" aria-label={t('ChatDock.previousMessage')} data-tooltip={t('ChatDock.previousMessage')} onClick={onPrevious}>
          <ArrowUpIcon />
        </button>
      </div>}
      <ChatSchedules runs={runs} planWaiting={planWaiting} />
      {!archived && others}
      {waiting && answerable.length > 0 && <PendingRequests conversation={conversation} pending={answerable} tools={tools} modes={(state?.permissionModes ?? []).filter((mode) => !isHelper(conversation) || helperAllowsMode(mode))} />}
      {archived && <ArchivedBar what={t('BrowserPanel.conversation')} onRestore={() => archiveConversation(conversation.id, false)} />}
      {/* The composer stays mounted while a request or the archive takes its place, so a draft is not lost. */}
      <div className="chat-dock-composer" hidden={composerHidden}>
        <ChatComposer compact={compact} conversation={conversation} state={state} stageAccount={stageAccount} />
      </div>
      {conversation.parentConversationId && !waiting && <p className="muted"><button type="button" className="link-button" onClick={() => selectConversation(conversation.parentConversationId ?? null)}>{t('AgentProfiles.parent')}</button></p>}
      {resting && !waiting && !archived && <PaneReply conversationId={conversation.id} pane={pane} />}
    </div>
  )
}
