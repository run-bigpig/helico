import { t, tr } from '../i18n'
import { useEffect, useId, useRef, useState, type FormEvent } from 'react'
import { AGENT_KINDS, agentDescriptor, knowledgeBaseSkillRefs, skillRepositoryUrl, type RecommendedSkillRepo, type SkillRepo, type SkillSearchResult } from '@helico/protocol'
import { perform, setSettingsOpen, useCore } from '../core-store'
import { agentLabel } from '../labels'
import { Segmented, SettingsGroup } from './SettingsControls'
import { SkillActivationDialog } from './SkillActivationDialog'
import { SkillRepoSettings } from './SkillRepoSettings'
import { SettingsEmptyState } from './SettingsEmptyState'
import { LocalSkillsList } from './LocalSkillsList'
import { BoltIcon } from './icons'

// Available installation routes, after the installed library.
export type SkillAddTab = 'recommended' | 'search' | 'url'
type SkillTab = 'installed' | 'local' | 'discover'

export function skillAddTabs(options: { recommended: boolean; search: boolean }): SkillAddTab[] {
  return [...(options.recommended ? ['recommended' as const] : []), ...(options.search ? ['search' as const] : []), 'url' as const]
}

// Keep the chosen tab when it is still offered; otherwise the first one, which is the richest.
export function activeSkillAddTab(tabs: readonly SkillAddTab[], tab: SkillAddTab): SkillAddTab {
  return tabs.includes(tab) ? tab : tabs[0] ?? 'url'
}

function CatalogRow({ url, name, description, metadata, skills, installed, canManage, onManage }: {
  url: string; name: string; description?: string; metadata?: string; skills: readonly string[]
  installed?: SkillRepo; canManage: boolean; onManage: (id: string) => void
}) {
  const [busy, setBusy] = useState(false)
  const [failed, setFailed] = useState(false)
  const install = async () => {
    setBusy(true)
    setFailed(false)
    try {
      const saved = await perform((rpc) => rpc.call('skills.install', { url }))
      if (saved) onManage(saved.id)
      else setFailed(true)
    } finally { setBusy(false) }
  }
  return (
    <li className="settings-skill-repo">
      <div className="settings-management-row">
        <div className="settings-row-text">
          <div className="settings-entry-title"><strong>{name}</strong>{installed && <span className="settings-state-pill" data-state="ok">{t('InstalledAgentsSettings.installed')}</span>}</div>
          {description && <p className="settings-row-description">{description}</p>}
          <p className="settings-row-description skill-library-url"><span className="mono">{url}</span>{metadata && <> · {metadata}</>}</p>
        </div>
        <div className="settings-management-actions">
          {installed ? canManage && <button type="button" className="button" onClick={() => onManage(installed.id)}>{t('SkillsSettingsSection.configure')}</button>
            : <button type="button" className="button" disabled={busy} onClick={() => void install()}>{busy ? t('SkillsSettingsSection.installing') : t('SettingsPage.install')}</button>}
        </div>
      </div>
      {failed && <p className="settings-note warning" role="alert">{t('SkillsSettingsSection.installFailed')}</p>}
      {skills.length > 0 && <div className="settings-skill-chips">{skills.map((skill) => <span key={skill} className="settings-skill-chip">{skill}</span>)}</div>}
    </li>
  )
}

// Search skills.sh and install from its hits. The registry finds the repository; installing it
// clones and pins the whole thing, exactly like a recommendation or a hand-typed URL. Clearing
// drops the query and the hits, and ignores a search that was already in flight.
function SearchMarket({ repos, canManage, onManage }: { repos: readonly SkillRepo[]; canManage: boolean; onManage: (id: string) => void }) {
  const [query, setQuery] = useState('')
  const [searching, setSearching] = useState(false)
  const [results, setResults] = useState<SkillSearchResult[] | 'failed' | null>(null)
  const request = useRef(0)

  const search = async (event: FormEvent) => {
    event.preventDefault()
    if (searching || !query.trim()) return
    const id = ++request.current
    setSearching(true)
    setResults(null)
    try {
      const found = await perform((rpc) => rpc.call('skills.search', { query: query.trim() }))
      if (id === request.current) setResults(found ?? 'failed')
    } finally {
      if (id === request.current) setSearching(false)
    }
  }
  const clear = () => {
    request.current += 1
    setQuery('')
    setResults(null)
    setSearching(false)
  }
  const installedRepo = (result: SkillSearchResult) => repos.find((each) => skillRepositoryUrl(each.url) === skillRepositoryUrl(result.url))
  const canClear = query !== '' || results !== null

  return (
    <>
      <form className="settings-skill-install" onSubmit={(event) => void search(event)}>
        <input className="input" value={query} onChange={(event) => setQuery(event.target.value)} placeholder={t('SkillsSettingsSection.searchSkillsShPlaceholder')} aria-label={t('SkillsSettingsSection.searchTheSkillMarket')} spellCheck={false} autoComplete="off" />
        <button type="submit" className="button" disabled={searching || !query.trim()}>{searching ? t('SkillsSettingsSection.searching') : t('SkillsSettingsSection.search')}</button>
        {canClear && <button type="button" className="button" onClick={clear}>{t('SidebarSearch.clear')}</button>}
      </form>
      <p className="settings-note">{t('SkillsSettingsSection.resultsFromSkillsShInstallsTheWholeRepository')}</p>
      {results === 'failed' && <p className="settings-note warning" role="alert">{t('SkillsSettingsSection.searchFailed')}</p>}
      {Array.isArray(results) && (results.length === 0
        ? <p className="settings-empty" role="status">{t('SkillsSettingsSection.noMatchingSkillsFound')}</p>
        : <>
          <p className="settings-list-count" role="status">{t('SkillsSettingsSection.marketCount', { count: results.length })}</p>
          <ul className="settings-project-list">{results.map((result) => <CatalogRow key={result.url} url={result.url} name={result.source} skills={result.skills}
            metadata={result.installs ? t('SkillsSettingsSection.installsCount', { value1: result.installs.toLocaleString() }) : undefined}
            installed={installedRepo(result)} canManage={canManage} onManage={onManage} />)}</ul>
        </>)}
    </>
  )
}

// Agent Skills helico installs for its agents, a card each: what is installed and pinned where,
// what helico suggests that is not installed yet, and any other repository by its address.
export function SkillsSettingsSection() {
  const connected = useCore((s) => s.connection === 'connected')
  const searchSupported = useCore((s) => s.rpc?.features.includes('skills-search') ?? false)
  const managed = useCore((s) => s.rpc?.features.includes('skills-activation') ?? false)
  const localSupported = useCore((s) => s.rpc?.features.includes('skills-local') ?? false)
  const imageSkill = useCore((s) => s.rpc?.features.includes('image-cli') ?? false)
  const browserSkill = useCore((s) => s.rpc?.features.includes('browser-skill') ?? false)
  const base = useCore((s) => s.chatSettings?.knowledgeBase ?? null)
  const repos = useCore((s) => s.skillRepos)
  const [recommended, setRecommended] = useState<RecommendedSkillRepo[] | null>(null)
  const [url, setUrl] = useState('')
  const [installing, setInstalling] = useState(false)
  const [tab, setTab] = useState<SkillTab>('installed')
  const [addTab, setAddTab] = useState<SkillAddTab>('recommended')
  const [installFailed, setInstallFailed] = useState(false)
  const [managing, setManaging] = useState<string | null>(null)
  const [filter, setFilter] = useState('')
  const tabLabelId = useId()
  const discoveryLabelId = useId()
  const onManage = (id: string) => { setTab('installed'); if (managed) setManaging(id) }

  useEffect(() => {
    if (connected) void perform((rpc) => rpc.call('skills.recommended', {})).then((found) => setRecommended(found ?? []))
  }, [connected])

  const install = async (event: FormEvent) => {
    event.preventDefault()
    if (installing || !url.trim()) return
    const existing = repos.find((repo) => skillRepositoryUrl(repo.url) === skillRepositoryUrl(url.trim()))
    if (existing) { onManage(existing.id); setUrl(''); return }
    setInstalling(true)
    setInstallFailed(false)
    try {
      const saved = await perform((rpc) => rpc.call('skills.install', { url: url.trim() }))
      if (saved) { setUrl(''); onManage(saved.id) }
      else setInstallFailed(true)
    } finally {
      setInstalling(false)
    }
  }

  if (!connected) return <p className="settings-empty">{t('ChatCommandSettings.connectToHelicoCoreToView')}</p>
  // Which agents take a bundle is the descriptors' to say.
  const takers = AGENT_KINDS.filter((kind) => agentDescriptor(kind).capabilities.skills).map(agentLabel)
  const others = AGENT_KINDS.filter((kind) => !agentDescriptor(kind).capabilities.skills).map(agentLabel)
  const suggested = recommended ?? []
  const tabs = skillAddTabs({ recommended: suggested.length > 0, search: searchSupported })
  const active = tab === 'local' && !localSupported ? 'installed' : tab
  const discovery = activeSkillAddTab(tabs, addTab)
  const current = repos.find((repo) => repo.id === managing)
  const fallback = knowledgeBaseSkillRefs(base)
  const systemSkills = [
    { name: 'helico-browser', title: t('BrowserSidePanel.browser'), available: browserSkill, description: t('SkillsSettingsSection.browserSkillDescription'), settings: 'browser' as const, action: t('SkillsSettingsSection.configureBrowserSkill') },
    { name: 'helico-image', title: t('ImageGeneration.title'), available: imageSkill, description: t('SkillsSettingsSection.imageSkillDescription'), settings: 'image-generation' as const, action: t('SkillsSettingsSection.configureImageSkill') }
  ].filter((skill) => skill.available)
  const installedCount = repos.length + systemSkills.length
  const installedLabel = installedCount > 0 ? t('SkillsSettingsSection.installed', { value1: installedCount }) : t('InstalledAgentsSettings.installed')
  const needle = filter.trim().toLocaleLowerCase()
  const matches = (value?: string) => value?.toLocaleLowerCase().includes(needle)
  const systemSkillLabel = t('SkillsSettingsSection.systemSkill')
  const visibleSystemSkills = systemSkills.filter((skill) => [skill.name, skill.title, skill.description, systemSkillLabel].some(matches))
  const visible = repos.filter((repo) => [repo.plugin?.name, repo.id, repo.url, ...repo.skills.flatMap((skill) => [skill.name, skill.description])].some(matches))
  const visibleCount = visible.length + visibleSystemSkills.length
  const tabOptions = tabs.map((value) => ({
    value,
    label: value === 'recommended' ? t('AgentPicker.recommended') : value === 'search' ? t('SkillsSettingsSection.searchTheSkillMarket') : t('SkillsSettingsSection.installFromAnotherRepository')
  }))
  const discoveryLabel = tabOptions.length === 1 ? tabOptions[0]!.label : t('SkillsSettingsSection.getSkills')
  return (
    <div className="skills-library">
      <div className="settings-skill-tabs">
        <span id={tabLabelId} hidden>{t('SkillsSettingsSection.skills')}</span>
        <Segmented<SkillTab> labelId={tabLabelId} value={active} options={[{ value: 'installed', label: installedLabel }, ...(localSupported ? [{ value: 'local' as const, label: t('SkillsSettingsSection.localTab') }] : []), { value: 'discover', label: discoveryLabel }]} onChange={setTab} />
      </div>
      <div hidden={active !== 'installed'}>
      <SettingsGroup>
        {installedCount === 0 ? <SettingsEmptyState icon={<BoltIcon />} title={t('SkillsSettingsSection.emptyTitle')} actions={<button type="button" className="button primary" onClick={() => setTab('discover')}>{discoveryLabel}</button>}>
          {t('SkillsSettingsSection.emptyHint')}
        </SettingsEmptyState> : (
          <>
          <div className="settings-list-toolbar"><input className="input" type="search" value={filter} onChange={(event) => setFilter(event.target.value)} placeholder={t('SkillsSettingsSection.filterInstalled')} aria-label={t('SkillsSettingsSection.filterInstalled')} /></div>
          {needle && <p className="settings-list-count" role="status">{t('SkillsSettingsSection.filteredCount', { count: visibleCount, total: installedCount })}</p>}
          <ul className="settings-project-list">
            {visibleSystemSkills.map((skill) => <li key={skill.name} className="settings-skill-repo">
              <div className="skill-library-overview">
                <div className="settings-row-text">
                  <div className="settings-entry-title"><strong>{skill.name}</strong><span className="settings-state-pill">{systemSkillLabel}</span></div>
                  <p className="settings-row-description">{skill.description}</p>
                </div>
                <button type="button" className="button" onClick={() => setSettingsOpen(true, skill.settings)}>{skill.action}</button>
              </div>
            </li>)}
            {visible.map((repo) => <SkillRepoSettings key={repo.id} repo={repo} managed={managed} fallback={fallback} onConfigure={() => onManage(repo.id)} />)}
          </ul>
          {visibleCount === 0 && <div className="settings-filter-empty"><p>{t('SkillsSettingsSection.noMatchingSkillsFound')}</p><button type="button" className="button ghost" onClick={() => setFilter('')}>{t('SidebarSearch.clear')}</button></div>}
          </>
        )}
      </SettingsGroup>
      </div>
      {active === 'local' && <SettingsGroup><LocalSkillsList repos={repos} fallback={fallback} /></SettingsGroup>}
      <div hidden={active !== 'discover'}>
      {active === 'discover' && tabOptions.length > 1 && <div className="settings-section-tabs skill-discovery-tabs">
        <span id={discoveryLabelId} hidden>{t('SkillsSettingsSection.getSkills')}</span>
        <Segmented labelId={discoveryLabelId} value={discovery} options={tabOptions} onChange={setAddTab} />
      </div>}
      <SettingsGroup>
        {discovery === 'recommended' && (
          <ul className="settings-project-list">
            {suggested.map((repo) => <CatalogRow key={repo.url} url={repo.url} name={repo.name} description={repo.description} metadata={repo.license} skills={repo.skills} installed={repos.find((each) => skillRepositoryUrl(each.url) === skillRepositoryUrl(repo.url))} canManage={managed} onManage={onManage} />)}
          </ul>
        )}
        {searchSupported && <div hidden={discovery !== 'search'}><SearchMarket repos={repos} canManage={managed} onManage={onManage} /></div>}
        {discovery === 'url' && (
          <>
            <form className="settings-skill-install" onSubmit={(event) => void install(event)}>
              <input className="input mono" value={url} onChange={(event) => { setUrl(event.target.value); setInstallFailed(false) }} placeholder="https://github.com/<owner>/<repo>" aria-label={t('SkillsSettingsSection.repositoryUrl')} spellCheck={false} autoComplete="off" />
              <button type="submit" className="button" disabled={installing || !url.trim()}>{installing ? t('SkillsSettingsSection.installing') : t('SettingsPage.install')}</button>
            </form>
            <p className="settings-note">{t('SkillsSettingsSection.onlyHttpsUrlsTheRepositoryMustContainSkills')}</p>
            {installFailed && <p className="settings-note warning" role="alert">{t('SkillsSettingsSection.installFailed')}</p>}
          </>
        )}
        <p className="settings-note">{t('SkillsSettingsSection.installSafety')}</p>
      </SettingsGroup>
      </div>
      <details className="settings-disclosure"><summary>{t('SkillsSettingsSection.activationHelp')}</summary>
        <p className="settings-note">{tr('SkillsSettingsSection.pinnedToTheInstalledCommitPreviewChangesBefore', { value1: [takers.length > 0 && t('SkillsSettingsSection.supported', { value1: takers.join('、') }), others.length > 0 && t('SkillsSettingsSection.notSupportedYet', { value1: others.join('、') })].filter(Boolean).join('；') })}</p>
      </details>
      {managed && current && <SkillActivationDialog key={current.id} repo={current} repos={repos} fallback={fallback} onClose={() => setManaging(null)} onManage={setManaging} />}
    </div>
  )
}
