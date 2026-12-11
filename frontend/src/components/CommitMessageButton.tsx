import { t } from '../i18n'
import { useEffect, useRef, useState } from 'react'
import { RpcError, type GitTarget } from '@helico/protocol'
import { useCommitMessageSupported, useCore } from '../core-store'
import { reasonText } from '../labels'
import { usePreferences } from '../preferences'
import { SparkIcon } from './icons'
import { Spinner } from './Spinner'

// Has the target's own agent write a message for its changes, on its small model, into the form:
// to read over before committing.
export function CommitMessageButton({ target, disabled, onMessage, stagedOnly = false }: { target: GitTarget; disabled?: boolean; onMessage: (message: string) => void; stagedOnly?: boolean }) {
  const supported = useCommitMessageSupported()
  const agent = useCore((s) => (target.kind === 'conversation' ? s.conversations[target.id]?.agent : target.kind === 'task' ? s.tasks[target.id]?.agent : null) ?? null)
  const model = usePreferences((p) => (agent ? p.quickModels[agent] : undefined))
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const request = useRef(0)
  useEffect(() => () => { request.current++ }, [])
  if (!supported || !agent) return null
  const generate = async () => {
    const { rpc } = useCore.getState()
    if (!rpc || busy) return
    const current = ++request.current
    setBusy(true)
    setError(null)
    try {
      const { message } = await rpc.call('git.commitMessage', { ...target, ...(model ? { model } : {}), ...(stagedOnly ? { stagedOnly } : {}) })
      if (current === request.current) onMessage(message)
    } catch (failure) {
      if (current === request.current) setError(failure instanceof RpcError && failure.reason ? reasonText(failure.reason, failure.message) : failure instanceof Error ? failure.message : String(failure))
    } finally {
      if (current === request.current) setBusy(false)
    }
  }
  return (
    <span className="commit-message-generate">
      <button type="button" className="button ghost" disabled={disabled || busy} data-tooltip={t('CommitMessageButton.useThisAgentSSmallModelToDraft')} onClick={() => void generate()}>
        {busy ? <Spinner /> : <SparkIcon />}
        {busy ? t('CommitMessageButton.generating') : t('CommitMessageButton.generateCommitMessage')}
      </button>
      {error && <span className="commit-message-error" role="alert">{error}</span>}
    </span>
  )
}
