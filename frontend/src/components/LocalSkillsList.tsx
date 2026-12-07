import { useEffect, useState } from 'react'
import { activatedSkillNames, agentDescriptor, AGENT_KINDS, type AgentKind, type LocalSkillFolder, type SkillRef, type SkillRepo } from '@helico/protocol'
import { perform } from '../core-store'
import { t } from '../i18n'
import { agentLabel } from '../labels'

// Which of helico's skills each agent is given, by name: a skill of the user's own by the same name
// reaches that agent twice.
export function helicoSkillAgents(repos: readonly SkillRepo[], fallback: readonly SkillRef[]): Map<string, Set<AgentKind>> {
  const takers = AGENT_KINDS.filter((kind) => agentDescriptor(kind).capabilities.skills)
  const byName = new Map<string, Set<AgentKind>>()
  for (const repo of repos) {
    const agents = (repo.activation?.agents ?? takers).filter((agent) => takers.includes(agent))
    for (const name of activatedSkillNames(repo, fallback)) {
      const known = byName.get(name) ?? new Set<AgentKind>()
      for (const agent of agents) known.add(agent)
      byName.set(name, known)
    }
  }
  return byName
}

// The skills agents load by themselves from the user's own folders: read here, changed by the user
// in those folders, as helico never touches them.
export function LocalSkillsList({ repos, fallback }: { repos: readonly SkillRepo[]; fallback: readonly SkillRef[] }) {
  const [folders, setFolders] = useState<LocalSkillFolder[] | null>(null)
  const [loading, setLoading] = useState(true)
  const [failed, setFailed] = useState(false)
  const load = async () => {
    setLoading(true)
    setFailed(false)
    const found = await perform((rpc) => rpc.call('skills.local', {}))
    if (found) setFolders(found)
    else setFailed(true)
    setLoading(false)
  }
  useEffect(() => { void load() }, [])


  const helico = helicoSkillAgents(repos, fallback)
  const total = (folders ?? []).reduce((sum, folder) => sum + folder.skills.length, 0)
  const twiceFor = (folder: LocalSkillFolder, name: string) => folder.agents.filter((agent) => helico.get(name)?.has(agent))
  return (
    <>
      <div className="settings-list-toolbar local-skills-toolbar">
        <p className="settings-note">{t('SkillsSettingsSection.localIntro')}</p>
        <button type="button" className="button" disabled={loading} onClick={() => void load()}>{t('SkillsSettingsSection.localRefresh')}</button>
      </div>
      {loading && <p className="settings-note" role="status">{t('SkillsSettingsSection.localLoading')}</p>}
      {failed && <p className="settings-note warning" role="alert">{t('SkillsSettingsSection.localScanFailed')}</p>}
      {folders && total === 0 && <p className="settings-note">{t('SkillsSettingsSection.localEmpty')}</p>}
      <ul className="settings-project-list">
        {folders?.map((folder) => (
          <li key={folder.dir} className="settings-skill-repo">
            <details className="settings-entry-details local-skill-directory">
              <summary>
                <span className="mono">{folder.dir}</span>
                <span className="settings-state-pill">{t('SkillsSettingsSection.localCount', { count: folder.skills.length })}</span>
                <span className="settings-row-description">{t('SkillsSettingsSection.localLoadedBy', { value1: folder.agents.map(agentLabel).join('、') })}</span>
              </summary>
            <div className="settings-skill-chips">
              {folder.skills.map((skill) => <span key={skill.dir} className={`settings-skill-chip${twiceFor(folder, skill.name).length ? ' problem' : ''}`} title={skill.description || skill.dir}>{skill.name}</span>)}
            </div>
            {folder.skills.length === 0 && <p className="settings-note">{t('SkillsSettingsSection.localFolderEmpty')}</p>}
            {folder.skills.filter((skill) => twiceFor(folder, skill.name).length > 0).map((skill) => (
              <p key={skill.dir} className="settings-note warning">{t('SkillsSettingsSection.localSameName', { value1: skill.name, value2: twiceFor(folder, skill.name).map(agentLabel).join('、') })}</p>
            ))}
            </details>
          </li>
        ))}
      </ul>
    </>
  )
}
