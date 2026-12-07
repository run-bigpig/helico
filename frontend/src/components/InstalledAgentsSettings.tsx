import { getLocale, t, tr } from '../i18n'
import { useEffect, useId, useState, type ReactNode } from 'react'
import { AGENT_KINDS, agentDescriptor, agentReadiness, type AgentCliInstallation, type AgentCliStatus, type AgentKind, type DetectedAgent, type EnvironmentCheck } from '@helico/protocol'
import { refreshAgentCli, upgradeAgentCli, cancelAgentCliUpgrade, selectConversation, installAgentCli, refreshEnvironment, showTerminal, perform, useCore } from '../core-store'
import { cliStatusText, cliErrorText, cliBackendOutdated, cliChannelText } from '../agent-cli-text'
import { checkStatusText } from '../environment-text'
import { agentLabel } from '../labels'
import { setPreference, usePreferences } from '../preferences'
import { CopyButton } from './CopyButton'
import { AgentIcon, ChevronDownIcon, RefreshIcon } from './icons'
import { SettingsRow, Toggle } from './SettingsControls'
import { agentReadinessText } from '../agent-readiness-text'
import { useProviderProbes } from '../provider-probes'
import { AgentUsageBadge } from './UsageBar'
import { AgentUsageSettings, UsageSettings } from './UsageSettings'
import { BoundModelPicker } from './BoundModelPicker'
import './installed-agents-settings.css'

// Turning one off takes it out of every choice of agent for new work; the last one on stays on.
function setEnabled(kind: AgentKind, enabled: boolean): void {
  const { disabledAgents } = usePreferences.getState()
  setPreference('disabledAgents', enabled ? disabledAgents.filter((each) => each !== kind) : [...new Set([...disabledAgents, kind])])
}

// What to type to put it right, copyable: an install for one that is not there, a sign-in for one
// with no account.
function Fix({ label, command }: { label: string; command: string }) {
  return (
    <p className="environment-fix">
      <span>{label}</span>
      <code>{command}</code>
      <CopyButton text={command} label={t('InstalledAgentsSettings.copyCommand')} />
    </p>
  )
}

function CliMaintenance({ kind, check, supported, status, panelId, expanded, children }: {
  kind: AgentKind
  check: EnvironmentCheck
  supported: boolean
  status: AgentCliStatus | undefined
  panelId: string
  expanded: boolean
  children: ReactNode
}) {
  const conversations = useCore((s) => s.conversations)
  const terminals = useCore((s) => s.terminals)
  const [opening, setOpening] = useState(false)
  const busy = opening || status?.phase === 'checking' || status?.phase === 'starting' || status?.phase === 'running'
  const running = status?.phase === 'running' || status?.phase === 'starting'
  const upgrade = async () => {
    if (opening) return
    setOpening(true)
    try { await upgradeAgentCli(kind) } finally { setOpening(false) }
  }
  const terminal = terminals.find((each) => each.id === status?.terminalId)
  const blockers = Object.values(conversations).filter((each) => each.sessionId && status?.blockers.includes(each.sessionId))
  const blockingTerminals = terminals.filter((each) => !each.exited && status?.blockers.includes(each.sessionId))
  const backendOutdated = cliBackendOutdated(status?.error ?? null)
  const operation = status && status.phase !== 'idle' && !backendOutdated ? status : undefined
  const operationText = opening ? t('agentCli.starting') : operation ? cliStatusText(operation) : null
  const updateAvailable = status?.availability === 'available'
  const error = status?.error && !backendOutdated ? cliErrorText(status.error) : null
  const path = status?.path ?? check.path
  const channelText = cliChannelText(status?.channel)
  // Only core proves how a CLI was installed; a guessed command could install a second copy.
  const upgradeCommand = status?.upgradeCommand ?? null
  const settled = status !== undefined && status.checkedAt !== null
  const canUpgradeInApp = Boolean(status?.canUpgrade && !backendOutdated)

  const upgradeButton = canUpgradeInApp && status?.availability !== 'current' && (
    <button type="button" className="button small" disabled={busy} onClick={() => void upgrade()}>
      {opening ? t('agentCli.starting') : updateAvailable ? t('agentCli.upgrade') : t('agentCli.checkUpgrade')}
    </button>
  )
  return (
    <>
      {(opening || operation || terminal || blockers.length > 0 || blockingTerminals.length > 0) && (
        <div className="agent-settings-feedback">
          <div className="agent-settings-actions">
            {operationText && <span role="status">{operationText}</span>}
            {running && <button type="button" className="button small" onClick={() => void cancelAgentCliUpgrade(kind)}>{t('agentCli.cancel')}</button>}
            {terminal && <button type="button" className="button small ghost" onClick={() => showTerminal(terminal.id)}>{t('agentCli.output')}</button>}
          </div>
          {operation && error && error !== operationText && <p role="status">{error}</p>}
          {(blockers.length > 0 || blockingTerminals.length > 0) && <div className="agent-settings-actions">
            {blockers.map((conversation) => (
              <button key={conversation.id} type="button" className="button small ghost" onClick={() => selectConversation(conversation.id)}>
                {t('agentCli.openConversation', { title: conversation.title })}
              </button>
            ))}
            {blockingTerminals.map((each) => (
              <button key={each.id} type="button" className="button small ghost" onClick={() => showTerminal(each.id)}>
                {t('agentCli.openTerminal', { title: each.title })}
              </button>
            ))}
          </div>}
        </div>
      )}
      <div id={panelId} className="agent-settings-detail" hidden={!expanded}>
        {children}
        {(channelText || path) && (
          <div className="agent-settings-path">
            <span>{channelText ?? t('InstalledAgentsSettings.executable')}</span>
            {path && <div><code>{path}</code><CopyButton text={path} label={t('InstalledAgentsSettings.copyPath')} /></div>}
          </div>
        )}
        {supported && !operation && !updateAvailable && <p>{status ? cliStatusText(status) : t('agentCli.checking')}</p>}
        {!operation && error && <p>{error}</p>}
        {settled && <>
          {!backendOutdated && <div className="agent-settings-actions">
            {!running && upgradeButton}
            <button type="button" className="button small" disabled={busy} onClick={() => void refreshAgentCli(kind, true)}>
              {t('agentCli.check')}
            </button>
            {canUpgradeInApp && status.availability === 'managed' && <span>{t('agentCli.checkUpgradeHint')}</span>}
          </div>}
          {upgradeCommand ? (
            <Fix
              label={t(canUpgradeInApp ? 'agentCli.orRunInTerminal' : backendOutdated ? 'agentCli.backendOutdatedUpgradeHint' : 'agentCli.upgradeUnavailableInApp')}
              command={upgradeCommand}
            />
          ) : !canUpgradeInApp && status.channel !== 'desktop' && status.phase === 'idle' && status.availability !== 'missing' && status.error !== 'agent-cli-source-unknown' && (
            <p>{t('agentCli.manual')}</p>
          )}
        </>}
        {expanded && <AgentDefaultModel agent={kind} />}
        <AgentUsageSettings agent={kind} expanded={expanded} />
      </div>
    </>
  )
}

function AgentDefaultModel({ agent }: { agent: AgentKind }) {
  const supported = useCore((s) => s.rpc?.features.includes('agent-model-bindings') ?? false)
  const binding = useCore((s) => s.accounts?.defaultModels?.[agent] ?? null)
  const [saving, setSaving] = useState(false)
  if (!supported) return null
  return <SettingsRow label={t('AgentModelBinding.default')} control={() => <BoundModelPicker
    agent={agent} binding={binding} settingDefault size="field" disabled={saving}
    onChange={async (binding) => {
      setSaving(true)
      try { await perform((rpc) => rpc.call('agents.setDefaultModel', { agent, binding })) }
      finally { setSaving(false) }
    }} />} />
}

function AgentRow({ kind, check, enabled, last, maintenanceSupported }: { kind: AgentKind; check: EnvironmentCheck; enabled: boolean; last: boolean; maintenanceSupported: boolean }) {
  const labelId = useId()
  const panelId = useId()
  const [expanded, setExpanded] = useState(false)
  const environment = useCore((s) => s.environment)
  const providers = useCore((s) => s.modelProviders)
  const disabled = usePreferences((s) => s.disabledAgents)
  const probes = useProviderProbes((s) => s.probes)
  const readiness = agentReadiness(kind, environment, disabled, providers, probes)
  const cli = useCore((s) => s.agentCli[kind])
  const status = maintenanceSupported ? cli : undefined
  const version = cli?.currentVersion ?? check.version ?? (check.status === 'unknown' ? t('InstalledAgentsSettings.versionUnknown') : null)
  const fullReadiness = agentReadinessText(readiness, kind)
  const authLabel = !enabled ? t('InstalledAgentsSettings.disabled') : readiness.state === 'unknown-auth'
    ? t('InstalledAgentsSettings.authUnconfirmed') : readiness.state === 'authorize-on-use'
      ? t('InstalledAgentsSettings.authorizeOnUse') : readiness.state === 'needs-check' || readiness.state === 'probe-failed'
        ? t('InstalledAgentsSettings.needsCheck') : fullReadiness
  const updateLabel = status?.availability === 'available'
    ? status.latestVersion ? t('agentCli.updateTo', { version: status.latestVersion }) : t('agentCli.available')
    : null
  const name = agentLabel(kind)
  return (
    <div className="agent-settings-entry" data-off={!enabled || undefined}>
      <div className="agent-settings-row">
        <span className="agent-settings-icon" aria-hidden="true"><AgentIcon agent={kind} /></span>
        <div className="agent-settings-identity">
          <span id={labelId}>{name}</span>
          {version && <span className="agent-settings-version mono">{version}</span>}
        </div>
        <div className="agent-settings-meta">
          <span className="agent-settings-status" data-state={!enabled ? 'off' : readiness.state === 'ready' ? 'ready' : 'attention'} title={enabled && authLabel !== fullReadiness ? fullReadiness : undefined}>
            {authLabel}
          </span>
          <div className="agent-settings-indicators">
            {updateLabel && <button type="button" className="agent-settings-update" aria-controls={panelId} aria-expanded={expanded} onClick={() => setExpanded(!expanded)}>{updateLabel}</button>}
            <AgentUsageBadge agent={kind} />
          </div>
        </div>
        <div className="agent-settings-controls">
          <Toggle
            labelId={labelId}
            checked={enabled}
            disabled={enabled && last}
            title={enabled && last ? t('InstalledAgentsSettings.keepAtLeastOneAgentEnabled') : undefined}
            onChange={(next) => setEnabled(kind, next)}
          />
          <button type="button" className="button ghost agent-settings-expand" aria-controls={panelId} aria-expanded={expanded} aria-label={t('InstalledAgentsSettings.agentDetails', { agent: name })} title={t('InstalledAgentsSettings.details')} onClick={() => setExpanded(!expanded)}>
            <ChevronDownIcon />
          </button>
        </div>
      </div>
      <CliMaintenance kind={kind} check={check} supported={maintenanceSupported} status={status} panelId={panelId} expanded={expanded}>
        {enabled && authLabel !== fullReadiness && <p>{fullReadiness}</p>}
        {check.status === 'unknown' && <p>{tr('InstalledAgentsSettings.checkWhetherTheCliCanStart', { value1: checkStatusText(check), value2: agentDescriptor(kind, getLocale()).environment.outdated?.hint ?? '' })}</p>}
        {enabled && (readiness.state === 'needs-account' || readiness.state === 'needs-provider' || readiness.state === 'authorize-on-use') && (
          <Fix label={t(readiness.state === 'needs-account' ? 'InstalledAgentsSettings.signIn' : 'InstalledAgentsSettings.authSetup')} command={agentDescriptor(kind, getLocale()).environment.signIn} />
        )}
        {readiness.state === 'provider-credentials-missing' && <p>{t('InstalledAgentsSettings.providerCredentials')}</p>}
      </CliMaintenance>
    </div>
  )
}

// One Helico can run but this machine does not have, with what to type to install it.
function MissingAgentRow({ kind, installation }: { kind: AgentKind; installation?: AgentCliInstallation }) {
  const environment = agentDescriptor(kind, getLocale()).environment
  // An installation is offered without the application too, for a runtime helico downloads itself.
  const appFound = useCore((s) => s.environment?.detectedAgents?.some((each) => each.id === kind && each.locations.some((location) => location.source === 'application')) ?? false)
  const [opening, setOpening] = useState(false)
  const terminal = useCore((s) => installation ? s.terminals.findLast((each) => !each.conversationId && each.command === installation.command) : undefined)
  const running = terminal && !terminal.exited
  const failed = terminal?.exited && terminal.exitCode !== 0
  const install = async () => {
    if (opening) return
    if (running) { showTerminal(terminal.id); return }
    setOpening(true)
    try { await installAgentCli(kind) } finally { setOpening(false) }
  }
  return (
    <div className="agent-settings-entry">
      <div className="agent-settings-row agent-settings-secondary-row">
        <span className="agent-settings-icon" aria-hidden="true"><AgentIcon agent={kind} /></span>
        <div className="agent-settings-identity">
          <span>{agentLabel(kind)}</span>
          <span className="agent-settings-description">{environment.missing?.hint ?? (appFound ? t('InstalledAgentsSettings.appDetectedInstallItsCliToUseIt', { value1: agentLabel(kind) }) : environment.role)}</span>
        </div>
        {installation && <button type="button" className="button small agent-settings-install" disabled={opening} onClick={() => void install()}>
          {opening ? t('InstalledAgentsSettings.openingTerminal') : running ? t('InstalledAgentsSettings.viewInstallationProgress') : failed ? t('InstalledAgentsSettings.retryInstallation') : t('InstalledAgentsSettings.installInTerminal')}
        </button>}
        {!installation && <div className="agent-settings-actions agent-settings-secondary-detail">
          <Fix label={t('InstalledAgentsSettings.install')} command={environment.install} />
        </div>}
        {installation && <div className="agent-settings-secondary-detail">
          {terminal?.exited && <div className="agent-settings-actions">
            <p role="status">{failed ? t('InstalledAgentsSettings.installationFailedExitCodeReviewOutputAndRetry', { value1: terminal.exitCode ?? t('InstalledAgentsSettings.unknown') }) : t('InstalledAgentsSettings.installationCommandFinishedIfCliIsStillMissing')}</p>
            <button type="button" className="button small ghost" onClick={() => showTerminal(terminal.id)}>{t('InstalledAgentsSettings.viewInstallationOutput')}</button>
          </div>}
          <details className="agent-settings-inline-disclosure">
            <summary>{t('InstalledAgentsSettings.details')}</summary>
            <Fix label={t('agentCli.orRunInTerminal')} command={installation.command} />
          </details>
        </div>}
      </div>
    </div>
  )
}

function DetectedAgentRow({ agent }: { agent: DetectedAgent }) {
  const cli = agent.cliCheck
  let cliLabel = t('InstalledAgentsSettings.appFoundAgentCommandNotFound')
  if (cli?.status === 'responded') cliLabel = t('InstalledAgentsSettings.commandResponded', { value1: cli.version ? ` · ${cli.version}` : t('InstalledAgentsSettings.versionNotRecognized') })
  else if (cli?.reason === 'windows-shim') cliLabel = t('InstalledAgentsSettings.commandFoundCannotVerifyVersionThroughWindowsCommand')
  else if (cli?.reason === 'probe-failed') cliLabel = t('InstalledAgentsSettings.commandFoundVersionCheckFailedMayNotStart')
  else if (agent.locations.some((location) => location.source === 'cli')) cliLabel = t('InstalledAgentsSettings.commandFoundVersionNotVerified')
  return (
    <div className="agent-settings-entry">
      <div className="agent-settings-row agent-settings-secondary-row">
        <span className="agent-settings-icon" aria-hidden="true"><AgentIcon agent={null} /></span>
        <div className="agent-settings-identity">
          <span>{agent.name}</span>
          <span className="agent-settings-description">{cliLabel}</span>
        </div>
        <div className="agent-settings-secondary-detail agent-settings-path">
          {agent.locations.map(({ source, path }) => (
            <div key={`${source}:${path}`}>
              <span>{source === 'cli' ? t('chatTools.command') : t('InstalledAgentsSettings.app')}</span>
              <code>{path}</code>
              <CopyButton text={path} label={t('InstalledAgentsSettings.copyPath')} />
            </div>
          ))}
        </div>
      </div>
    </div>
  )
}

function AgentGroup({ title, count, defaultOpen = false, children }: { title: string; count: number; defaultOpen?: boolean; children: ReactNode }) {
  const [open, setOpen] = useState(defaultOpen)
  return (
    <details className="agent-settings-group" open={open} onToggle={(event) => setOpen(event.currentTarget.open)}>
      <summary>
        <span>{title}</span>
        <span className="agent-settings-count">{count}</span>
        <ChevronDownIcon />
      </summary>
      {children}
    </details>
  )
}

// Every agent in one place, as core found them: the ones helico runs, each on until turned off (off,
// it is not offered for new tasks and conversations; what already runs on it carries on); the
// ones it runs that are not installed, with how to install them; and others it found but cannot
// run yet. Git, which is not an agent, is under 关于.
export function InstalledAgentsSettings() {
  const environment = useCore((s) => s.environment)
  const installationSupported = useCore((s) => s.rpc?.features.includes('agent-cli-installation') ?? false)
  const maintenanceSupported = useCore((s) => s.rpc?.features.includes('agent-cli-maintenance') ?? false)
  const cliStatuses = useCore((s) => s.agentCli)
  const terminals = useCore((s) => s.terminals)
  useEffect(() => { if (maintenanceSupported) void refreshAgentCli() }, [maintenanceSupported])
  const disabled = usePreferences((s) => s.disabledAgents)
  const [checking, setChecking] = useState(false)
  const checkOf = (kind: AgentKind) => environment?.checks.find((each) => each.tool === kind)
  const found = AGENT_KINDS.flatMap((kind) => {
    const check = checkOf(kind)
    return check && check.status !== 'missing' ? [{ kind, check }] : []
  })
  const missing = AGENT_KINDS.filter((kind) => checkOf(kind)?.status === 'missing')
  const other = environment?.detectedAgents?.filter((agent) => !AGENT_KINDS.some((kind) => kind === agent.id)) ?? []
  const enabledCount = found.filter(({ kind }) => !disabled.includes(kind)).length
  const activeInstallation = installationSupported && environment?.cliInstallations?.some(({ agent, command }) =>
    missing.includes(agent) && terminals.some((terminal) => !terminal.conversationId && !terminal.exited && terminal.command === command))
  const recheck = async () => {
    setChecking(true)
    try {
      await Promise.all([refreshEnvironment(), ...(maintenanceSupported ? [refreshAgentCli(undefined, true)] : [])])
    } finally {
      setChecking(false)
    }
  }
  return (
    <div className="agent-settings">
      <div className="agent-settings-toolbar">
        <h3>{t('InstalledAgentsSettings.installed')}{environment && <span className="agent-settings-count">{found.length}</span>}</h3>
        <button type="button" className="button small agent-settings-refresh" onClick={() => void recheck()} disabled={checking} title={t('InstalledAgentsSettings.scanAgainAfterInstallingOrSigningIn')}>
          <RefreshIcon />
          {checking ? t('InstalledAgentsSettings.scanning') : t('InstalledAgentsSettings.scanAgain')}
        </button>
      </div>
      {maintenanceSupported && found.some(({ kind }) => cliBackendOutdated(cliStatuses[kind]?.error ?? null)) && (
        <div className="agent-settings-notice" role="status">
          <p>{t('agentCli.backendNotice')}</p>
          <details className="agent-settings-inline-disclosure">
            <summary>{t('InstalledAgentsSettings.details')}</summary>
            <p>{t('agentCli.backendNoticeDetails')}</p>
          </details>
        </div>
      )}
      {found.length ? (
        <div className="agent-settings-installed">
          {found.map(({ kind, check }) => (
            <AgentRow key={kind} kind={kind} check={check} enabled={!disabled.includes(kind)} last={enabledCount <= 1} maintenanceSupported={maintenanceSupported} />
          ))}
        </div>
      ) : (
        <p className="agent-settings-empty">{t(environment ? 'InstalledAgentsSettings.noneInstalled' : 'InstalledAgentsSettings.notScannedYet')}</p>
      )}
      <div className="agent-settings-groups">
        {missing.length > 0 && (
          <AgentGroup title={t('InstalledAgentsSettings.availableToInstall')} count={missing.length} defaultOpen={found.length === 0 || activeInstallation}>
            {missing.map((kind) => <MissingAgentRow key={kind} kind={kind} installation={installationSupported ? environment?.cliInstallations?.find((each) => each.agent === kind) : undefined} />)}
          </AgentGroup>
        )}
        {other.length > 0 && (
          <AgentGroup title={t('InstalledAgentsSettings.detectedOnly')} count={other.length}>
            <p className="agent-settings-group-note">{t('InstalledAgentsSettings.foundOnThisComputerButCannotRunIn')}</p>
            {other.map((agent) => <DetectedAgentRow key={agent.id} agent={agent} />)}
          </AgentGroup>
        )}
      </div>
      <h3 className="agent-settings-global-heading">{t('InstalledAgentsSettings.generalSettings')}</h3>
      <div className="agent-settings-groups">
        <UsageSettings />
        {environment && (
          <AgentGroup title={t('InstalledAgentsSettings.commandSearchPath')} count={environment.searchPath.length}>
            <p className="agent-settings-group-note">{t('InstalledAgentsSettings.pathUsedByCoreAndAgentsPlusCommon')}</p>
            <ul className="agent-settings-search-path mono">
              {environment.searchPath.map((dir) => (
                <li key={dir}>{dir}</li>
              ))}
            </ul>
          </AgentGroup>
        )}
      </div>
    </div>
  )
}
