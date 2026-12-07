import { useId, useRef } from 'react'
import { AGENT_PROFILE_TEMPLATES, type AgentProfileTemplate } from '../agent-profile-templates'
import { useOccludesBrowser } from '../browser-occlusion'
import { openConversationDraft } from '../core-store'
import { t } from '../i18n'
import { useModalDialog } from '../use-modal-dialog'
import { BookIcon, BugIcon, CloseIcon, FileChangesIcon, PlusIcon, PulseIcon, SearchIcon } from './icons'
import './collaboration-tables.css'

const ICONS = { explorer: <SearchIcon />, reviewer: <FileChangesIcon />, debugger: <BugIcon />, tester: <PulseIcon />, planner: <BookIcon /> }

export function AgentProfileTemplatesDialog({ onPick, onBlank, onClose }: { onPick: (template: AgentProfileTemplate) => void; onBlank: () => void; onClose: () => void }) {
  useOccludesBrowser()
  const first = useRef<HTMLButtonElement>(null)
  const dialog = useModalDialog(first)
  const titleId = useId()
  const descriptionId = useId()
  const choose = (action: () => void) => { dialog.current?.close(); action() }
  return <dialog ref={dialog} className="modal agent-template-dialog" aria-labelledby={titleId} aria-describedby={descriptionId}
    onCancel={(event) => { event.preventDefault(); onClose() }}
    onClick={(event) => { if (event.target === event.currentTarget) onClose() }}>
    <div className="modal-body modal-layout">
      <header className="modal-header"><h2 id={titleId}>{t('AgentTemplates.title')}</h2><button type="button" className="icon-button modal-close" aria-label={t('BackdropPicker.close')} onClick={onClose}><CloseIcon /></button></header>
      <div className="modal-scroll">
        <p id={descriptionId} className="agent-template-dialog-description muted">{t('AgentTemplates.chooseHint')}</p>
        <div className="collab-table-wrap"><table className="collab-table template-directory" aria-labelledby={titleId}>
          <thead><tr><th scope="col">{t('Collaboration.template')}</th><th scope="col">{t('Squads.capability_1905')}</th><th scope="col">{t('AgentModelPicker.model')}</th></tr></thead>
          <tbody>{AGENT_PROFILE_TEMPLATES.map((template, index) => <tr key={template.id} className="collab-row">
            <th scope="row"><button type="button" ref={index === 0 ? first : undefined} className="collab-choice agent-template-card" onClick={() => choose(() => onPick(template))}>
              <span className="collab-avatar">{ICONS[template.id]}</span><span className="collab-copy"><strong>{template.name}</strong><small>{t('AgentTemplates.example', { example: template.example })}</small></span>
            </button>
              <details className="template-example"><summary>{t('Collaboration.templateDetails')}</summary><p>{template.description}</p></details>
            </th>
            <td><span className="squad-tag" data-kind={template.capability}>{t(template.capability === 'readOnly' ? 'Squads.readOnlyAnalysis' : 'Squads.developmentTesting')}</span></td>
            <td><span className="collab-cell-label">{t('AgentModelPicker.model')}</span>{t(template.model === 'quick' ? 'AgentTemplates.quick' : template.model === 'strong' ? 'AgentTemplates.strong' : 'AgentTemplates.balanced')}</td>
          </tr>)}</tbody>
        </table></div>
        <p className="agent-template-dialog-description muted">{t('AgentProfiles.createWithAgentHint')} <button type="button" className="link-button" onClick={() => choose(() => { onClose(); openConversationDraft() })}>{t('AgentsPageHeader.openNewConversation')}</button></p>
      </div>
      <footer className="modal-footer"><button type="button" className="button" title={t('AgentTemplates.blankHint')} onClick={() => choose(onBlank)}><PlusIcon />{t('AgentTemplates.blank')}</button></footer>
    </div>
  </dialog>
}
