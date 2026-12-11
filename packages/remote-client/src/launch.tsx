import { useEffect, useRef, useState } from 'react'
import {
  AGENT_KINDS, agentDescriptor, agentModeText, defaultStartMode, quotaVerdict, RpcError, startModes, usageAccount,
  type AgentKind, type AgentUsage, type ChatCatalog, type ChatPermissionMode, type Conversation, type UiLocale
} from '@helico/protocol'
import { conversationTitle, type WorkspaceLabels } from './labels'
import { handoffMayStopWork, remoteError, type RemoteSession } from './session'

export async function readLaunchAgents(session: RemoteSession, upgradeMessage?: string): Promise<AgentKind[]> {
  const environment = await session.call('system.environment', {})
  if (environment.enabledAgents !== undefined) return environment.enabledAgents
  if (upgradeMessage !== undefined) throw new Error(upgradeMessage)
  return AGENT_KINDS.filter((agent) =>
    environment.checks.some(({ tool, status, problem }) => tool === agent && status === 'ok' && !problem))
}

type PickedOptions = { model?: string; effort?: string; mode?: string }

export function useLaunchOptions(session: RemoteSession, agent: AgentKind | null, enabled: boolean, source?: Conversation) {
  const provider = source?.modelProvider ?? undefined
  const [catalog, setCatalog] = useState<{ agent: AgentKind; provider?: string; value: ChatCatalog | null } | null>(null)
  const [picks, setPicks] = useState<Partial<Record<AgentKind, PickedOptions>>>({})
  useEffect(() => {
    if (!enabled || !agent) return
    let active = true
    setCatalog(null)
    const load = async () => {
      const served = provider ? await session.call('conversations.chatCatalog', { agent, modelProvider: provider }) : null
      if (served || !active) return served
      return session.call('conversations.chatCatalog', { agent })
    }
    void load().then((value) => {
      if (active) setCatalog({ agent, provider, value })
    }, () => { if (active) setCatalog({ agent, provider, value: null }) })
    return () => { active = false }
  }, [agent, enabled, provider, session])
  if (!agent) return null
  const loaded = catalog?.agent === agent && catalog.provider === provider
  const pick = picks[agent] ?? {}
  const models = catalog && loaded ? catalog.value?.models.filter((model) => !model.unlisted) ?? [] : []
  const selectedModel = models.find((model) => model.id === pick.model)
  const defaultModel = models.find((choice) => choice.isDefault)
  const model = selectedModel ?? defaultModel
  const modes = startModes(agent, model).filter((mode) => !source?.planOnly || mode === 'plan')
  const mode = modes.find((choice) => choice === pick.mode) ?? modes.find((choice) => choice === source?.chatOptions?.permissionMode)
    ?? (modes.length ? defaultStartMode(agent, modes) : undefined)
  const effort = pick.effort && model?.efforts.includes(pick.effort) ? pick.effort : undefined
  return {
    loading: !loaded, models, defaultModel, model, modes, mode, effort, modelId: selectedModel?.id,
    pick: (next: PickedOptions) => setPicks((current) => ({ ...current, [agent]: { ...current[agent], ...next } }))
  }
}

export function LaunchOptionsFields({ agent, options, labels, locale, disabled }: {
  agent: AgentKind; options: NonNullable<ReturnType<typeof useLaunchOptions>>; labels: WorkspaceLabels; locale: UiLocale; disabled: boolean
}) {
  return <>
    {options.loading && <p className="hrw-muted" role="status">{labels.loadingModels}</p>}
    {options.models.length > 0 && <label>{labels.model}<select disabled={disabled} value={options.modelId ?? ''} onChange={(event) => {
      options.pick({ model: event.currentTarget.value, effort: undefined })
    }}>
      <option value="">{options.defaultModel ? `${labels.agentDefault} · ${options.defaultModel.label}` : labels.agentDefault}</option>
      {options.models.map((model) => <option key={model.id} value={model.id}>{model.label}</option>)}
    </select></label>}
    {options.modes.length > 0 && <label>{labels.askMode}<select disabled={disabled} value={options.mode} onChange={(event) => options.pick({ mode: event.currentTarget.value })}>
      {options.modes.map((mode) => <option key={mode} value={mode}>{agentModeText(agent, mode, locale)?.label ?? mode}</option>)}
    </select></label>}
    {options.mode === 'bypass' && <p className="hrw-note hrw-warning">{labels.bypassWarning}</p>}
    {!!options.model?.efforts.length && <label>{labels.effort}<select disabled={disabled} value={options.effort ?? ''} onChange={(event) => options.pick({ effort: event.currentTarget.value })}>
      <option value="">{labels.agentDefault}</option>
      {options.model.efforts.map((effort) => <option key={effort} value={effort}>{effort}</option>)}
    </select></label>}
  </>
}

export function QuotaWarning({ usage, agent, model, account, labels, locale }: {
  usage: ReadonlyMap<string, AgentUsage>; agent: AgentKind; model?: { id: string; label: string; description: string | null };
  account?: string | null; labels: WorkspaceLabels; locale: UiLocale
}) {
  const [now, setNow] = useState(Date.now)
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 30_000)
    return () => window.clearInterval(timer)
  }, [])
  const readings = [...usage.values()].filter((reading) => reading.agent === agent)
  const reading = account ? readings.find((entry) => usageAccount(entry) === account) : readings.length === 1 ? readings[0] : undefined
  const verdict = quotaVerdict(reading, now, model && [model.id, model.label, model.description].join(' '))
  if (verdict.state !== 'exhausted' || !verdict.window) return null
  const quota = verdict.window
  const periodLabel = { session: labels.quotaSession, daily: labels.quotaDaily, weekly: labels.quotaWeekly, monthly: labels.quotaMonthly }
  const reset = quota.resetsAt && new Intl.DateTimeFormat(locale, { dateStyle: 'short', timeStyle: 'short' }).format(quota.resetsAt)
  return <p className="hrw-note hrw-warning" role="status">
    {[labels.usageLimit, quota.model, periodLabel[quota.kind], reset && `${labels.quotaReset} ${reset}`, verdict.stale && labels.quotaStale].filter(Boolean).join(' · ')}
  </p>
}

export function HandoffForm({ session, conversation, usage, enabled, labels, locale, onDone, inSheet, enabledAgentsOnly }: {
  session: RemoteSession; conversation: Conversation; usage: ReadonlyMap<string, AgentUsage>; enabled: boolean;
  labels: WorkspaceLabels; locale: UiLocale; onDone: () => void
  inSheet?: boolean
  enabledAgentsOnly?: boolean
}) {
  const [agents, setAgents] = useState<AgentKind[] | null>(null)
  const [picked, setPicked] = useState<AgentKind | null>(null)
  const [note, setNote] = useState('')
  const [attempt, setAttempt] = useState(0)
  const [loadError, setLoadError] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const [stopFor, setStopFor] = useState<Conversation | null>(null)
  const form = useRef<HTMLFormElement>(null)
  const running = useRef(false)
  const upgradeMessage = enabledAgentsOnly ? labels.enabledAgentsUpgrade : undefined
  useEffect(() => {
    if (!enabled) return
    let active = true
    setStopFor(null)
    setAgents(null)
    setLoadError(null)
    void readLaunchAgents(session, upgradeMessage).then((choices) => {
      if (active) setAgents(choices.filter((agent) => agent !== conversation.agent))
    }, (failure) => { if (active) setLoadError(remoteError(failure)) })
    return () => { active = false }
  }, [attempt, conversation.agent, enabled, session, upgradeMessage])
  const agent = picked && agents?.includes(picked) ? picked : agents?.[0] ?? null
  const options = useLaunchOptions(session, agent, enabled, conversation)
  const ready = enabled && !busy && !!options?.mode && !options.loading
  const sourceChanged = stopFor && (stopFor.agent !== conversation.agent || stopFor.sessionId !== conversation.sessionId)

  const submit = async () => {
    if (!ready || !agent || !options || running.current || sourceChanged) return
    if (!stopFor && handoffMayStopWork(conversation)) {
      setStopFor(conversation)
      return
    }
    running.current = true
    setBusy(true)
    setError(null)
    try {
      if (upgradeMessage !== undefined) {
        const latest = await readLaunchAgents(session, upgradeMessage).catch((failure) => {
          setAgents(null)
          setLoadError(remoteError(failure))
          return null
        })
        if (!form.current || !latest) return
        setAgents(latest.filter((item) => item !== conversation.agent))
        if (!latest.includes(agent)) {
          setStopFor(null)
          setError(latest.length ? labels.enabledAgentsChanged : labels.noEnabledAgents)
          return
        }
      }
      await session.handoffConversation(stopFor ?? conversation, {
        agent, note: note.trim(), stopRunning: !!stopFor, permissionMode: options.mode,
        model: options.modelId ?? null, effort: options.effort ?? null,
        ...(options.mode === 'bypass' ? { allowBypass: true } : {})
      })
      if (form.current) onDone()
    } catch (failure) {
      if (!stopFor && failure instanceof RpcError && failure.reason === 'conversation-running') setStopFor(conversation)
      else setError(remoteError(failure))
    } finally {
      running.current = false
      setBusy(false)
    }
  }

  return <section className="hrw-document">
    <header className="hrw-detail-header">{!inSheet && <h2>{labels.handoff}</h2>}<p>{conversationTitle(conversation, locale)}</p></header>
    <form className="hrw-document-body hrw-form" ref={form} onSubmit={(event) => { event.preventDefault(); void submit() }}>
      {!enabled && <p className="hrw-muted">{labels.permissionsChanged}</p>}
      {loadError ? <div className="hrw-note hrw-error" role="alert">{loadError}
        <button type="button" disabled={!enabled} onClick={() => setAttempt((current) => current + 1)}>{labels.retry}</button>
      </div> : enabled && !agents && <p role="status">{labels.loading}</p>}
      {agents?.length === 0 && <p className="hrw-muted">{labels.noOtherAgents}</p>}
      {agent && options && <>
        <label>{labels.handoffTo}<select value={agent} disabled={!enabled || busy || !!stopFor} onChange={(event) => {
          setPicked(agents?.find((choice) => choice === event.currentTarget.value) ?? null)
        }}>
          {agents?.map((choice) => <option key={choice} value={choice}>{agentDescriptor(choice, locale).label}</option>)}
        </select></label>
        <LaunchOptionsFields agent={agent} options={options} labels={labels} locale={locale} disabled={!enabled || busy || !!stopFor || options.loading} />
        {!options.mode && <p className="hrw-muted">{labels.noHandoffMode}</p>}
        {!conversation.modelProvider && enabled && <QuotaWarning usage={usage} agent={agent} model={options.model} labels={labels} locale={locale} />}
        <label>{labels.handoffNote}<textarea rows={3} maxLength={10000} value={note} disabled={!enabled || busy || !!stopFor}
          onChange={(event) => setNote(event.currentTarget.value)} /></label>
        {stopFor && <p className="hrw-note hrw-warning" role="status">{sourceChanged ? labels.sessionChanged : labels.handoffStops}</p>}
        <div className="hrw-actions">
          {stopFor && <button type="button" disabled={busy} onClick={() => setStopFor(null)}>{labels.back}</button>}
          <button type="submit" className={stopFor ? 'hrw-danger' : 'hrw-primary'} disabled={!ready || !!sourceChanged}>
            {busy ? labels.loading : stopFor ? labels.stopAndHandoff : labels.handoff}
          </button>
        </div>
      </>}
      {error && <p className="hrw-note hrw-error" role="alert">{error}</p>}
    </form>
  </section>
}
