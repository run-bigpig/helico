import { AutoInvestigationSummary, AutoInvestigationHistory, autoInvestigationStatus, autoInvestigationReason } from './AutoInvestigationSettings'
import { SourceCommentBadge } from './SourceUpdatesPanel'
import { getLocale, t, tr } from '../i18n'
import { useEffect, useId, useRef, useState, type ReactNode } from 'react'
import type { SourceInbox, SourceInboxFilters, SourceIssue, Task } from '@helico/protocol'
import { openConversationDraft, perform, selectConversation, selectTask, setInboxOpen, setInboxTab, setSettingsOpen, useCore, useSourceInvestigateSupported } from '../core-store'
import { defaultAgent } from '../default-agent'
import { sourceProblemText } from '../labels'
import { activeInboxes, inboxKey, inboxTab, investigationProjects, type ActiveInbox } from '../source-inboxes'
import { CloseIcon, GearIcon, InboxIcon, RefreshIcon } from './icons'
import { InboxIssueDetail } from './InboxIssueDetail'
import { ChatPicker } from './ChatPicker'

const clock = (ms: number) =>
  new Date(ms).toLocaleTimeString(getLocale(), { hour: '2-digit', minute: '2-digit', hour12: false })

function updatedOn(ms: number): string {
  const date = new Date(ms)
  const day = t('SourceInboxView.monthAndDay', { value1: date.getMonth() + 1, value2: date.getDate() })
  return date.getFullYear() === new Date().getFullYear() ? day : t('SourceInboxView._1782', { value1: date.getFullYear(), day: day })
}

export const settingsSectionOf = (provider: string) => `source-${provider}`

type InboxFilters = { project: string; status: string; priority: string }
const defaultFilters: InboxFilters = { project: '', status: '', priority: '' }
const statusLabels = {
  todo: 'SourceInboxView.statusTodo',
  doing: 'SourceInboxView.statusDoing',
  done: 'ChatTodos.completed',
  unknown: 'SourceInboxView.statusUnknown'
} as const satisfies Record<SourceIssue['statusCategory'], string>

function assigneeLabel(assignee: NonNullable<SourceIssue['assignee']>): string {
  return assignee.name || t(assignee.id ? 'SourceInboxView.unknownAssignee' : 'SourceInboxView.unassigned')
}

function matchesFilters(issue: SourceIssue, filters: InboxFilters): boolean {
  return (!filters.status || filters.status === issue.statusCategory) &&
    (!filters.project || filters.project === issue.project?.id) &&
    (!filters.priority || filters.priority === issue.priority)
}

function InboxFilterBar({ issues, configuredProjects, available, filters, onChange, count }: {
  available: SourceInboxFilters
  issues: SourceIssue[]
  configuredProjects: SourceInbox['projects']
  filters: InboxFilters
  onChange: (filters: InboxFilters) => void
  count: number
}) {
  const priorities = [...new Set(issues.flatMap(({ priority }) => priority ? [priority] : []))].sort((a, b) => a.localeCompare(b, getLocale(), { numeric: true }))
  const projects = new Map<string, string>()
  for (const project of configuredProjects ?? issues.flatMap(({ project }) => project ? [project] : [])) {
    if (project.name || !projects.has(project.id)) projects.set(project.id, project.name || project.id)
  }
  const projectOptions = [...projects].sort(([idA, a], [idB, b]) => a.localeCompare(b, getLocale()) || idA.localeCompare(idB))
  const projectLabelCounts = new Map<string, number>()
  for (const label of projects.values()) projectLabelCounts.set(label, (projectLabelCounts.get(label) ?? 0) + 1)
  const fields = [
    {
      key: 'project', enabled: available.project, label: t('SourceInboxView.filterProject'), all: t('SourceInboxView.allProjects'),
      options: projectOptions.map(([value, label]) => ({ value, label: projectLabelCounts.get(label) === 1 ? label : `${label} (${value})` })),
      missing: t('SourceInboxView.previousProject'),
      search: projectOptions.length > 8 ? { label: t('SourceInboxView.searchProjects'), empty: t('SourceLoginDialog.noOptions') } : undefined
    },
    {
      key: 'status', enabled: available.status?.length, label: t('SourceInboxView.filterStatus'), all: t('SourceInboxView.allStatuses'),
      options: (available.status ?? []).map((value) => ({ value, label: t(statusLabels[value]) })),
      missing: filters.status
    },
    {
      key: 'priority', enabled: available.priority, label: t('SourceInboxView.filterPriority'), all: t('SourceInboxView.allPriorities'),
      options: priorities.map((value) => ({ value, label: value })), missing: filters.priority
    }
  ] as const
  return (
    <div className="inbox-filters">
      {fields.map(({ key, enabled, label, all, options, missing, ...settings }) => {
        if (!enabled) return null
        const value = filters[key]
        const choices = [{ value: '', label: all }, ...options]
        if (value && !options.some((option) => option.value === value)) choices.push({ value, label: missing })
        return (
          <div key={key} className="inbox-filter-field">
            <span>{label}</span>
            <ChatPicker label={label} value={value} placeholder={all} options={choices}
              disabled={choices.length === 1} size="field" menuMinWidth={216} placement="below" title={choices.find((option) => option.value === value)?.label} {...settings}
              onChange={(next) => onChange({ ...filters, [key]: next })} />
          </div>
        )
      })}
      <span className="inbox-filter-count muted" role="status">{t('SourceInboxView.filteredCount', { count })}</span>
    </div>
  )
}

function IssueRow({ issue, name, busy, investigating = false, selected = false, panelId, onView, children }: { issue: SourceIssue; name: string; busy: boolean; investigating?: boolean; selected?: boolean; panelId?: string; onView?: (trigger: HTMLButtonElement) => void; children: ReactNode }) {
  return (
    <li className="inbox-row" aria-busy={busy || undefined} data-selected={selected || undefined}>
      <div className="inbox-row-text">
        <div className="inbox-row-meta">
          <a className="inbox-key" href={issue.url} target="_blank" rel="noreferrer" data-tooltip={t('SourceInboxView.openIn', { name: name })} data-tooltip-align="start">
            {issue.key}
          </a>
          {issue.project?.name && <span>{issue.project.name}</span>}
          {issue.priority && <span className="inbox-priority">{issue.priority}</span>}
          {issue.type && <span>{issue.type}</span>}
          <span className="inbox-status" data-category={issue.statusCategory}>
            {issue.status}
          </span>
          {issue.assignee && <span className="inbox-assignee">{t('SourceInboxView.assignee')} <strong>{assigneeLabel(issue.assignee)}</strong></span>}
          {issue.dueAt !== undefined && <span>{t('SourceInboxView.dueOn', { date: updatedOn(issue.dueAt) })}</span>}
          {issue.updatedAt !== null && <span>{tr('SourceInboxView.updated', { value1: updatedOn(issue.updatedAt) })}</span>}
          {issue.conversationId && <SourceCommentBadge target={{ kind: 'conversation', id: issue.conversationId }} />}
          {issue.autoInvestigation && <span className="inbox-investigating" data-auto-state={issue.autoInvestigation.status} title={autoInvestigationReason(issue.autoInvestigation.reason, issue.autoInvestigation.message) ?? undefined}>{autoInvestigationStatus(issue.autoInvestigation.status)}</span>}
          {investigating && !issue.autoInvestigation && <span className="inbox-investigating">{t('SourceInboxView.investigating')}</span>}
        </div>
        {onView ? <button type="button" className="inbox-row-title inbox-row-view-title" aria-expanded={selected} aria-controls={panelId} onClick={(event) => onView(event.currentTarget)}>{issue.title}</button> : <div className="inbox-row-title">{issue.title}</div>}
      </div>
      <div className="inbox-row-actions">
        {onView && <button type="button" className="button inbox-view" aria-expanded={selected} aria-controls={panelId} onClick={(event) => onView(event.currentTarget)}>{t('InboxIssueDetail.view')}</button>}
        {children}
      </div>
    </li>
  )
}

// One tab per inbox. What waits behind the others is out of sight, so each tab carries its count
// and whether its last sync failed.
function InboxTabs({ active, selected }: { active: readonly ActiveInbox[]; selected: string }) {
  return (
    <div className="inbox-tabs" role="tablist" aria-label={t('SourceInboxView.taskSources')}>
      {active.map(({ key, inbox, name }) => (
        <button key={key} type="button" role="tab" aria-selected={key === selected} onClick={() => setInboxTab(key)}>
          {name}
          {inbox.problem && <span className="inbox-tab-alert" role="img" aria-label={t('SourceInboxView.syncFailed')} />}
          {inbox.items.length > 0 && <span className="count">{inbox.items.length}</span>}
        </button>
      ))}
    </div>
  )
}

// One source instance's share of the inbox; each issue becomes a task, is looked into in a
// conversation first, or is set aside. Under tabs, the tabs take the place of its name.
function InboxSection({
  inbox,
  name,
  availableFilters,
  tabs,
  onImported
}: {
  inbox: SourceInbox
  name: string
  availableFilters?: SourceInboxFilters
  tabs?: ReactNode
  onImported: (task: Task) => void
}) {
  const tasks = useCore((s) => s.tasks)
  const conversations = useCore((s) => s.conversations)
  const investigateSupported = useSourceInvestigateSupported()
  const previewSupported = useCore((s) => s.rpc?.features.includes('source-issue-preview') ?? false)
  const [busyKey, setBusyKey] = useState<string | null>(null)
  const [history, setHistory] = useState(false)
  const [showDismissed, setShowDismissed] = useState(false)
  const [selectedFilters, setFilters] = useState(defaultFilters)
  const [selectedKey, setSelectedKey] = useState<string | null>(null)
  const [modal, setModal] = useState(false)
  const layout = useRef<HTMLDivElement>(null)
  const trigger = useRef<HTMLButtonElement | null>(null)
  const panelId = useId()
  const filterable = Boolean(availableFilters?.project || availableFilters?.priority || availableFilters?.status?.length)
  const filters = {
    project: availableFilters?.project ? selectedFilters.project : '',
    status: availableFilters?.status?.some((category) => category === selectedFilters.status) ? selectedFilters.status : '',
    priority: availableFilters?.priority ? selectedFilters.priority : ''
  }
  const filterIssues = filterable ? [...inbox.items, ...inbox.dismissed] : []
  const items = filterable ? inbox.items.filter((issue) => matchesFilters(issue, filters)) : inbox.items
  const dismissed = filterable ? inbox.dismissed.filter((issue) => matchesFilters(issue, filters)) : inbox.dismissed
  const visibleIssues = [...items, ...(showDismissed ? dismissed : [])]
  const selectedIndex = visibleIssues.findIndex((issue) => issue.key === selectedKey)
  const selectedIssue = visibleIssues[selectedIndex]
  useEffect(() => {
    const element = layout.current
    if (!element) return
    const measure = () => setModal(element.clientWidth < 960)
    measure()
    const observer = new ResizeObserver(measure)
    observer.observe(element)
    return () => observer.disconnect()
  }, [])
  useEffect(() => {
    if (selectedKey && (!selectedIssue || !previewSupported)) setSelectedKey(null)
  }, [selectedKey, selectedIssue, previewSupported])
  const view = (issue: SourceIssue, button: HTMLButtonElement) => { trigger.current = button; setSelectedKey(issue.key) }
  const close = () => { setSelectedKey(null); trigger.current?.focus({ preventScroll: true }) }
  const target = { provider: inbox.provider, instance: inbox.instance }

  const act = async (key: string, action: () => Promise<unknown>) => {
    setBusyKey(key)
    await action()
    setBusyKey(null)
  }
  const importIssue = (key: string) =>
    act(key, async () => {
      const task = await perform((rpc) => rpc.call('sources.import', { ...target, key, agent: defaultAgent(tasks, conversations) }))
      if (task) {
        setSelectedKey((selected) => selected === key ? null : selected)
        onImported(task)
      }
    })
  // The new-conversation page, with the issue on it: the agent, projects and mode are picked there.
  const investigate = (issue: SourceIssue) => openConversationDraft(investigationProjects(inboxKey(inbox)),
    { provider: inbox.provider, instance: inbox.instance, key: issue.key, title: issue.title, url: issue.url, source: name })
  // The conversation looking into it, while it is still here to open.
  const lookedInto = (issue: SourceIssue) => (issue.conversationId && conversations[issue.conversationId] ? issue.conversationId : null)
  const dismiss = (key: string) => act(key, () => perform((rpc) => rpc.call('sources.dismiss', { ...target, key })))
  const restore = (key: string) => act(key, () => perform((rpc) => rpc.call('sources.restore', { ...target, key })))
  const refresh = () => void perform((rpc) => rpc.call('sources.refresh', target))
  const openSettings = () => setSettingsOpen(true, settingsSectionOf(inbox.provider))
  const selectedConversationId = selectedIssue ? lookedInto(selectedIssue) : null
  const previousIssue = visibleIssues[selectedIndex - 1]
  const nextIssue = visibleIssues[selectedIndex + 1]

  return (
    <section className="inbox-section" data-preview={previewSupported || undefined} aria-label={t('SourceInboxView.inbox', { name: name })}>
      <div ref={layout} className="inbox-layout" data-detail={Boolean(selectedIssue) || undefined} data-modal={modal || undefined}>
        <div className="inbox-issue-list-pane">
          <header className="inbox-section-header">
            {tabs ?? (
              <>
                <h3>{name}</h3>
                {!filterable && <span className="muted">{tr('SourceInboxView.pending', { value1: inbox.items.length })}</span>}
              </>
            )}
            <div className="toolbar">
              <span className="muted inbox-synced">
                {inbox.refreshing ? t('SourceInboxView.syncing') : inbox.refreshedAt !== null ? t('SourceInboxView.sync', { value1: clock(inbox.refreshedAt) }) : ''}
              </span>
              <button type="button" className="tool-button" aria-label={t('SourceInboxView.syncNow')} data-tooltip={t('SourceInboxView.syncNow')} aria-busy={inbox.refreshing || undefined} onClick={refresh}>
                <RefreshIcon />
              </button>
              <button type="button" className="tool-button" aria-label={t('SourceInboxView.settings', { name: name })} data-tooltip={t('SourceInboxView.settings', { name: name })} onClick={openSettings}>
                <GearIcon />
              </button>
            </div>
          </header>
          {filterable && availableFilters && <InboxFilterBar available={availableFilters} issues={filterIssues} configuredProjects={inbox.projects} filters={filters} onChange={setFilters} count={items.length} />}

          <div className="inbox-section-body" role={tabs ? 'tabpanel' : undefined}>
            {inbox.autoInvestigation?.config.enabled && <div className="inbox-auto-summary"><AutoInvestigationSummary info={inbox.autoInvestigation} /><button type="button" className="link-button" onClick={() => setHistory(true)}>{t('AutoInvestigation.history')}</button></div>}
            {inbox.problem && (
              <p className="inbox-error" role="alert">{tr('SourceInboxView.syncFailed_1794', { value1: sourceProblemText(inbox.problem), value2: <button type="button" className="link-button" onClick={openSettings}>{t('SourceInboxView.checkSettings')}</button> })}</p>
            )}

            {items.length > 0 ? (
              <ul className="inbox-list">
                {items.map((issue) => {
                  const conversationId = lookedInto(issue)
                  return (
                    <IssueRow key={issue.key} issue={issue} name={name} busy={busyKey === issue.key} investigating={conversationId !== null} selected={selectedKey === issue.key} panelId={panelId} onView={previewSupported ? (button) => view(issue, button) : undefined}>
                      {conversationId && (
                        <button type="button" className={previewSupported ? 'button' : 'button primary'} onClick={() => selectConversation(conversationId)}>{t('SourceInboxView.viewConversation')}</button>
                      )}
                      <button type="button" className={conversationId || previewSupported ? 'button' : 'button primary'} disabled={busyKey !== null} onClick={() => void importIssue(issue.key)}>{t('SourceInboxView.importTask')}</button>
                      {investigateSupported && !conversationId && (
                        <button type="button" className="button" disabled={busyKey !== null} data-tooltip={t('SourceInboxView.openAReadOnlyConversationToInvestigateFix')} onClick={() => investigate(issue)}>{t('SourceInboxView.investigateInChat')}</button>
                      )}
                      <button type="button" className="button ghost" disabled={busyKey !== null} onClick={() => void dismiss(issue.key)}>{t('SourceInboxView.dismiss')}</button>
                    </IssueRow>
                  )
                })}
              </ul>
            ) : (
              <p className="inbox-empty">
                {inbox.items.length > 0
                  ? t('SourceInboxView.noMatchingIssues')
                  : inbox.refreshedAt !== null
                  ? t('SourceInboxView.noNewIssuesAllMatchingIssuesHaveBeen')
                  : inbox.problem
                    ? t('SourceInboxView.issuesAppearHereAfterASuccessfulSync')
                    : t('SourceInboxView.runningFirstSync')}
              </p>
            )}

            {dismissed.length > 0 && (
              <div className="inbox-dismissed">
                <button type="button" className="link-button" aria-expanded={showDismissed} onClick={() => setShowDismissed(!showDismissed)}>{tr('SourceInboxView.dismissed', { value1: showDismissed ? t('ChatPlan.collapse') : t('EnvironmentNotice.view'), value2: dismissed.length })}</button>
                {showDismissed && (
                  <ul className="inbox-list">
                    {dismissed.map((issue) => (
                      <IssueRow key={issue.key} issue={issue} name={name} busy={busyKey === issue.key} selected={selectedKey === issue.key} panelId={panelId} onView={previewSupported ? (button) => view(issue, button) : undefined}>
                        <button type="button" className="button" disabled={busyKey !== null} onClick={() => void restore(issue.key)}>{t('SourceInboxView.restore')}</button>
                      </IssueRow>
                    ))}
                  </ul>
                )}
              </div>
            )}
          </div>
        </div>
        {selectedIssue && previewSupported && <InboxIssueDetail key={selectedIssue.key} {...target} name={name} issue={selectedIssue} modal={modal} panelId={panelId} onClose={close}
          onPrevious={previousIssue ? () => setSelectedKey(previousIssue.key) : undefined}
          onNext={nextIssue ? () => setSelectedKey(nextIssue.key) : undefined}
        >
          {inbox.dismissed.some((issue) => issue.key === selectedIssue.key)
            ? <button type="button" className="button" disabled={busyKey !== null} onClick={() => void restore(selectedIssue.key)}>{t('SourceInboxView.restore')}</button>
            : <>
              <span className="inbox-issue-footer-hint">{t('InboxIssueDetail.footerHint')}</span>
              <button type="button" className="button" disabled={busyKey !== null} onClick={() => void importIssue(selectedIssue.key)}>{t('SourceInboxView.importTask')}</button>
              {selectedConversationId
                ? <button type="button" className="button primary" onClick={() => selectConversation(selectedConversationId)}>{t('SourceInboxView.viewConversation')}</button>
                : investigateSupported && <button type="button" className="button primary" disabled={busyKey !== null} onClick={() => investigate(selectedIssue)}>{t('SourceInboxView.investigateInChat')}</button>}
            </>}
        </InboxIssueDetail>}
      </div>
      {history && <AutoInvestigationHistory provider={inbox.provider} instance={inbox.instance} onClose={() => setHistory(false)} />}
    </section>
  )
}

// Every task source that is set up and signed in: one section, or a tab each once there are two.
// A page of its own, opened from the sidebar, so it closes as the overview does.
function InboxHeader() {
  return (
    <header className="worktrees-header">
      <div className="worktrees-heading">
        <h2>{t('InboxEntry.inbox_1125')}</h2>
        <p className="muted">{t('SourceInboxView.issuesSyncedFromTaskSourcesImportAsTasks')}</p>
      </div>
      <button type="button" className="tool-button" aria-label={t('BackdropPicker.close')} data-tooltip={t('BackdropPicker.close')} onClick={() => setInboxOpen(false)}>
        <CloseIcon />
      </button>
    </header>
  )
}

export function SourceInboxView() {
  const sources = useCore((s) => s.sources)
  const inboxes = useCore((s) => s.inboxes)
  const wanted = useCore((s) => s.inboxTab)
  const pluginsSupported = useCore((s) => s.rpc?.features.includes('plugins') ?? false)
  const [imported, setImported] = useState<Task | null>(null)
  const active = activeInboxes(sources, inboxes)
  const tabbed = active.length > 1
  const selected = tabbed ? inboxTab(active, wanted) : null

  // Pin the tab once it is shown, so importing its last issue does not switch to another source.
  useEffect(() => {
    if (selected !== null && selected !== wanted) {
      setInboxTab(selected)
    }
  }, [selected, wanted])

  if (active.length === 0) {
    const first = sources?.[0]
    const installSource = !first && pluginsSupported
    return (
      <section className="worktrees-page inbox-page" aria-label={t('InboxEntry.inbox_1125')}>
        <InboxHeader />
        <div className="inbox-setup">
          <InboxIcon />
          <p>{installSource ? t('SourceInboxView.installASourcePluginFirst') : t('SourceInboxView.noTaskSourceConnectedConfigureASiteAnd')}</p>
          <button type="button" className="button primary" onClick={() => setSettingsOpen(true, first ? settingsSectionOf(first.provider) : installSource ? 'plugins' : null)}>{installSource ? t('PluginSettings.installPlugin') : t('SourceInboxView.goToSettings')}</button>
        </div>
      </section>
    )
  }

  return (
    <section className="worktrees-page inbox-page" aria-label={t('InboxEntry.inbox_1125')}>
      <InboxHeader />
      {imported && (
        <p className="restore-bar" role="status">{tr('SourceInboxView.importedAsTaskChooseItsProjectsNext', { value1: imported.title, value2: <button type="button" className="link-button" onClick={() => selectTask(imported.id)}>{t('SourceInboxView.openTask')}</button> })}</p>
      )}
      {active
        .filter((entry) => !tabbed || entry.key === selected)
        .map(({ key, inbox, name, inboxFilters }) => (
          <InboxSection
            key={key}
            inbox={inbox}
            name={name}
            availableFilters={inboxFilters}
            tabs={selected !== null ? <InboxTabs active={active} selected={selected} /> : undefined}
            onImported={setImported}
          />
        ))}
    </section>
  )
}
