import { useRef, useState } from 'react'
import { agentDescriptor, type AgentKind, type DiscussionFormat, type DiscussionRosterSuggestion as Roster } from '@helico/protocol'
import { useCore } from '../core-store'
import { t } from '../i18n'
import { agentLabel } from '../labels'
import { usePreferences } from '../preferences'

type Seat = { agent: AgentKind; modelProvider?: string; model?: string }

export function DiscussionRosterSuggestion({ topic, format, seats, available, disabled, onApply }: {
  topic: string; format: DiscussionFormat; seats: readonly Seat[]; available: readonly AgentKind[]
  disabled: boolean; onApply: (roster: Roster) => void
}) {
  const rpc = useCore((s) => s.rpc)
  const providers = useCore((s) => s.modelProviders)
  const defaults = useCore((s) => s.accounts?.defaultModels)
  const quickModels = usePreferences((s) => s.quickModels)
  const candidates: Seat[] = [...seats, ...available.filter((agent) => !seats.some((seat) => seat.agent === agent)).map((agent) => ({ agent }))]
  const generator = candidates.find((seat) => {
    if (!available.includes(seat.agent)) return false
    const id = seat.modelProvider ?? (!seat.model ? defaults?.[seat.agent]?.modelProvider : null)
    if (id) {
      const provider = providers.find((item) => item.id === id)
      if (!provider?.hasKey || provider.smallJobs === 'off') return false
      if (provider.smallJobs !== 'account') return true
    }
    return Boolean(agentDescriptor(seat.agent).quickModels)
  })
  const providerId = generator?.modelProvider ?? (generator && !generator.model ? defaults?.[generator.agent]?.modelProvider : null)
  const [pending, setPending] = useState(false)
  const [roster, setRoster] = useState<Roster | null>(null)
  const [failed, setFailed] = useState(false)
  const inFlight = useRef(false)
  if (!rpc?.features.includes('discussion-roster-suggest')) return null
  const generate = async () => {
    if (!generator || inFlight.current || !topic.trim()) return
    inFlight.current = true
    setPending(true)
    setFailed(false)
    try {
      const next = await rpc.call('discussions.suggestMembers', {
        topic: topic.trim(), format, availableAgents: [...available], agent: generator.agent,
        model: quickModels[generator.agent], modelProvider: providerId ?? undefined
      })
      setRoster(next)
    } catch {
      setFailed(true)
    } finally {
      inFlight.current = false
      setPending(false)
    }
  }
  return <div className="discussion-roster-suggestion">
    <button type="button" className="button" disabled={disabled || pending || !topic.trim() || !generator}
      onClick={() => void generate()}>{pending ? t('DiscussionDraft.generatingMembers') : t('DiscussionDraft.generateMembers')}</button>
    {!generator && <span className="muted">{t('DiscussionDraft.noGenerator')}</span>}
    {failed && <span role="alert">{t('DiscussionDraft.generateFailed')}</span>}
    {roster && <div className="discussion-roster-preview" aria-live="polite">
      <ul>{roster.members.map((seat, i) => <li key={seat.name}><strong>{seat.name}</strong> · {agentLabel(seat.agent)}{roster.chair === i && <> · {t('DiscussionView.chair')}</>}<div>{seat.role}</div></li>)}</ul>
      <button type="button" className="button" disabled={disabled || pending} onClick={() => { onApply(roster); setRoster(null) }}>{t('DiscussionDraft.replaceMembers')}</button>
      <button type="button" className="button ghost" disabled={pending} onClick={() => setRoster(null)}>{t('ChatCommandSettings.cancel')}</button>
    </div>}
  </div>
}
