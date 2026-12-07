import { localized, t, tr } from '../i18n'
import { useEffect, useId, useLayoutEffect, useState, type KeyboardEvent, type ReactNode } from 'react'
import { checkSwitchBranch, RpcError, type Conversation, type GitTarget, type ProjectBranches, type ProjectHead, type RpcConnection } from '@helico/protocol'
import { DECLINED, perform, useCore, withProjectTrust } from '../core-store'
import { reasonText } from '../labels'
import { shortRef } from '../task-starts'
import { BranchStatusDetails } from './BranchStatus'
import { folderName, heldBranchText, HeldBranchNote, holderLabel } from './BranchHolder'
import { CommitMessageButton } from './CommitMessageButton'
import { BranchIcon, CheckIcon, CloseIcon, CommitIcon, PlusIcon, PushIcon } from './icons'
import { isShortcut, useShortcutLabel } from '../keyboard-shortcuts'
import { focusModalError, useModalDialog } from '../use-modal-dialog'
import { useOccludesBrowser } from '../browser-occlusion'
import { commitSubject, commitWithWrittenMessage, useCanWriteCommitMessage, useWritingCommit } from '../written-commits'

// A conversation works in the user's own checkout: switching changes it for everything in the folder.
function useBranchOptions(id: string, version: number): readonly ProjectBranches[] {
  const rpc = useCore((s) => s.rpc)
  const gitRevision = useCore((s) => s.gitRevision)
  const [options, setOptions] = useState<readonly ProjectBranches[]>([])
  useEffect(() => {
    if (!rpc?.features.includes('conversation-branches')) return
    let live = true
    void rpc.call('conversations.branchOptions', { id }).then((found) => {
      if (live) setOptions(found)
    }, () => {})
    return () => {
      live = false
    }
  }, [rpc, id, version, gitRevision])
  return options
}

// The local branch a switch to `ref` leaves checked out: a remote one goes by its own name.
function localName(ref: string): string {
  return ref.startsWith('refs/remotes/') ? shortRef(ref).split('/').slice(1).join('/') : shortRef(ref)
}

// The agent hears of the switch with the next message.
function switchedNote(branch: string): string {
  return t('ConversationBranches.switchedToAgentWillBeNotifiedWithYour', { branch: branch })
}

// A branch another folder holds is still listed and can be picked, to say whose it is and what
// frees it, rather than sitting there greyed with its reason only on hover.
function SwitchList({ option, onPick, onLeave }: { option: ProjectBranches; onPick: (ref: string) => void; onLeave: () => void }) {
  const [query, setQuery] = useState('')
  const [held, setHeld] = useState<string | null>(null)
  const needle = query.trim().toLowerCase()
  const refs = needle ? option.refs.filter((ref) => shortRef(ref).toLowerCase().includes(needle)) : option.refs
  const current = option.branch ? `refs/heads/${option.branch}` : null
  const pickable = (ref: string) => ref !== current && !option.elsewhere[ref]
  const onKey = (event: KeyboardEvent) => {
    const first = refs.find(pickable)
    if (event.key === 'Enter' && first) {
      event.preventDefault()
      onPick(first)
    }
  }
  if (option.changes > 0) return <p className="branch-action-note" data-warn>{tr('ConversationBranches.thereAreUncommittedChangesCommitOrStashThem', { value1: option.changes })}</p>
  return (
    <div className="branch-action">
      {option.sharedWith.length > 0 && (
        <p className="branch-action-note" data-warn>{tr('ConversationBranches.alsoUseThisDirectoryAndWillSeeDifferent', { value1: option.sharedWith.map((title) => t('ConversationBranches.conversation', { title: title })).join('、') })}</p>
      )}
      <input className="input menu-search" value={query} onChange={(event) => setQuery(event.target.value)} onKeyDown={onKey} placeholder={t('ConversationBranches.searchBranchesEnterToSwitchToTheFirst')} aria-label={t('ConversationBranches.searchBranches')} />
      <ul className="menu-list branch-action-list">
        {refs.map((ref) => {
          const holder = option.elsewhere[ref]
          return (
            <li key={ref} className="menu-row">
              <button type="button" className="menu-item" disabled={ref === current} data-held={holder ? true : undefined} aria-expanded={holder ? held === ref : undefined}
                title={holder ? heldBranchText(shortRef(ref), holder, option.holders?.[ref]) : undefined} onClick={() => (holder ? setHeld(held === ref ? null : ref) : onPick(ref))}>
                <span className="menu-item-title mono">{shortRef(ref)}</span>
                {holder && <span className="menu-item-path branch-holder">{holderLabel(holder, option.holders?.[ref])}</span>}
                {ref === current && <span className="menu-check"><CheckIcon /></span>}
              </button>
            </li>
          )
        })}
      </ul>
      {refs.length === 0 && <p className="branch-action-note">{t('ConversationBranches.noMatchingBranches')}</p>}
      {held && option.elsewhere[held] && <HeldBranchNote branch={shortRef(held)} folder={option.elsewhere[held]} holder={option.holders?.[held]} onLeave={onLeave} onFreed={() => onPick(held)} />}
    </div>
  )
}

function CreateForm({ busy, feedback, onCreate, onClose }: { busy: boolean; feedback: ReactNode; onCreate: (name: string) => void; onClose: () => void }) {
  const [name, setName] = useState('')
  const submit = () => {
    if (!busy && name.trim()) onCreate(name.trim())
  }
  return (
    <>
      <div className="modal-scroll">
        <input
          className="input"
          value={name}
          disabled={busy}
          onChange={(event) => setName(event.target.value)}
          onKeyDown={(event) => {
            if (event.key === 'Enter' && !event.repeat && !event.nativeEvent.isComposing) submit()
          }}
          placeholder={t('ConversationBranches.newBranchNameEGFixLogin')}
          aria-label={t('ConversationBranches.newBranchName')}
        />
        <p className="branch-action-note">{t('ConversationBranches.branchFromTheCurrentCommitCarryingUncommittedChanges')}</p>
        {feedback}
      </div>
      <footer className="modal-footer branch-dialog-footer">
        <button type="button" className="button ghost" disabled={busy} onClick={onClose}>{t('ChatCommandSettings.cancel')}</button>
        <button type="button" className="button primary" disabled={busy || !name.trim()} aria-busy={busy || undefined} onClick={submit}>{t('ConversationBranches.createAndSwitch')}</button>
      </footer>
    </>
  )
}

// The message gets room for a subject and a body. With the steps on their own, it can be kept
// local; ⌘Enter commits and pushes, as the main button does. Left empty, the agent writes it.
function CommitForm({ target, steps, busy, feedback, committed, onCommit, onRetryPush, onClose }: {
  target: GitTarget; steps: boolean; busy: boolean; feedback: ReactNode; committed: boolean
  onCommit: (message: string, push: boolean) => void; onRetryPush: () => void; onClose: () => void
}) {
  const submitKey = useShortcutLabel('submit-form')
  const [message, setMessage] = useState('')
  const writable = useCanWriteCommitMessage(target)
  const ready = !busy && !committed && (Boolean(message.trim()) || writable)
  const submit = (push: boolean) => {
    if (ready) onCommit(message.trim(), push)
  }
  return (
    <>
      <div className="modal-scroll">
        <textarea
          className="input branch-commit-message"
          rows={6}
          value={message}
          maxLength={10_000}
          disabled={busy || committed}
          onChange={(event) => setMessage(event.target.value)}
          onKeyDown={(event) => {
            if (!event.repeat && !event.nativeEvent.isComposing && isShortcut('submit-form', event.nativeEvent)) {
              event.preventDefault()
              submit(true)
            }
          }}
          placeholder={writable ? t('ConversationBranches.commitMessageTitleOnTheFirstLineBlank') : t('ConversationBranches.commitMessageTitleOnTheFirstLineBlank_595')}
          aria-label={t('ConversationBranches.commitMessage')}
        />
        {!committed && <CommitMessageButton target={target} disabled={busy} onMessage={setMessage} />}
        {!committed && <p className="branch-action-note">{tr('ConversationBranches.commitAllChangesInThisRepositoryWithoutAn', { value1: steps ? t('ConversationBranches.commitPushAlsoPushesTheCurrentBranch') : t('ConversationBranches.thenPushTheCurrentBranch') })}</p>}
        {feedback}
      </div>
      <footer className="modal-footer branch-dialog-footer">
        <button type="button" className="button ghost" disabled={busy} onClick={onClose}>{t(committed ? 'BackdropPicker.close' : 'ChatCommandSettings.cancel')}</button>
        {committed ? steps && <button type="button" className="button primary" disabled={busy} aria-busy={busy || undefined} onClick={onRetryPush}>{t('ConversationBranches.retryPush')}</button> : <>
          {steps && <button type="button" className="button" disabled={!ready} onClick={() => submit(false)}>{t('GitInspector.commit')}</button>}
          <button type="button" className="button primary" disabled={!ready} aria-busy={busy || undefined} title={submitKey || undefined} onClick={() => submit(true)}>{t('GitInspector.commitAndPush')}</button>
        </>}
      </footer>
    </>
  )
}

function PushForm({ head, busy, feedback, onPush, onClose }: { head: ProjectHead; busy: boolean; feedback: ReactNode; onPush: () => void; onClose: () => void }) {
  const what = head.upstream
    ? t('ConversationBranches.pushCommitsOnTo', { value1: head.branch, value2: head.ahead ?? 0, value3: head.upstream })
    : t('ConversationBranches.hasNoUpstreamItWillPushToOrigin', { value1: head.branch })
  return (
    <>
      <div className="modal-scroll">
        <p className="branch-push-what">{what}</p>
        {(head.changes ?? 0) > 0 && <p className="branch-action-note" data-warn>{tr('ConversationBranches.uncommittedChangesWillNotBePushed', { value1: head.changes })}</p>}
        {feedback}
      </div>
      <footer className="modal-footer branch-dialog-footer">
        <button type="button" className="button ghost" disabled={busy} onClick={onClose}>{t('ChatCommandSettings.cancel')}</button>
        <button type="button" className="button primary" disabled={busy} aria-busy={busy || undefined} onClick={onPush}>{t('GitPush.title')}</button>
      </footer>
    </>
  )
}

type BranchAction = 'switch' | 'create' | 'commit' | 'push'

const ACTION_TITLE: Record<BranchAction, string> = localized(() => ({ switch: t('ConversationBranches.switchBranch'), create: t('ConversationBranches.newBranch'), commit: t('GitInspector.commit'), push: t('GitPush.title') }))

// One branch action in a dialog of its own, over the popover. It stays inside the popover's DOM, so
// pressing in it is not a click outside, and keeps Escape to itself, so the popover stays open
// under it and shows how the action went.
function BranchActionDialog({ action, head, busy, fallback, onClose, children }: {
  action: BranchAction; head: ProjectHead; busy: boolean; fallback: string; onClose: () => void; children: ReactNode
}) {
  useOccludesBrowser()
  const dialog = useModalDialog(undefined, fallback)
  const titleId = useId()
  const contextId = useId()
  useLayoutEffect(() => {
    dialog.current?.querySelector<HTMLElement>('input, textarea, .branch-dialog-footer .button.ghost')?.focus()
  }, [dialog])
  return (
    <dialog
      ref={dialog}
      className="modal branch-dialog"
      aria-labelledby={titleId}
      aria-describedby={contextId}
      onCancel={(event) => {
        event.preventDefault()
        if (!busy) onClose()
      }}
      onKeyDown={(event) => {
        if (event.key === 'Escape') event.stopPropagation()
      }}
      // The backdrop is the dialog itself; its content sits in .modal-body.
      onClick={(event) => {
        if (!busy && event.target === event.currentTarget) onClose()
      }}
    >
      <div className="modal-body modal-layout">
        <header className="modal-header">
          <div>
            <h2 id={titleId}>{ACTION_TITLE[action]}</h2>
            <p id={contextId} className="branch-dialog-where muted">
              <span title={head.path}>{folderName(head.path)}</span>
              {head.branch && <span title={head.branch}>{t('ConversationBranches.currentlyOn', { value1: head.branch })}</span>}
            </p>
          </div>
          <button type="button" className="icon-button modal-close" aria-label={t('BackdropPicker.close')} disabled={busy} onClick={onClose}><CloseIcon /></button>
        </header>
        {children}
      </div>
    </dialog>
  )
}

function ProjectActions({ conversation, head, option, onChanged }: {
  conversation: Conversation
  head: ProjectHead
  option: ProjectBranches | undefined
  onChanged: (note: string) => void
}) {
  const commitPush = useCore((s) => s.rpc?.features.includes('conversation-commit-push') ?? false)
  // An older core does both in one; the steps on their own come with conversation-commit-steps.
  const steps = useCore((s) => s.rpc?.features.includes('conversation-commit-steps') ?? false)
  const actionsId = useId()
  const [open, setOpen] = useState<BranchAction | null>(null)
  const [progress, setProgress] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [partialCommit, setPartialCommit] = useState<string | null>(null)
  const busy = progress !== null
  const close = () => setOpen(null)
  const writing = useWritingCommit({ kind: 'conversation', id: conversation.id, project: head.path })
  if (!option?.git) return null
  const blocker = checkSwitchBranch(conversation)
  const run = async <T,>(status: string, task: (rpc: RpcConnection) => Promise<T>, note: (result: T) => string) => {
    if (busy) return
    setProgress(status)
    setError(null)
    try {
      const { rpc } = useCore.getState()
      if (!rpc) throw new Error(t('coreStore.notConnectedToHelicoCore'))
      const result = await withProjectTrust(rpc, task)
      close()
      onChanged(note(result))
    } catch (failure) {
      if (failure === DECLINED) return
      const message = failure instanceof Error ? failure.message : String(failure)
      if (failure instanceof RpcError && failure.reason === 'git-push-after-commit-failed') {
        setPartialCommit(message)
        onChanged('')
      } else {
        setError(failure instanceof RpcError && failure.reason ? reasonText(failure.reason, message) : message)
      }
    } finally {
      setProgress(null)
    }
  }
  const project = { id: conversation.id, project: head.path }
  const target: GitTarget = { kind: 'conversation', ...project }
  const commit = async (message: string, push: boolean) => {
    if (!message) {
      // The dialog goes at once; the agent writes the message and the commit follows behind it.
      setOpen(null)
      if (push || !steps) {
        const done = await commitWithWrittenMessage(target, (written) => perform((rpc) => rpc.call('conversations.commitPush', { ...project, message: written })))
        if (done) onChanged(t('ConversationBranches.committedAndPushedTo', { value1: done.result.commit, value2: commitSubject(done.message), value3: done.result.upstream }))
      } else {
        const done = await commitWithWrittenMessage(target, (written) => perform((rpc) => rpc.call('conversations.commit', { ...project, message: written })))
        if (done) onChanged(t('ConversationBranches.committedNotPushedYet', { value1: done.result.commit, value2: commitSubject(done.message) }))
      }
      return
    }
    const status = t('ConversationBranches.committing')
    if (push || !steps) {
      await run(status, (rpc) => rpc.call('conversations.commitPush', { ...project, message }),
        (result) => t('ConversationBranches.committedAndPushedTo_608', { value1: result.commit, value2: result.upstream }))
    } else {
      await run(status, (rpc) => rpc.call('conversations.commit', { ...project, message }),
        (result) => t('ConversationBranches.committedNotPushedYet_609', { value1: result.commit }))
    }
  }
  const push = () => void run(t('ConversationBranches.pushing', { value1: head.branch }), (rpc) => rpc.call('conversations.push', project),
    (result) => t('ConversationBranches.pushedTo', { value1: result.branch, value2: result.upstream }))
  const feedback = <>
    {partialCommit && <p className="modal-error" role="alert" tabIndex={-1} ref={focusModalError}>{partialCommit}</p>}
    {error && <p className="modal-error" role="alert" tabIndex={-1} ref={focusModalError}>{error}</p>}
    {progress && <p className="branch-action-note" role="status">{progress}</p>}
  </>
  const hint = blocker ? reasonText(blocker, blocker) : undefined
  const commitHint = hint ?? (!head.branch ? t('ConversationBranches.noCurrentBranch') : head.changes === 0 ? t('ConversationBranches.noChangesToCommit') : undefined)
  // Nothing to push: a tracked branch with no commit past its upstream.
  const pushHint = hint ?? (!head.branch ? t('ConversationBranches.noCurrentBranch') : head.upstream && (head.ahead ?? 0) === 0 ? t('ConversationBranches.noCommitsToPush') : undefined)
  const canCommit = !blocker && Boolean(head.branch) && (head.changes ?? 0) > 0
  const canPush = !blocker && Boolean(head.branch) && !(head.upstream && (head.ahead ?? 0) === 0)
  const button = (action: BranchAction, enabled: boolean, title: string | undefined, content: ReactNode, primary = false) => (
    <button
      type="button"
      className="branch-action-button"
      data-primary={primary || undefined}
      aria-haspopup="dialog"
      aria-expanded={open === action}
      disabled={busy || writing || !enabled}
      title={title}
      onClick={() => { setError(null); setPartialCommit(null); setOpen(action) }}
    >
      {content}
    </button>
  )
  return (
    <>
      <div className="branch-actions" id={actionsId} tabIndex={-1}>
        {button('switch', blocker === null, hint, <>{tr('ConversationBranches.switch', { value1: <BranchIcon /> })}</>)}
        {button('create', blocker === null, hint, <>{tr('ConversationBranches.new', { value1: <PlusIcon /> })}</>)}
        {commitPush && button('commit', canCommit, commitHint, <><CommitIcon />{t(steps ? 'GitInspector.commit' : 'GitInspector.commitAndPush')}</>, canCommit)}
        {commitPush && steps && button('push', canPush, pushHint, <><PushIcon />{t('GitPush.title')}</>, !canCommit && canPush && (head.ahead ?? 0) > 0)}
        {blocker ? <span className="branch-actions-blocked">{hint}</span> : writing && <span className="branch-actions-blocked">{t('ConversationBranches.writingCommitMessageThenCommitting')}</span>}
      </div>
      {open && (
        <BranchActionDialog action={open} head={head} busy={busy} fallback={`[id="${actionsId}"]`} onClose={close}>
          {open === 'switch' && <>
            <div className="modal-scroll">
              <fieldset className="branch-action-fields" disabled={busy}>
                <SwitchList option={option} onPick={(ref) => {
                  const branch = localName(ref)
                  void run(t('ConversationBranches.switching', { branch }), (rpc) => rpc.call('conversations.switchBranch', { ...project, ref }), () => switchedNote(branch))
                }} onLeave={close} />
              </fieldset>
              {feedback}
            </div>
            <footer className="modal-footer branch-dialog-footer">
              <button type="button" className="button ghost" disabled={busy} onClick={close}>{t('ChatCommandSettings.cancel')}</button>
            </footer>
          </>}
          {open === 'create' && <CreateForm busy={busy} feedback={feedback} onClose={close} onCreate={(name) => {
            void run(t('ConversationBranches.switching', { branch: name }), (rpc) => rpc.call('conversations.createBranch', { ...project, name }), () => switchedNote(name))
          }} />}
          {open === 'commit' && <CommitForm target={target} steps={steps} busy={busy} feedback={feedback} committed={partialCommit !== null} onClose={close} onCommit={(message, alsoPush) => void commit(message, alsoPush)} onRetryPush={push} />}
          {open === 'push' && <PushForm head={head} busy={busy} feedback={feedback} onClose={close} onPush={push} />}
        </BranchActionDialog>
      )}
    </>
  )
}

// The branch popover of a conversation: each project's state, and switching it or starting a
// branch there, while no agent works in the folder.
export function ConversationBranches({ id, heads, onChanged }: { id: string; heads: readonly ProjectHead[]; onChanged: () => void }) {
  const conversation = useCore((s) => s.conversations[id])
  const [version, setVersion] = useState(0)
  const [note, setNote] = useState<string | null>(null)
  const options = useBranchOptions(id, version)
  if (!conversation) return <BranchStatusDetails heads={heads} />
  const changed = (text: string) => {
    setNote(text)
    setVersion((current) => current + 1)
    onChanged()
  }
  return (
    <>
      <BranchStatusDetails
        heads={heads}
        actions={(head) => (
          <ProjectActions key={head.path} conversation={conversation} head={head} option={options.find((option) => option.path === head.path)} onChanged={changed} />
        )}
      />
      {note && <p className="branch-status-note branch-action-done" role="status">{note}</p>}
    </>
  )
}
