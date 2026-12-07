import { revealModalError, useModalDialog } from '../use-modal-dialog'
import { useEffect, useId, useRef, useState, type RefObject } from 'react'
import { RpcError, type AgentCall, type AgentCallResumeCheck, type Conversation } from '@helico/protocol'
import { showAgentCalls } from '../agent-calls'
import { useOccludesBrowser } from '../browser-occlusion'
import { DECLINED, useCore, withProjectTrust } from '../core-store'
import { reasonText } from '../labels'
import { localized, t } from '../i18n'
import { DelegationDialog } from './AgentDelegation'
import { CloseIcon, WarningIcon } from './icons'

const BLOCKED: Record<NonNullable<AgentCallResumeCheck['blocker']>, string> = localized(() => ({
  open: t('AgentCallResume.blockedOpen'),
  completed: t('AgentCallResume.blockedCompleted'),
  'not-started': t('AgentCallResume.blockedNotStarted'),
  limit: t('AgentCallResume.blockedLimit'),
  'read-only': t('AgentCallResume.blockedReadOnly'),
  'parent-gone': t('AgentCallResume.blockedParentGone'),
  quota: t('AgentCallResume.blockedQuota'),
  gone: t('AgentCallResume.blockedGone')
}))

// The task a call was sent with, to send again: its agent by profile where that is still one of the
// user's, else as it is.
function delegatedAgain(call: AgentCall, profiles: Readonly<Record<string, unknown>>): { target: string; goal: string } {
  return { target: profiles[call.profile.id] ? call.profile.id : `agent:${call.profile.agent}`, goal: call.instruction }
}

function resumeError(error: unknown): string {
  if (error instanceof RpcError && error.reason) return reasonText(error.reason, error.message)
  return error instanceof Error ? error.message : String(error)
}

// Going on with a call that stopped short, once the user has weighed what changed since: how many
// turns the conversation took, and whether a later call already did the work. They may add a word
// for the agent, or send the task again fresh instead.
function ResumeDialog({ call, conversation, onClose, onAgain, opener }: { opener: RefObject<HTMLButtonElement | null>; call: AgentCall; conversation: Conversation; onClose(): void; onAgain(): void }) {
  useOccludesBrowser()
  const dialog = useModalDialog(undefined, undefined, opener)
  const titleId = useId()
  const rpc = useCore((s) => s.rpc)
  const [check, setCheck] = useState<AgentCallResumeCheck | null>(null)
  const [failure, setFailure] = useState<string | null>(null)
  const [attempt, setAttempt] = useState(0)
  const [note, setNote] = useState('')
  const [busy, setBusy] = useState(false)
  useEffect(() => {
    setCheck(null)
    setFailure(null)
    if (!rpc) return
    let current = true
    void withProjectTrust(rpc, (each) => each.call('agentCalls.resumeCheck', { id: conversation.id, callId: call.id })).then(
      (found) => { if (current) setCheck(found) },
      (error: unknown) => { if (current && error !== DECLINED) setFailure(resumeError(error)) }
    )
    return () => { current = false }
  }, [rpc, conversation.id, call.id, attempt])
  const resume = async () => {
    if (!rpc || busy || !check || check.blocker) return
    setBusy(true)
    setFailure(null)
    try {
      await withProjectTrust(rpc, (each) => each.call('agentCalls.resume', { id: conversation.id, callId: call.id, ...(note.trim() ? { note: note.trim() } : {}) }))
      onClose()
    } catch (error) {
      if (error !== DECLINED) setFailure(resumeError(error))
    } finally {
      setBusy(false)
    }
  }
  return <dialog ref={dialog} className="modal delegation-dialog agent-call-resume" aria-labelledby={titleId} onCancel={(event) => { event.preventDefault(); if (!busy) onClose() }}>
    <form className="modal-body modal-layout" onSubmit={(event) => { event.preventDefault(); void resume() }}>
      <header className="modal-header"><h2 id={titleId}>{t('AgentCallResume.title', { name: call.profile.name })}</h2><button type="button" className="icon-button modal-close" aria-label={t('BackdropPicker.close')} disabled={busy} onClick={onClose}><CloseIcon /></button></header>
      <div className="modal-scroll">
        <p className="delegation-hint muted">{t('AgentCallResume.hint')}</p>
        {failure && <p ref={revealModalError} className="modal-error" role="alert">{failure}</p>}
        {!rpc && <p className="modal-error" role="status">{t('coreStore.notConnectedToHelicoCore')}</p>}
        {rpc && !check && !failure && <p className="muted" role="status">{t('DashboardPanel.loading')}</p>}
        {rpc && !check && failure && <button type="button" className="button" onClick={() => setAttempt(attempt + 1)}>{t('InboxIssueDetail.retry')}</button>}
        {check?.blocker && <p className="agent-call-resume-warning"><WarningIcon />{BLOCKED[check.blocker]}</p>}
        {check && check.blocker === null && (
          <>
            {check.turnsSince > 0 && <p className="agent-call-resume-warning"><WarningIcon />{t('AgentCallResume.turnsSince', { count: check.turnsSince })}</p>}
            {check.redoneBy && <p className="agent-call-resume-warning"><WarningIcon />{t('AgentCallResume.redone')}</p>}
            <label className="delegation-field">{t('AgentCallResume.note')}<textarea className="input" rows={3} maxLength={4000} placeholder={t('AgentCallResume.notePlaceholder')} value={note} disabled={busy} onChange={(event) => setNote(event.target.value)} /></label>
          </>
        )}
      </div>
      <footer className="modal-footer">
        <button type="button" className="link-button delegation-history" disabled={busy} onClick={onAgain}>{t('AgentCallResume.again')}</button>
        <button type="button" className="button ghost" disabled={busy} onClick={onClose}>{t('ChatCommandSettings.cancel')}</button>
        <button type="submit" className="button primary" disabled={busy || !rpc || !check || check.blocker !== null}>{busy ? t('AgentProfiles.starting') : t('AgentCallResume.resume')}</button>
      </footer>
    </form>
  </dialog>
}

// The way back into a call that stopped short, from where its card is: go on with it, or send the
// task again in a fresh conversation.
export function AgentCallResume({ call, inspector }: { call: AgentCall; inspector: 'task' | 'conversation' }) {
  const conversation = useCore((s) => s.conversations[call.parentId])
  const profiles = useCore((s) => s.agentProfiles)
  const [step, setStep] = useState<'closed' | 'resume' | 'again'>('closed')
  const opener = useRef<HTMLButtonElement>(null)
  if (!conversation) return null
  return <>
    <button ref={opener} type="button" className="link-button" onClick={() => setStep('resume')}>{t('AgentCallResume.resume')}</button>
    {step === 'resume' && <ResumeDialog opener={opener} call={call} conversation={conversation} onClose={() => setStep('closed')} onAgain={() => setStep('again')} />}
    {step === 'again' && <DelegationDialog opener={opener} conversation={conversation} initial={delegatedAgain(call, profiles)} onClose={() => setStep('closed')} onHistory={() => showAgentCalls(inspector)} />}
  </>
}
