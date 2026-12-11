import { getLocale, localized, messageSearchText, t, tr, useLocale } from '../i18n'
import type { BrowserSite, BrowserStatus, WireUsage } from '@helico/protocol'
import { useEffect, useId, useMemo, useRef, useState, type ReactElement } from 'react'
import { AGENT_KINDS, agentDescriptor, CHAT_PERMISSION_MODES, ChatPermissionMode, LANGUAGE_NAMES, PROTOCOL_VERSION, quickModel, TRANSLATE_LANGUAGES, UNATTENDED_MODES, type AgentKind, type SourceDescriptor, type UnattendedMode } from '@helico/protocol'
import packageJson from '../../package.json'
import { perform, setAwakeMode, setChatSettings, setSettingsOpen, useAwakeSupported, useCore, useBrowserSupported, useChatCommandsSupported, useChatOptionsSupported, useConversationArchiveSupported, useKnowledgeBaseSupported, useMcpServersSupported, useModelProvidersSupported, useSessionImportSupported, useAccountsSupported, useProjectConfigEditSupported, useSkillsSupported, useTranslateSupported, useWireLogSupported } from '../core-store'
import { MAX_PROJECT_NAME, setPreference, usePreferences, type Preferences } from '../preferences'
import { renameProject } from '../project-names'
import { ProjectColorPicker } from './ProjectColorPicker'
import { ProjectIcon } from './ProjectIcon'
import { TitleEditor } from './TitleEditor'
import { UNATTENDED_LABEL } from '../schedules'
import { usePullRequestsSupported } from '../pull-requests'
import { askConfirm } from '../confirm-dialog'
import { modeLabel, modeTone } from './ChatOptionsBar'
import { detectedAgents, useInstalledAgents } from '../installed-agents'
import { useAgentCatalog } from '../agent-models'
import { ChatPicker } from './ChatPicker'
import { PluginSettings } from './PluginSettings'
import { InstalledAgentsSettings } from './InstalledAgentsSettings'
import { TitleNamingSettings } from './TitleNamingSettings'
import { AutoArchiveSettings } from './AutoArchiveSettings'
import { WorktreeCleanSettings } from './WorktreeCleanSettings'
import { PullRequestSettings } from './PullRequestSettings'
import { agentLabel, agoText } from '../labels'
import { appVersion, canNotify, canShowIsland, canShowRequestPopup } from '../desktop-bridge'
import { formatBytes } from '../wire-entries'
import {
  AgentIcon,
  ArrowLeftIcon,
  BellIcon,
  BookIcon,
  BugIcon,
  ChatIcon,
  ContrastIcon,
  FolderIcon,
  GlobeIcon,
  ArrowUpIcon,
  PlugIcon,
  ChevronDownIcon,
  PersonIcon,
  DownloadIcon,
  PuzzleIcon,
  SourceIcon,
  SearchIcon,
  SparkIcon,
  LockIcon,
  MoreIcon,
  BoltIcon,
  RobotIcon,
  PulseIcon,
  TerminalIcon, ArchiveIcon, LaptopIcon } from './icons'
import { ChatCommandSettings } from './ChatCommandSettings'
import { KnowledgeBaseSettings } from './KnowledgeBaseSettings'
import { SkillsSettingsSection } from './SkillsSettingsSection'
import { McpSettingsSection } from './McpSettingsSection'
import { SessionImportSettings } from './SessionImportSettings'
import { ArchivedConversationSettings } from './ArchivedConversationSettings'
import { ModelProviderSettings } from './ModelProviderSettings'
import { ImageGenerationSettings } from './ImageGenerationSettings'
import { AgentAccountSettings } from './AgentAccountSettings'
import { CopyButton } from './CopyButton'
import { checkStatusText, GIT_INSTALL_HINT } from '../environment-text'
import { settingsSectionOf } from './SourceInboxView'
import { SourceSettingsSection } from './SourceSettingsSection'
import { projectName } from './ProjectPicker'
import { Segmented, SettingsGroup, SettingsRow, Stepper, Toggle } from './SettingsControls'
import { StorageSettings, useAttachmentSweepSupported } from './StorageSettings'
import { BackendLocationSettings } from './BackendLocationSettings'
import { useBackendLocationShown } from '../backend-location-state'
import { SupportSettings } from './SupportSettings'
import { ProjectConfigDialog, projectConfigSummary } from './ProjectConfigDialog'
import { useOccludesBrowser } from '../browser-occlusion'
import { UpdateSettings } from './UpdateNotice'
import { PetSettings } from './PetSettings'
import { APPEARANCE_TABS, AppearanceSettings } from './AppearanceSettings'
import { KeyboardShortcutSettings } from './KeyboardShortcutSettings'
import { MobileSettings, remoteAccessText, useMobileSupported } from './MobileSettings'
import './settings-page.css'

function NotificationSettings() {
  const notifications = usePreferences((s) => s.notifications)
  const island = usePreferences((s) => s.island)
  const showIsland = canShowIsland()
  // Kept up always only where there is an island to keep: macOS.
  const islandOptions: { value: Preferences['island']; label: string }[] = [
    { value: 'off', label: t('SettingsPage.islandOff') },
    { value: 'requests', label: t('SettingsPage.islandWhenNeeded') },
    ...(showIsland ? [{ value: 'always' as const, label: t('SettingsPage.always') }] : [])
  ]
  return (
    <>
      {canNotify() && <SettingsGroup>
        <SettingsRow
          label={t('SettingsPage.systemNotifications')}
          description={t('SettingsPage.whenTheWindowIsInTheBackgroundNotify')}
          control={(labelId) => <Toggle labelId={labelId} checked={notifications} onChange={(next) => setPreference('notifications', next)} />}
        />
      </SettingsGroup>}
      {canShowRequestPopup() && <SettingsGroup>
        <SettingsRow
          label={t(showIsland ? 'SettingsPage.islandLabel' : 'SettingsPage.requestPopupLabel')}
          description={showIsland ? `${t('SettingsPage.requestPopupDescription')} ${t('SettingsPage.islandAlwaysDescription')}` : t('SettingsPage.requestPopupDescription')}
          control={(labelId) => <Segmented labelId={labelId} value={island} options={islandOptions} onChange={(next) => setPreference('island', next)} />}
        />
      </SettingsGroup>}
    </>
  )
}

// The model one agent does small jobs with: its cheapest by default, which the first option names, or
// one the user picked from its catalog.
function QuickModelPicker({ agent }: { agent: AgentKind }) {
  const catalog = useAgentCatalog(agent, true)
  const picked = usePreferences((s) => s.quickModels[agent]) ?? ''
  const cheapest = quickModel(agentDescriptor(agent).quickModels, catalog)
  const cheapestLabel = catalog?.models.find((model) => model.id === cheapest)?.label ?? (catalog === undefined ? '…' : t('ChatPicker.defaultModel'))
  const options = [
    { value: '', label: t('SettingsPage.automatic', { cheapestLabel: cheapestLabel }), description: t('SettingsPage.cheapestSmallModel') },
    ...(catalog?.models ?? []).map((model) => ({ value: model.id, label: model.label, description: model.description || undefined })),
    // A pick the catalog no longer lists stays shown, saying what translates in its place, so it can
    // be changed; core falls back on the cheapest the same way.
    ...(picked && !catalog?.models.some((model) => model.id === picked)
      ? [{ value: picked, label: catalog ? t('SettingsPage.unavailableUsingAutomatic', { picked: picked, cheapestLabel: cheapestLabel }) : picked }]
      : [])
  ]
  return (
    <span className="quick-model">
      <AgentIcon agent={agent} />
      <span className="quick-model-agent">{agentLabel(agent)}</span>
      <ChatPicker
        appearance="model"
        showDescriptions={false}
        label={t('SettingsPage.modelForQuickTasks', { value1: agentLabel(agent) })}
        value={picked}
        placeholder={t('SettingsPage.automatic_1569')}
        placement="below"
        align="end"
        options={options}
        search={options.length > 7 ? { label: t('ChatPicker.searchModels'), empty: t('ChatPicker.noMatchingModels') } : undefined}
        onChange={(value) => {
          const { [agent]: _gone, ...rest } = usePreferences.getState().quickModels
          setPreference('quickModels', value ? { ...rest, [agent]: value } : rest)
          if (useCore.getState().chatSettings?.titleModels !== undefined) {
            void setChatSettings({ titleModels: usePreferences.getState().quickModels })
          }
        }}
      />
    </span>
  )
}

function TranslationRows() {
  const to = usePreferences((s) => s.translateTo)
  const auto = usePreferences((s) => s.autoTranslate)
  const supported = useTranslateSupported()
  return (
    <>
      {!supported && <p className="muted">{t('SettingsPage.theConnectedCoreIsTooOldToTranslate')}</p>}
      <SettingsRow
        label={t('SettingsPage.translateTo')}
        description={t('SettingsPage.aTranslateButtonAppearsWhenAReplyIs')}
        control={() => (
          <ChatPicker label={t('SettingsPage.translateTo')} value={to} placeholder={LANGUAGE_NAMES[to]} placement="below" align="end" size="large"
            options={TRANSLATE_LANGUAGES.map((value) => ({ value, label: LANGUAGE_NAMES[value] }))}
            onChange={(next) => {
              const language = TRANSLATE_LANGUAGES.find((value) => value === next)
              if (language) setPreference('translateTo', language)
            }} />
        )}
      />
      <SettingsRow
        label={t('SettingsPage.autoTranslate')}
        description={t('SettingsPage.translateOnlyRepliesVisibleOnScreenClickOriginal')}
        control={(labelId) => <Toggle labelId={labelId} checked={auto} onChange={(next) => setPreference('autoTranslate', next)} />}
      />
    </>
  )
}

// The hosted browser's state in a few words, and what to do about it.
function browserStatusText(status: BrowserStatus | null): string {
  if (!status) return t('SettingsPage.checking')
  switch (status.state) {
    case 'app-closed':
      return t('SettingsPage.notConnectedTheBrowserRunsInTheHelico')
    case 'starting':
      return t('SettingsPage.starting')
    case 'ready':
      return status.running ? t('SettingsPage.readyAndRunning') : t('SettingsPage.ready')
    case 'error':
      return t('SettingsPage.error', { value1: status.message ?? t('BrowserPanel.unknownError') })
  }
}

function BrowserRows() {
  const status = useCore((s) => s.browser)
  const openOnTab = usePreferences((s) => s.openBrowserOnTab)
  return (
    <>
      <SettingsGroup title={t('SettingsPage.browserStatusAndDisplay')}>
        <SettingsRow
          label={t('BrowserSidePanel.browser')}
          description={t('SettingsPage.agentOpensScreenshotsAndInteractsWithPagesIn')}
          control={() => <span className="muted">{browserStatusText(status)}</span>}
        />
        <SettingsRow
          label={t('SettingsPage.showBrowserAutomaticallyWhenAgentOpensAPage')}
          description={t('SettingsPage.whenOffClickOpenOnThePageCard')}
          control={(labelId) => (
            <Toggle labelId={labelId} checked={openOnTab} onChange={(next) => setPreference('openBrowserOnTab', next)} />
          )}
        />
      </SettingsGroup>
      <AlwaysAllowedSites />
    </>
  )
}

// The sites agents open in every conversation without asking, each to be taken back here.
function AlwaysAllowedSites() {
  const rpc = useCore((s) => s.rpc)
  const supported = rpc?.features.includes('browser-sites') ?? false
  const [sites, setSites] = useState<BrowserSite[] | 'failed' | null>(null)
  const [attempt, setAttempt] = useState(0)
  const [removing, setRemoving] = useState<string | null>(null)
  useEffect(() => {
    if (!rpc || !supported) return
    let live = true
    setSites(null)
    void rpc.call('browser.sites', {}).then((list) => { if (live) setSites(list) }, () => { if (live) setSites('failed') })
    return () => { live = false }
  }, [rpc, supported, attempt])
  if (!supported) return null
  const forget = async (host: string) => {
    if (removing) return
    setRemoving(host)
    try {
      if (await perform((connection) => connection.call('browser.forgetSite', { host }))) {
        setSites((current) => Array.isArray(current) ? current.filter((site) => site.host !== host) : current)
      }
    } finally { setRemoving(null) }
  }
  return (
    <SettingsGroup title={t('SettingsPage.alwaysAllowedSites')} icon={<GlobeIcon />}>
      <p className="settings-note">{t('SettingsPage.alwaysAllowedSitesDescription')}</p>
      {sites === 'failed' ? <div className="settings-card-actions">
        <span role="status">{t('SettingsPage.browserSitesFailed')}</span>
        <button type="button" className="button" onClick={() => setAttempt(attempt + 1)}>{t('AutoInvestigation.retry')}</button>
      </div> : sites === null || sites.length === 0 ? <p className="settings-empty" role="status">{t(sites === null ? 'DashboardPanel.loading' : 'SettingsPage.noAlwaysAllowedSites')}</p>
        : sites.map((site) => <SettingsRow key={site.host} label={<span className="settings-full-value">{site.host}</span>}
          description={t('SettingsPage.siteAllowedAgo', { ago: agoText(site.allowedAt) })}
          control={() => <button type="button" className="button small" disabled={removing !== null} onClick={() => void forget(site.host)}>{t('SettingsPage.removeSite')}</button>} />)}
    </SettingsGroup>
  )
}

// Older cores may only offer one of the two settings groups.
function useRunSettingsShown(): boolean {
  const awakeSupported = useAwakeSupported()
  const awake = useCore((s) => s.awake)
  const chatSettings = useCore((s) => s.chatSettings)
  return chatSettings?.maxConcurrentAgents !== undefined || Boolean(chatSettings?.agentConcurrency) || (awakeSupported && Boolean(awake))
}

function usePermissionSettingsShown(): boolean {
  const chatSettings = useCore((s) => s.chatSettings)
  return Boolean(chatSettings?.unattendedMode) || chatSettings?.userBrowser !== undefined || chatSettings?.readHistory !== undefined
}

function RunSettings() {
  const awakeSupported = useAwakeSupported()
  const awake = useCore((s) => s.awake)
  const chatSettings = useCore((s) => s.chatSettings)
  // Turned off still counts: its limit holds once it is back on.
  const found = detectedAgents(useCore((s) => s.environment))
  const [perAgentOpen, setPerAgentOpen] = useState(false)
  const concurrency = chatSettings?.agentConcurrency
  return (
    <>
      {chatSettings?.maxConcurrentAgents !== undefined && (
        <SettingsRow
          label={t('SettingsPage.maximumConcurrentAgents')}
          description={t('SettingsPage.atTheLimitNewConversationsMustWaitAnd')}
          control={(labelId) => (
            <Stepper labelId={labelId} value={chatSettings.maxConcurrentAgents ?? 20} min={1} max={50} unit={t('SettingsPage.items')} onChange={(maxConcurrentAgents) => void setChatSettings({ maxConcurrentAgents })} />
          )}
        />
      )}
      {/* One row per agent makes a long page; folded, the current limits still read at a glance. */}
      {concurrency && found.length > 0 && (
        <SettingsRow
          label={t('SettingsPage.perAgentLimits')}
          description={found.map((agent) => `${agentLabel(agent)} ${concurrency[agent] ?? 6}`).join(' · ')}
          control={() => (
            <button type="button" className="button ghost" aria-expanded={perAgentOpen} onClick={() => setPerAgentOpen(!perAgentOpen)}>
              {t(perAgentOpen ? 'ChatPlan.collapse' : 'SettingsPage.adjust')}
            </button>
          )}
        />
      )}
      {concurrency && perAgentOpen && <div className="settings-entry-panel per-agent-limits">{found.map((agent) => (
        <SettingsRow
          key={agent}
          label={t('SettingsPage.concurrency', { value1: agentLabel(agent) })}
          control={(labelId) => (
            <Stepper labelId={labelId} value={concurrency[agent] ?? 6} min={1} max={50} unit={t('SettingsPage.items')} onChange={(count) => void setChatSettings({ agentConcurrency: { [agent]: count } })} />
          )}
        />
      ))}</div>}
      {awakeSupported && awake && (
        <SettingsRow
          label={t('SettingsPage.keepComputerAwake')}
          description={t('SettingsPage.agentsWaitingForYourInputDoNotPrevent')}
          control={(labelId) => (
            <Segmented
              labelId={labelId}
              value={awake.mode}
              onChange={(mode) => void setAwakeMode(mode)}
              options={[
                { value: 'on', label: t('SettingsPage.always') },
                { value: 'auto', label: t('SettingsPage.whileAgentsWorkOrSchedulesArePending') },
                { value: 'off', label: t('common.off') }
              ]}
            />
          )}
        />
      )}
    </>
  )
}

// Allowing everything is said out loud once more before it takes effect.
async function chooseUnattendedMode(unattendedMode: UnattendedMode): Promise<void> {
  if (unattendedMode === 'bypass' && !await askConfirm({ message: t('SettingsPage.confirmUnattendedBypass'), confirm: t('ChatPlan.allowEverything') })) return
  await setChatSettings({ unattendedMode })
}

// What an agent may do while nobody answers it, and what of the user's it may reach.
function PermissionSettings() {
  const chatSettings = useCore((s) => s.chatSettings)
  // The mode careful means for each agent here, as it is when the model allows it.
  const careful = useInstalledAgents().filter((agent) => agentDescriptor(agent).capabilities.unattended)
    .map((agent) => t('SettingsPage.carefulModeOf', { value1: agentLabel(agent), value2: modeLabel(agent, agentDescriptor(agent).unattendedModes?.[0] ?? 'acceptEdits') }))
  return (
    <>
      {chatSettings?.unattendedMode && (
        <SettingsRow
          label={t('SettingsPage.scheduledRunPermissions')}
          description={t('SettingsPage.scheduledTasksAndConversationsStartUnattendedInThis', { value1: careful.length ? t('SettingsPage.carefulModes', { value1: new Intl.ListFormat(getLocale(), { type: 'conjunction' }).format(careful) }) : '' })}
          control={(labelId) => (
            <Segmented
              labelId={labelId}
              value={chatSettings.unattendedMode ?? 'acceptEdits'}
              onChange={(unattendedMode) => void chooseUnattendedMode(unattendedMode)}
              options={UNATTENDED_MODES.map((value) => ({ value, label: UNATTENDED_LABEL[value] }))}
            />
          )}
        />
      )}
      {chatSettings?.userBrowser !== undefined && (
        <SettingsRow
          label={t('SettingsPage.letClaudeCodeUseYourChrome')}
          description={t('SettingsPage.useTheClaudeInChromeExtensionToOpen')}
          control={(labelId) => (
            <Toggle labelId={labelId} checked={chatSettings.userBrowser ?? true} onChange={(next) => void setChatSettings({ userBrowser: next })} />
          )}
        />
      )}
      {chatSettings?.readHistory !== undefined && (
        <SettingsRow
          label={t('SettingsPage.letAgentsReadYourHelicoRecords')}
          description={t('SettingsPage.agentsCanListAndReadYourConversationsTasks')}
          control={(labelId) => (
            <Toggle labelId={labelId} checked={chatSettings.readHistory ?? true} onChange={(next) => void setChatSettings({ readHistory: next })} />
          )}
        />
      )}
    </>
  )
}

function RunPermissionSettings() {
  const run = useRunSettingsShown()
  const permissions = usePermissionSettingsShown()
  return (
    <>
      {run && <SettingsGroup title={t('ChatCodeRun.run')} icon={<PulseIcon />}><RunSettings /></SettingsGroup>}
      {permissions && <SettingsGroup title={t('SettingsPage.permissions')} icon={<LockIcon />}><PermissionSettings /></SettingsGroup>}
    </>
  )
}

function ConversationSettings({ tab, onTabChange }: SettingsBodyProps) {
  const archive = useConversationArchiveSupported()
  const tabLabel = useId()
  const shown = archive && tab === 'archived' ? 'archived' : 'general'
  return (
    <>
      {archive && (
        <div className="settings-section-tabs">
          <span id={tabLabel} hidden>{t('sidebar.conversations')}</span>
          <Segmented labelId={tabLabel} value={shown} onChange={onTabChange} options={[
            { value: 'general', label: t('ConversationSettings.general') },
            { value: 'archived', label: t('ConversationSettings.archived') }
          ]} />
        </div>
      )}
      {shown === 'archived' ? <SettingsGroup><ArchivedConversationSettings /></SettingsGroup> : <ConversationGeneralSettings />}
    </>
  )
}

function ConversationGeneralSettings() {
  const chatSettings = useCore((s) => s.chatSettings)
  const promptSuggestions = useCore((s) => s.rpc?.features.includes('prompt-suggestions') ?? false)
  const chatOptions = useChatOptionsSupported()
  const permission = usePreferences((s) => s.defaultConversationPermission)
  const installed = useInstalledAgents()
  const showReplySettings = chatSettings && (promptSuggestions || chatSettings.userTodos !== undefined)
  const pullRequests = usePullRequestsSupported()
  const showOrganization = pullRequests || chatSettings?.titleNaming !== undefined
    || chatSettings?.autoArchiveDays !== undefined || chatSettings?.worktreeCleanDays !== undefined
  return (
    <>
      {chatOptions && (
        <SettingsGroup>
          <SettingsRow
            label={t('ConversationSettings.defaultPermission')}
            description={t('ConversationSettings.defaultPermissionDescription')}
            control={() => (
              <ChatPicker
                label={t('ConversationSettings.defaultPermission')}
                value={permission ?? 'remembered'}
                placeholder={t('ConversationSettings.rememberedPermission')}
                align="end"
                size="large"
                tone={modeTone(permission)}
                options={[
                  { value: 'remembered', label: t('ConversationSettings.rememberedPermission') },
                  ...CHAT_PERMISSION_MODES.map((mode) => ({
                    value: mode,
                    label: t(CONVERSATION_PERMISSION_LABELS[mode]),
                    description: mode === 'bypass' ? t('ConversationSettings.bypassDescription') : null
                  }))
                ]}
                onChange={(value) => {
                  const mode = ChatPermissionMode.safeParse(value)
                  setPreference('defaultConversationPermission', mode.success ? mode.data : null)
                }}
              />
            )}
          />
        </SettingsGroup>
      )}
      {showReplySettings && (
        <SettingsGroup title={t('SettingsPage.replyAndTodos')}>
          {promptSuggestions && <SettingsRow
            label={t('SettingsPage.suggestNextStepsAfterEachTurn')}
            description={t('SettingsPage.predictYourNextMessageInGrayAfterEach')}
            control={(labelId) => (
              <Toggle labelId={labelId} checked={chatSettings.promptSuggestions} onChange={(next) => void setChatSettings({ promptSuggestions: next })} />
            )}
          />}
          {chatSettings.userTodos !== undefined && <SettingsRow
            label={t('SettingsPage.trackToDos')}
            description={t('SettingsPage.agentRecordsThingsYouNeedToDoLater')}
            control={(labelId) => (
              <Toggle labelId={labelId} checked={chatSettings.userTodos ?? true} onChange={(next) => void setChatSettings({ userTodos: next })} />
            )}
          />}
        </SettingsGroup>
      )}
      {showOrganization && (
        <SettingsGroup title={t('SettingsPage.conversationOrganization')}>
          <TitleNamingSettings />
          <AutoArchiveSettings />
          <WorktreeCleanSettings />
          <PullRequestSettings />
        </SettingsGroup>
      )}
      <SettingsGroup title={t('SettingsPage.translation')}>
        <TranslationRows />
        {installed.length > 0 && (
          <details className="settings-disclosure conversation-quick-models">
            <summary>{t('SettingsPage.modelForQuickTasks_1609')}</summary>
            <p>{t('SettingsPage.useThisAgentSModelForTranslationCommit')}</p>
            <div className="quick-models">{installed.map((agent) => <QuickModelPicker key={agent} agent={agent} />)}</div>
          </details>
        )}
      </SettingsGroup>
    </>
  )
}

const CONVERSATION_PERMISSION_LABELS = {
  ask: 'ChatPlan.askEachTime',
  acceptEdits: 'ChatPlan.acceptEditsAutomatically',
  plan: 'ConversationSettings.planPermission',
  auto: 'ChatPlan.automaticMode',
  readOnly: 'ChatOptionsBar.readOnly',
  bypass: 'ChatPlan.allowEverything'
} as const satisfies Record<ChatPermissionMode, Parameters<typeof t>[0]>

function ProjectSettings() {
  const connected = useCore((s) => s.connection === 'connected')
  const rpc = useCore((s) => s.rpc)
  const [projects, setProjects] = useState<string[] | 'failed' | null>(null)
  const [attempt, setAttempt] = useState(0)

  useEffect(() => {
    if (!connected || !rpc) return
    let current = true
    setProjects(null)
    void rpc.call('projects.recent', {}).then(
      (recent) => { if (current) setProjects(recent) },
      () => { if (current) setProjects('failed') }
    )
    return () => { current = false }
  }, [connected, rpc, attempt])

  const forget = async (projectPath: string) => {
    if (await perform((rpc) => rpc.call('projects.forget', { path: projectPath }))) {
      setProjects((current) => Array.isArray(current) ? current.filter((entry) => entry !== projectPath) : current)
    }
  }

  if (!connected) {
    return <p className="settings-empty">{t('ChatCommandSettings.connectToHelicoCoreToView')}</p>
  }
  if (projects === null) {
    return <p className="settings-empty">{t('DashboardPanel.loading')}</p>
  }
  if (projects === 'failed') {
    return <div className="settings-loading" role="status">
      <p>{t('SettingsPage.projectsLoadFailed')}</p>
      <button type="button" className="button" onClick={() => setAttempt((count) => count + 1)}>{t('AutoInvestigation.retry')}</button>
    </div>
  }
  if (projects.length === 0) {
    return <p className="settings-empty">{t('SettingsPage.noRecentProjectsProjectsAddedToTasksOr')}</p>
  }
  return (
    <>
      <p className="settings-note">{t('SettingsPage.recentProjectsNote')}</p>
      <ul className="settings-project-list settings-recent-projects">
        {projects.map((projectPath) => <ProjectRow key={projectPath} projectPath={projectPath} onForget={() => void forget(projectPath)} />)}
      </ul>
    </>
  )
}

// What a project's config holds, in a few words; asked of core when the row shows and after a save.
function ProjectRow({ projectPath, onForget }: { projectPath: string; onForget: () => void }) {
  const editable = useProjectConfigEditSupported()
  const rpc = useCore((s) => s.rpc)
  const [summary, setSummary] = useState<string | null>(null)
  const [editing, setEditing] = useState(false)
  const [reads, setReads] = useState(0)
  const [renaming, setRenaming] = useState(false)
  const [showMore, setShowMore] = useState(false)
  const detailsId = useId()
  const more = useRef<HTMLButtonElement>(null)
  const edit = useRef<HTMLButtonElement>(null)
  const name = projectName(projectPath)
  useEffect(() => {
    if (!rpc || !editable) return
    let current = true
    rpc.call('projects.config', { path: projectPath }).then(
      (info) => { if (current) setSummary(info ? projectConfigSummary(info.config) : null) },
      () => { if (current) setSummary(t('SettingsPage.invalidFormat')) }
    )
    return () => { current = false }
  }, [rpc, editable, projectPath, reads])
  return (
    <li className="settings-project settings-recent-project">
      <div className="settings-recent-project-identity">
        <ProjectIcon path={projectPath} />
        <div className="settings-recent-project-name" onKeyDown={(event) => {
          if (renaming && (event.key === 'Escape' || (event.key === 'Enter' && !event.nativeEvent.isComposing))) more.current?.focus()
        }}>
          {renaming
            ? <TitleEditor title={name} label={t('ConversationList.projectName')} maxLength={MAX_PROJECT_NAME} onSave={(name) => renameProject(projectPath, name)}
              onDone={() => setRenaming(false)} />
            : <span className="settings-project-name" title={name}>{name}</span>}
          <span className="settings-project-path mono" title={projectPath}>{projectPath}</span>
          {summary && <span className="settings-project-config muted">{summary}</span>}
        </div>
      </div>
      {editable && <button ref={edit} type="button" className="button" onClick={() => setEditing(true)}>{t('ProjectConfigDialog.projectConfiguration')}</button>}
      <button ref={more} type="button" className="icon-button settings-project-more" aria-label={t('SettingsPage.manageProject', { name })}
        aria-expanded={showMore} aria-controls={detailsId} onClick={() => setShowMore(!showMore)}><MoreIcon /></button>
      <div id={detailsId} className="settings-project-more-actions" hidden={!showMore}>
        <div className="settings-inline-actions">
          <ProjectColorPicker path={projectPath} />
          <button type="button" className="button" onClick={() => { setShowMore(false); setRenaming(true) }}>{t('ConversationActions.rename')}</button>
          <button type="button" className="button ghost" onClick={onForget}>{t('SettingsPage.removeRecentProject')}</button>
        </div>
      </div>
      {editing && <ProjectConfigDialog projectPath={projectPath} onClose={() => { setEditing(false); edit.current?.focus() }} onSaved={() => setReads((count) => count + 1)} />}
    </li>
  )
}

// Read when the section opens and after each change: the wire log grows while agents run.
function DebugSettings() {
  const rpc = useCore((s) => s.rpc)
  const wireLog = useCore((s) => s.chatSettings?.wireLog ?? false)
  const [usage, setUsage] = useState<WireUsage | 'failed' | null>(null)
  const [attempt, setAttempt] = useState(0)
  const [clearing, setClearing] = useState(false)
  const [feedback, setFeedback] = useState<'success' | 'failed' | null>(null)
  useEffect(() => {
    if (!rpc) return
    let current = true
    void rpc.call('debug.wireUsage', {}).then((found) => { if (current) setUsage(found) }, () => { if (current) setUsage('failed') })
    return () => { current = false }
  }, [rpc, wireLog, attempt])
  const clear = async () => {
    if (!rpc || clearing) return
    setClearing(true)
    try {
      if (!await askConfirm({ message: t('SettingsPage.confirmClearWire'), confirm: t('SettingsPage.deleteAll'), danger: true })) return
      setFeedback(null)
      const left = await perform((connection) => connection.call('debug.clearWire', {}))
      if (left) setUsage(left)
      setFeedback(left ? 'success' : 'failed')
    } finally { setClearing(false) }
  }
  const count = usage && usage !== 'failed' ? t('SettingsPage.segmentsTotal', { value1: usage.files, value2: formatBytes(usage.bytes) }) : null
  return (
    <>
      <SettingsGroup>
        <SettingsRow label={t('SettingsPage.recordRawAgentTraffic')} description={t('SettingsPage.recordEveryIncomingAndOutgoingLineIncludingStderr')}
          control={(labelId) => <Toggle labelId={labelId} checked={wireLog} onChange={(next) => void setChatSettings({ wireLog: next })} />} />
      </SettingsGroup>
      <SettingsGroup title={t('SettingsPage.alreadyRecorded')}>
        <p className="settings-note">{t('SettingsPage.storedInHelicoSessionsSessionWireUpTo', { value1: '' })}</p>
        <div className="settings-card-actions">
          <span role="status">{count ?? t(usage === 'failed' ? 'SettingsPage.debugUsageFailed' : 'DashboardPanel.loading')}</span>
          {usage === 'failed' ? <button type="button" className="button" onClick={() => setAttempt(attempt + 1)}>{t('AutoInvestigation.retry')}</button>
            : <button type="button" className="button" disabled={clearing || !usage?.files} onClick={() => void clear()}>{t('SettingsPage.deleteAll')}</button>}
        </div>
        {feedback && <p className={`settings-note${feedback === 'failed' ? ' warning' : ''}`} role="status">{t(feedback === 'success' ? 'SettingsPage.wireCleared' : 'SettingsPage.wireClearFailed')}</p>}
      </SettingsGroup>
    </>
  )
}

const CONNECTION_TEXT = localized(() => ({ connected: t('SettingsPage.connected'), connecting: t('SettingsPage.connecting'), 'waiting-for-core': t('SettingsPage.waitingForCoreToStart') } as const))

// Not an agent, but every task needs it for its worktree: what core found, and how to install it.
function GitRow() {
  const git = useCore((s) => s.environment?.checks.find((check) => check.tool === 'git'))
  if (!git) return null
  const missing = git.status === 'missing'
  return (
    <SettingsRow
      label="Git"
      description={missing ? t('SettingsPage.eachTaskRunsInItsOwnWorktreeWhich') : (git.path ?? undefined)}
      control={() => (
        <span className="git-status">
          <span className="environment-pill" data-level={missing ? 'danger' : 'ok'}>{checkStatusText(git)}</span>
          {missing && (
            <span className="environment-fix">
              <code>{GIT_INSTALL_HINT()}</code>
              <CopyButton text={GIT_INSTALL_HINT()} label={t('InstalledAgentsSettings.copyCommand')} />
            </span>
          )}
        </span>
      )}
    />
  )
}

function AboutSettings() {
  const connection = useCore((s) => s.connection)
  // What runs, not what the renderer was built from: a beta build sets its own version.
  const [version, setVersion] = useState(packageJson.version)
  useEffect(() => {
    void appVersion().then((running) => { if (running) setVersion(running) })
  }, [])
  const searchPath = useCore((s) => s.environment?.searchPath)
  return (
    <>
      <UpdateSettings version={version} />
      <details className="settings-disclosure update-diagnostics">
        <summary>{t('SettingsPage.systemDiagnostics')}</summary>
        <SettingsGroup>
          <SettingsRow label={t('SettingsPage.protocolVersion')} control={() => <span className="mono">{PROTOCOL_VERSION}</span>} />
          <SettingsRow label="Helico Core" control={() => <span className="connection" data-state={connection}>
            <span className="connection-dot" aria-hidden="true" />{CONNECTION_TEXT[connection]}
          </span>} />
          <GitRow />
          {Boolean(searchPath?.length) && <SettingsRow label="PATH" description={<span className="mono settings-full-value">{searchPath?.join(' · ')}</span>}
            control={() => <CopyButton text={searchPath?.join('\n') ?? ''} label={t('CopyButton.copy')} />} />}
        </SettingsGroup>
      </details>
    </>
  )
}

type SettingsBodyProps = { tab?: string; onTabChange: (tab: string) => void }
type SettingsDestination = { id: string; title: string; keywords: readonly string[] }

type Section = SettingsDestination & {
  group: string
  description: string
  Icon: () => ReactElement
  // Its body is titled cards of its own (SettingsGroup), not rows for the page to put in one.
  grouped?: true
  tabs?: readonly SettingsDestination[]
} & ({ Body: (props: SettingsBodyProps) => ReactElement } | { source: SourceDescriptor })

const SECTIONS: readonly Section[] = localized(() => ([
  {
    id: 'appearance',
    group: t('SettingsPage.interface'),
    title: t('SettingsPage.appearance'),
    description: t('SettingsPage.colorsChatAndTerminalDisplay'),
    keywords: [t('SettingsPage.system'), t('SettingsPage.code'), t('SettingsControls.resetToDefault_1523'), t('CjkFontPicker.default')],
    tabs: APPEARANCE_TABS,
    Icon: ContrastIcon,
    Body: AppearanceSettings,
    grouped: true
  },
  {
    id: 'keyboard-shortcuts',
    group: t('SettingsPage.interface'),
    title: t('KeyboardShortcuts.title'),
    description: t('KeyboardShortcuts.description'),
    keywords: ['keyboard', 'shortcut', 'hotkey', '快捷键', '键盘', '文件栏', '终端栏', '浏览器栏', 'Ctrl', 'Command', t('KeyboardShortcuts.files'), t('KeyboardShortcuts.terminal'), t('KeyboardShortcuts.browser')],
    Icon: BoltIcon,
    Body: KeyboardShortcutSettings,
    grouped: true
  },
  {
    // A plain browser cannot offer the desktop's native notifications or request popup.
    id: 'notifications',
    group: t('SettingsPage.interface'),
    title: t('SettingsPage.notifications'),
    description: t('SettingsPage.howToNotifyYouWhenAgentsNeedYou'),
    keywords: [t('SettingsPage.notifications'), t('SettingsPage.alert'), t('SettingsPage.badge'), 'dock', t('SettingsPage.foreground'), t('chatTools.wait'), t('SettingsPage.confirm'), t('SettingsPage.finished'), t('SettingsPage.unexpectedExit'), t('SettingsPage.popup'), t('SettingsPage.card'), t('SettingsPage.top'), t('SettingsPage.approval'), t('approvalChoiceText.allow')],
    Icon: BellIcon,
    Body: NotificationSettings,
    grouped: true
  },
  {
    id: 'pet',
    group: t('SettingsPage.interface'),
    title: t('Pet.title'),
    description: t('Pet.description'),
    keywords: ['pet', 'pets', 'mascot', 'butterfly', '袖蝶', '宠物', '吉祥物', '翅膀', 'custom', 'sprite', '自定义', '素材', t('Pet.size'), t('Pet.activity')],
    Icon: SparkIcon,
    Body: PetSettings,
    grouped: true
  },
  {
    id: 'agents',
    group: t('AgentProfiles.title'),
    title: t('SettingsPage.localAgents'),
    description: t('SettingsPage.installationSignInAndDefaultsForAgentExecution'),
    keywords: [
      'agent', '本机 Agent', 'Local Agents', '编程智能体', 'coding agents', 'path', 'limitreset',
      t('ConversationList.agent'), t('SettingsPage.local'),
      t('InstalledAgentsSettings.installed'), t('AgentPicker.notInstalled'),
      t('SettingsPage.install'), t('SettingsPage.signIn'), t('SettingsPage.version'),
      t('SettingsPage.scan'), t('SettingsPage.environment'), t('SettingsPage.check'),
      t('SettingsPage.notFound'), t('RoutinesSection.enable'), t('SettingsPage.disable'),
      t('SettingsPage.usageQuota'), t('SettingsPage.quota'), t('SettingsPage.percentage'),
      t('SettingsPage.used'), t('SettingsPage.remaining'), t('SettingsPage.reset'),
      t('SettingsPage.serviceWideReset'), t('SettingsPage.announcement'),
      t('UsageAnalytics.automation'), ...AGENT_KINDS
    ],
    Icon: RobotIcon,
    Body: InstalledAgentsSettings,
    grouped: true
  },
  {
    id: 'projects',
    group: t('SettingsPage.workspace'),
    title: t('ChatMentionMenu.project'),
    description: t('SettingsPage.recentProjectsFilesCopiedIntoNewWorktreesSetup'),
    keywords: [t('ChatMentionMenu.project'), t('SettingsPage.repository'), t('ProjectPicker.recent'), t('SettingsPage.path'), t('SettingsPage.folder'), t('ProjectConfigDialog.projectConfiguration'), 'setup', 'check', 'worktree', t('CopyButton.copy'), '.env', t('SettingsPage.installDependencies'), t('SettingsPage.tests'), t('SettingsPage.review')],
    Icon: FolderIcon,
    Body: ProjectSettings
  },
  {
    id: 'support',
    group: t('ChatFontPicker.other'),
    title: t('SupportSettings.title'),
    description: t('SupportSettings.description'),
    keywords: [t('ProjectStar.title'), t('SupportSettings.share'), t('SupportSettings.copyShare'), t('SettingsPage.projectWebsite'), t('SupportSettings.feedback'), 'star', 'GitHub', 'share', 'feedback', 'support', 'issues'],
    Icon: ChatIcon,
    Body: SupportSettings,
    grouped: true
  },
  {
    id: 'about',
    group: t('ChatFontPicker.other'),
    title: t('AppUpdate.updates'),
    description: t('SettingsPage.versionsUpdatesConnectionAndGit'),
    keywords: ['about', '关于', t('SettingsPage.version'), t('AppUpdate.checkNow'), t('AppUpdate.automatic'), t('AppUpdate.prerelease'), t('SettingsPage.protocol'), t('SettingsPage.connection'), 'core', 'git', t('SettingsPage.environment')],
    Icon: ArrowUpIcon,
    Body: AboutSettings,
    grouped: true
  }
]))

// Keep the permissions id for links from scheduled runs and the setup guide.
const RUN_PERMISSIONS_SECTION: Section = localized(() => ({
  id: 'permissions',
  group: t('AgentProfiles.title'),
  title: t('SettingsPage.runAndPermissions'),
  description: t('SettingsPage.runAndPermissionsDescription'),
  keywords: [
    t('ChatCodeRun.run'), t('SettingsPage.runDescription'), t('SettingsPage.maximumConcurrentAgents'), t('SettingsPage.perAgentLimits'), t('SettingsPage.keepComputerAwake'),
    '并发', 'concurrency', 'awake', t('ChatPlan.execute'), t('GitInspector.task'), t('SettingsPage.planning'), ...AGENT_KINDS,
    t('SettingsPage.permissions'), t('SettingsPage.permissionsDescription'), 'permission', t('SettingsPage.scheduledRunPermissions'), t('SettingsPage.unattended'),
    t('OverviewView.schedules'), t('SettingsPage.access'), 'chrome', t('SettingsPage.letClaudeCodeUseYourChrome'), t('SettingsPage.letAgentsReadYourHelicoRecords'), t('SettingsPage.records'), t('SettingsPage.history')
  ],
  Icon: PulseIcon,
  Body: RunPermissionSettings,
  grouped: true
}))

// How conversations behave: suggestions, to-dos, titles, archiving, translation, the quick-task model.
const CONVERSATION_SECTION: Section = localized(() => ({
  id: 'conversation',
  group: t('SettingsPage.workspace'),
  title: t('sidebar.conversations'),
  description: t('SettingsPage.conversationDescription'),
  keywords: [
    t('SettingsPage.chat'), t('BrowserPanel.conversation'), t('SettingsPage.suggestNextStepsAfterEachTurn'),
    t('ConversationSettings.defaultPermission'), t('SettingsPage.permissions'),
    t('chatTools.toDos'), 'todo', t('ConversationList.title'), t('SettingsPage.naming'),
    t('ConversationActions.rename'), t('SettingsPage.firstTurn'), t('SettingsPage.everyTurn'),
    t('ConversationActions.archive'), t('SettingsPage.autoArchive'), t('SettingsPage.inactive'),
    t('SettingsPage.cleanup'), t('ChatContextMenu.translate'), t('SettingsPage.language'),
    t('SettingsPage.chinese'), t('SettingsPage.english'), 'english', t('SettingsPage.japanese'),
    t('SettingsPage.korean'), t('SettingsPage.autoTranslate'), t('SettingsPage.original'),
    t('SettingsPage.translation'), t('AgentModelPicker.model'), t('SettingsPage.quick'),
    t('ConversationBranches.commitMessage'), t('DiscussionView.summary'), 'haiku'
  ],
  tabs: [{ id: 'archived', title: t('ConversationSettings.archived'), keywords: [t('ArchivedConversationSettings.title'), t('ChatCommandSettings.delete'), 'archive', '归档'] }],
  Icon: ChatIcon,
  Body: ConversationSettings,
  grouped: true
}))

// On a core that keeps them: the user's own slash commands; it follows 会话.
const CHAT_COMMANDS_SECTION: Section = localized(() => ({
  id: 'chat-commands',
  group: t('SettingsPage.workspace'),
  title: t('SettingsPage.chatCommands'),
  description: t('SettingsPage.savedPromptsAvailableWithInTheComposerEdit'),
  keywords: [t('chatTools.command'), t('SettingsPage.slash'), '/', t('ChatCommandSettings.prompt'), t('RoutinesSection.templates'), t('ChatCommandSettings.pin'), 'prompt', t('SettingsPage.chat'), t('BrowserPanel.conversation'), t('SettingsPage.shortcut')],
  Icon: TerminalIcon,
  Body: ChatCommandSettings,
  grouped: true
}))

// On a core with a skills library: the Agent Skills it installs for agents; it opens 扩展.
const SKILLS_SECTION: Section = localized(() => ({
  id: 'skills',
  group: t('SettingsPage.extensions'),
  title: t('SettingsPage.skills'),
  description: t('SettingsPage.installAgentSkillsSkillMdFromGitRepositories'),
  keywords: [t('SettingsPage.skills'), 'skill', 'skills', t('SettingsPage.plugins'), 'plugin', 'obsidian', 'markdown', t('SettingsPage.install'), t('SettingsPage.update'), t('SettingsPage.rollback'), t('SettingsPage.repository'), 'git', ...AGENT_KINDS],
  Icon: BoltIcon,
  Body: SkillsSettingsSection,
  grouped: true
}))

// On a core that keeps them: the user's MCP servers, handed to agents at each start; it follows 技能.
const MCP_SECTION: Section = localized(() => ({
  id: 'mcp',
  group: t('SettingsPage.extensions'),
  title: 'MCP',
  description: t('SettingsPage.manageMcpServersShareThemWithSelectedAgents'),
  keywords: ['mcp', t('SettingsPage.servers'), 'server', t('SettingsPage.tools'), 'tool', t('SettingsPage.import'), t('SettingsPage.connection'), t('SettingsPage.tests'), 'token', t('SettingsPage.token'), t('McpSettingsSection.environmentVariables'), t('McpSettingsSection.requestHeaders'), ...AGENT_KINDS],
  Icon: PlugIcon,
  Body: McpSettingsSection,
  grouped: true
}))

const ACCOUNTS_TAB: SettingsDestination = localized(() => ({
  id: 'accounts',
  title: t('AgentAccounts.title'),
  keywords: ['account', 'login', t('AgentAccounts.signIn'), t('AgentAccounts.autoSwitch'), 'quota', 'CLAUDE_CONFIG_DIR', 'CODEX_HOME', 'claude', 'codex']
}))

// On a core that reads them: sessions the agents ran in a terminal, taken in as conversations; it follows 聊天命令.
const SESSION_IMPORT_SECTION: Section = localized(() => ({
  id: 'session-import',
  group: t('SettingsPage.workspace'),
  title: t('SettingsPage.sessionImport'),
  description: t('SettingsPage.sessionImportDescription'),
  keywords: [t('SettingsPage.sessionImport'), t('SettingsPage.import'), t('BrowserPanel.conversation'), t('SettingsPage.terminal'), 'import', 'session', 'resume', 'terminal', 'cli', ...AGENT_KINDS],
  Icon: DownloadIcon,
  Body: SessionImportSettings
}))

const MODEL_PROVIDERS_TAB: SettingsDestination = localized(() => ({
  id: 'model-providers',
  title: t('SettingsPage.modelProviders'),
  keywords: [t('SettingsPage.modelProviders'), '服务商', 'provider', 'api', 'key', t('ModelProviderSettings.plan'), 'coding plan', '火山', 'volcengine', 'ark', 'glm', '智谱', 'z.ai', 'kimi', 'minimax', 'anthropic', 'openai', ...AGENT_KINDS]
}))

function AuthenticationSettings({ tab, onTabChange }: SettingsBodyProps) {
  const accounts = useAccountsSupported()
  const providers = useModelProvidersSupported()
  const label = useId()
  const shown = providers && (!accounts || tab === 'model-providers') ? 'model-providers' : 'accounts'
  return <>
    {accounts && providers && <div className="settings-section-tabs">
      <span id={label} hidden>{t('AuthenticationPicker.label')}</span>
      <Segmented labelId={label} value={shown} onChange={onTabChange} options={[
        { value: ACCOUNTS_TAB.id, label: ACCOUNTS_TAB.title },
        { value: MODEL_PROVIDERS_TAB.id, label: MODEL_PROVIDERS_TAB.title }
      ]} />
    </div>}
    {shown === 'model-providers' ? <ModelProviderSettings /> : <AgentAccountSettings />}
  </>
}

const AUTHENTICATION_SECTION: Section = localized(() => ({
  id: 'authentication',
  group: t('AgentProfiles.title'),
  title: t('AuthenticationPicker.manage'),
  description: t('SettingsPage.authenticationDescription'),
  keywords: ['账号', '账户', 'API', '服务商', 'account', 'provider', 'authentication'],
  Icon: PersonIcon,
  Body: AuthenticationSettings,
  grouped: true
}))

// On a core that keeps a wire log: whether it does, and what it holds.
const IMAGE_GENERATION_SECTION: Section = localized(() => ({
  id: 'image-generation',
  group: t('AgentProfiles.title'),
  title: t('ImageGeneration.title'),
  description: t('ImageGeneration.description'),
  keywords: ['helico-image', 'image', '生图', '修图', 'gpt-image', 'New API'],
  Icon: SparkIcon,
  grouped: true,
  Body: ImageGenerationSettings
}))

const DEBUG_SECTION: Section = localized(() => ({
  id: 'debug',
  group: t('ChatFontPicker.other'),
  title: t('SettingsPage.debug'),
  description: t('SettingsPage.rawDataExchangedBetweenHelicoAndAgents'),
  keywords: [t('SettingsPage.debug'), 'debug', t('Inspector.rawData'), t('SettingsPage.logs'), 'log', 'stdout', 'stderr', 'stdin', 'json', t('SettingsPage.protocol'), t('SettingsPage.traffic'), 'wire'],
  Icon: BugIcon,
  Body: DebugSettings,
  grouped: true
}))

// The user's local notes, on a core that hands them to agents; it sits before the browser.
const KNOWLEDGE_SECTION: Section = localized(() => ({
  id: 'knowledge',
  group: t('SettingsPage.integrations'),
  title: t('SettingsPage.knowledgeBase'),
  description: t('SettingsPage.connectAMarkdownFolderOrObsidianVaultSo'),
  keywords: [t('SettingsPage.knowledgeBase'), 'obsidian', 'vault', t('SettingsPage.notes'), t('DiscussionView.summary'), t('SettingsPage.records'), 'markdown', t('SettingsPage.wikilinks'), t('SettingsPage.integrations')],
  Icon: BookIcon,
  Body: KnowledgeBaseSettings,
  grouped: true
}))

// The browser helico hosts for chat agents, where core offers one; it follows the task sources.
const BROWSER_SECTION: Section = localized(() => ({
  id: 'browser',
  group: t('SettingsPage.integrations'),
  title: t('BrowserSidePanel.browser'),
  description: t('SettingsPage.builtInBrowserUsedByAgents'),
  keywords: [t('BrowserSidePanel.browser'), 'chromium', t('SettingsPage.webPages'), t('chatTools.screenshot'), t('SettingsPage.install'), t('SettingsPage.panel'), t('SettingsPage.integrations')],
  Icon: GlobeIcon,
  Body: BrowserRows,
  grouped: true
}))

// How much stored images take, and sweeping those nothing refers to; on a core that sweeps them.
const STORAGE_SECTION: Section = localized(() => ({
  id: 'storage',
  group: t('ChatFontPicker.other'),
  title: t('StorageSettings.title'),
  description: t('StorageSettings.description'),
  keywords: ['storage', 'disk', 'attachments', 'images', 'clean', '存储', '空间', '附件', '图片', '清理', '磁盘'],
  Icon: ArchiveIcon,
  Body: StorageSettings,
  grouped: true
}))

const REMOTE_ACCESS_SECTION: Section = localized(() => ({
  id: 'remote-access',
  group: t('SettingsPage.integrations'),
  title: remoteAccessText().title,
  description: remoteAccessText().description,
  keywords: ['remote access', 'phone', 'Feishu', 'Lark', 'HTTPS', '手机', '飞书', '远程访问', '配对'],
  Icon: LockIcon,
  Body: MobileSettings,
  grouped: true
}))

// On a Windows build that can run its backend in WSL: this machine or a distro.
const BACKEND_LOCATION_SECTION: Section = localized(() => ({
  id: 'backend-location',
  group: t('ChatFontPicker.other'),
  title: t('BackendLocation.title'),
  description: t('BackendLocation.description'),
  keywords: ['wsl', 'wsl 2', 'linux', 'ubuntu', 'debian', 'node', 'nvm', 'distro', 'backend', '后端', '发行版', 'Windows', 'ssh', 'server', 'remote', '服务器', '远程', t('BackendLocation.local'), t('BackendLocation.choose'), t('BackendLocation.running')],
  Icon: LaptopIcon,
  Body: BackendLocationSettings
}))

const PLUGINS_SECTION: Section = localized(() => ({
  id: 'plugins',
  group: t('SettingsPage.integrations'),
  title: t('SettingsPage.plugins'),
  description: t('SettingsPage.taskSourcePluginsConfigureSignInAndFilters'),
  keywords: [t('SettingsPage.plugins'), t('SettingsPage.install'), t('SettingsPage.update'), t('PluginSettings.uninstall'), 'GitHub', 'Jira', 'Linear', '禅道', 'ZenTao', 'ZIP'],
  Icon: PuzzleIcon,
  Body: PluginSettings,
  grouped: true
}))

// One section per task source, from what its provider declares; they sit before 关于.
function sourceSections(sources: readonly SourceDescriptor[]): Section[] {
  return sources.map((source) => ({
    id: settingsSectionOf(source.provider),
    group: t('SettingsPage.integrations'),
    title: source.name,
    description: t('SettingsPage.syncIssuesAssignedToYouInToThe', { value1: source.name }),
    keywords: [source.name, source.provider, 'token', t('SettingsPage.signIn'), t('InboxEntry.inbox_1125'), 'issue', 'bug', t('SettingsPage.integrations'), ...source.settings.map((field) => field.label)],
    Icon: () => <SourceIcon provider={source.provider} />,
    source,
    grouped: true
  }))
}

type SettingsResult = { section: Section; tab?: SettingsDestination }

function matches(terms: readonly string[], needle: string): boolean {
  return terms.some((term) => messageSearchText(term).toLowerCase().includes(needle))
}

function settingsResults(sections: readonly Section[], needle: string): SettingsResult[] {
  return sections.flatMap<SettingsResult>((section) => {
    if (!needle || section.title.toLowerCase() === needle) return [{ section }]
    const tabs = section.tabs?.filter((tab) => matches([tab.title, ...tab.keywords], needle)) ?? []
    if (tabs.length) return tabs.map((tab) => ({ section, tab }))
    return matches([section.title, section.description, ...section.keywords], needle) ? [{ section }] : []
  }).sort((left, right) => {
    const rank = ({ section, tab }: SettingsResult) => {
      if ((tab?.title ?? section.title).toLowerCase() === needle) return 0
      return tab ? 1 : 2
    }
    return rank(left) - rank(right)
  })
}

export function SettingsPage() {
  useOccludesBrowser()
  const locale = useLocale((state) => state.locale)
  const sidebarWidth = usePreferences((p) => p.sidebarWidth)
  const content = useRef<HTMLElement>(null)
  const heading = useRef<HTMLHeadingElement>(null)
  const currentNav = useRef<HTMLButtonElement>(null)
  const categoryToggle = useRef<HTMLButtonElement>(null)
  const search = useRef<HTMLInputElement>(null)
  const navigationId = useId()
  const sources = useCore((s) => s.sources)
  const plugins = useCore((s) => s.rpc?.features.includes('plugins') ?? false)
  const browser = useBrowserSupported()
  const remoteAccess = useMobileSupported()
  const storage = useAttachmentSweepSupported()
  const knowledge = useKnowledgeBaseSupported()
  const skills = useSkillsSupported()
  const mcp = useMcpServersSupported()
  const sessionImport = useSessionImportSupported()
  const archive = useConversationArchiveSupported()
  const modelProviders = useModelProvidersSupported()
  const imageGeneration = useCore((s) => s.rpc?.features.includes('image-cli') ?? false)
  const accounts = useAccountsSupported()
  const chatCommands = useChatCommandsSupported()
  const wireLog = useWireLogSupported()
  const run = useRunSettingsShown()
  const permissions = usePermissionSettingsShown()
  const backendLocation = useBackendLocationShown()
  const sections = useMemo(() => {
    // Daily work comes first, then agent setup, extensions, integrations and appearance.
    // Backend maintenance and support remain at the end, with debugging last.
    return [
      { ...CONVERSATION_SECTION, tabs: archive ? CONVERSATION_SECTION.tabs : undefined },
      ...SECTIONS.filter((section) => section.id === 'projects'),
      ...(chatCommands ? [CHAT_COMMANDS_SECTION] : []),
      ...(sessionImport ? [SESSION_IMPORT_SECTION] : []),
      ...SECTIONS.filter((section) => section.id === 'agents'),
      ...(accounts || modelProviders ? [{ ...AUTHENTICATION_SECTION, tabs: [
        ...(accounts ? [ACCOUNTS_TAB] : []), ...(modelProviders ? [MODEL_PROVIDERS_TAB] : [])
      ] }] : []),
      ...(imageGeneration ? [IMAGE_GENERATION_SECTION] : []),
      ...(run || permissions ? [RUN_PERMISSIONS_SECTION] : []),
      ...(skills ? [SKILLS_SECTION] : []),
      ...(mcp ? [MCP_SECTION] : []),
      ...(plugins ? [PLUGINS_SECTION] : []),
      ...sourceSections(sources ?? []),
      ...(knowledge ? [KNOWLEDGE_SECTION] : []),
      ...(browser ? [BROWSER_SECTION] : []),
      ...(remoteAccess ? [REMOTE_ACCESS_SECTION] : []),
      ...SECTIONS.filter((section) => section.group === t('SettingsPage.interface')
        && (section.id !== 'notifications' || canNotify() || canShowRequestPopup())),
      ...(backendLocation ? [BACKEND_LOCATION_SECTION] : []),
      ...(storage ? [STORAGE_SECTION] : []),
      ...SECTIONS.filter((section) => section.id === 'about'),
      ...SECTIONS.filter((section) => section.id === 'support'),
      ...(wireLog ? [DEBUG_SECTION] : [])
    ]
  }, [sources, browser, remoteAccess, storage, knowledge, skills, mcp, sessionImport, archive, accounts, modelProviders, imageGeneration, chatCommands, wireLog, plugins, run, permissions, backendLocation, locale])
  const requestedId = useCore((state) => state.settingsSection)
  const authenticationTab = requestedId === 'accounts' || requestedId === 'model-providers' ? requestedId : undefined
  let activeId = requestedId ?? sections[0]?.id ?? ''
  if (authenticationTab) activeId = 'authentication'
  if (activeId === 'run') activeId = 'permissions'
  if (activeId === 'usage') activeId = 'agents'
  const [query, setQuery] = useState('')
  const [narrowOpen, setNarrowOpen] = useState(false)
  const [tab, setTab] = useState<{ sectionId: string; id: string } | null>(null)
  const focusHeading = useRef(false)
  useEffect(() => {
    setQuery('')
    setNarrowOpen(false)
    setTab((current) => current?.sectionId === activeId ? current : null)
  }, [activeId])
  const needle = query.trim().toLowerCase()
  const active = sections.find((section) => section.id === activeId) ?? sections[0]
  const activeTab = active?.id === 'authentication' && authenticationTab ? authenticationTab : tab?.sectionId === active?.id ? tab?.id : undefined
  const results = settingsResults(sections, needle)
  const groups = [...new Set(results.map(({ section }) => section.group))]
  const body = active && ('source' in active
    ? <SourceSettingsSection key={active.source.provider} source={active.source} />
    : <active.Body tab={activeTab} onTabChange={(id) => {
      if (active.id === 'authentication') setSettingsOpen(true, id)
      else setTab({ sectionId: active.id, id })
    }} />)

  useEffect(() => {
    content.current?.scrollTo({ top: 0 })
  }, [active?.id, activeTab])

  useEffect(() => { if (narrowOpen) search.current?.focus() }, [narrowOpen])

  useEffect(() => {
    if (!needle) currentNav.current?.scrollIntoView({ block: 'nearest' })
    if (focusHeading.current) {
      focusHeading.current = false
      heading.current?.focus({ preventScroll: true })
    }
  }, [narrowOpen, needle, active?.id])

  const closeNavigation = () => {
    setNarrowOpen(false)
    setQuery('')
    categoryToggle.current?.focus({ preventScroll: true })
  }

  const select = ({ section, tab }: SettingsResult) => {
    setSettingsOpen(true, section.id)
    setTab(tab ? { sectionId: section.id, id: tab.id } : null)
    if (narrowOpen && categoryToggle.current?.offsetWidth) closeNavigation()
    else {
      setNarrowOpen(false)
      setQuery('')
      if (active?.id === section.id) heading.current?.focus({ preventScroll: true })
      else focusHeading.current = true
    }
  }

  return (
    <div className="settings">
      <aside className="settings-nav" aria-label={t('SettingsPage.settingsCategories')} data-picker-open={narrowOpen || undefined} style={{ '--sidebar-width': `${sidebarWidth}px` }}
        onKeyDown={(event) => {
          if (event.key !== 'Escape' || event.nativeEvent.isComposing || (!narrowOpen && !query)) return
          event.preventDefault()
          event.stopPropagation()
          if (narrowOpen && categoryToggle.current?.offsetWidth) closeNavigation()
          else {
            setNarrowOpen(false)
            setQuery('')
            search.current?.focus()
          }
        }}>
        <div className="settings-nav-top">
          <h1>{t('StatusBar.settings')}</h1>
          <button type="button" className="settings-back" onClick={() => setSettingsOpen(false)}>{tr('SettingsPage.back', { value1: <ArrowLeftIcon /> })}</button>
        </div>
        <button ref={categoryToggle} type="button" className="settings-category-toggle" aria-expanded={narrowOpen} aria-controls={navigationId}
          onClick={() => narrowOpen ? closeNavigation() : setNarrowOpen(true)}>
          {active && <active.Icon />}
          <span>{active?.title ?? t('SettingsPage.settingsCategories')}</span>
          <ChevronDownIcon />
        </button>
        <div id={navigationId} className="settings-nav-picker">
          <div className="settings-search">
            <SearchIcon />
            <input
              className="input"
              ref={search}
              type="search"
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder={t('SettingsPage.searchSettings')}
              aria-label={t('SettingsPage.searchSettings')}
              onKeyDown={(event) => {
                if (event.key === 'Enter' && !event.nativeEvent.isComposing && needle && results[0]) {
                  event.preventDefault()
                  select(results[0])
                }
              }}
            />
          </div>
          <nav className="settings-groups">
            {groups.map((group) => (
              <div key={group} className="settings-group">
                <p className="settings-group-title">{group}</p>
                {results
                  .filter(({ section }) => section.group === group)
                  .map(({ section, tab }) => (
                    <button
                      key={tab ? `${section.id}/${tab.id}` : section.id}
                      ref={!needle && section.id === active?.id ? currentNav : undefined}
                      type="button"
                      className="settings-nav-item"
                      aria-current={section.id === active?.id && (!tab || tab.id === activeTab) ? 'page' : undefined}
                      onClick={() => select({ section, tab })}
                    >
                      <section.Icon />
                      <span>{section.title}{tab && <> <span className="settings-nav-separator" aria-hidden="true">›</span> {tab.title}</>}</span>
                    </button>
                  ))}
              </div>
            ))}
            {results.length === 0 && <p className="settings-search-empty" role="status">{t('SettingsPage.noSettingsFoundFor', { value1: query.trim() })}</p>}
          </nav>
        </div>
        <footer className="settings-nav-footer"><span>Helico</span><span>v{packageJson.version}</span></footer>
      </aside>

      <main className="settings-content" ref={content}>
        <div className="titlebar-drag" aria-hidden="true" />
        <div className="settings-inner" data-section={active?.id}>
          {active ? (
            <section aria-labelledby={`settings-${active.id}`}>
              <header className="settings-section-header">
                <h2 id={`settings-${active.id}`} ref={heading} tabIndex={-1}>{active.title}</h2>
                <p>{active.description}</p>
              </header>
              {active.grouped ? body : <div className="settings-card">{body}</div>}
            </section>
          ) : null}
        </div>
      </main>
    </div>
  )
}
