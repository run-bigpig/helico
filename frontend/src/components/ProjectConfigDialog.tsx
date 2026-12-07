import { localized, t, tr } from '../i18n'
import { useEffect, useRef, useState } from 'react'
import { tidyProjectConfig, type ProjectConfig, type ProjectPullRequestDefaults } from '@helico/protocol'
import { useOccludesBrowser } from '../browser-occlusion'
import { perform, useCore } from '../core-store'
import { CloseIcon, SparkIcon } from './icons'

type Loaded =
  | { state: 'loading' }
  | { state: 'ready'; file: string | null; config: ProjectConfig }
  // The file is there but cannot be read; saving writes over it.
  | { state: 'broken'; message: string }

// The fields as the user edits them: the files to copy one a line.
type WorktreeDraft = { copy: string; setup: string; check: string }
export type Draft = WorktreeDraft & { pullRequest?: ProjectPullRequestDefaults }

const draftOf = (config: ProjectConfig): Draft => ({
  copy: (config.copy ?? []).join('\n'),
  setup: config.setup ?? '',
  check: config.check ?? '',
  ...(config.pullRequest ? { pullRequest: config.pullRequest } : {})
})

// What a config holds, in a few words, for the project's row.
export function projectConfigSummary(config: ProjectConfig): string | null {
  const parts = [
    config.copy?.length ? t('ProjectConfigDialog.copyFiles', { value1: config.copy.length }) : null,
    config.setup ? 'setup' : null,
    config.check ? 'check' : null,
    config.pullRequest?.base || config.pullRequest?.draft !== undefined ? t('ProjectConfigDialog.pullRequestDefaults') : null
  ].filter(Boolean)
  return parts.length > 0 ? parts.join(' · ') : null
}

const FIELD_NAMES: Record<keyof WorktreeDraft, string> = localized(() => ({ copy: t('ProjectConfigDialog.filesToCopy'), setup: 'setup', check: 'check' }))

// Fills the fields left empty from a suggestion, the user's own words kept; and says what it did.
export function fillFromSuggestion(draft: Draft, suggestion: { config: ProjectConfig; from: string[] }): { draft: Draft; note: string } {
  const suggested = draftOf(suggestion.config)
  const filled = (Object.keys(FIELD_NAMES) as (keyof WorktreeDraft)[]).filter((name) => !draft[name].trim() && suggested[name])
  const next = { ...draft, ...Object.fromEntries(filled.map((name) => [name, suggested[name]])) }
  if (suggestion.from.length === 0 && filled.length === 0) return { draft, note: t('ProjectConfigDialog.projectTypeNotRecognizedUseTheExamplesIn') }
  if (filled.length === 0) return { draft, note: t('ProjectConfigDialog.allFieldsAlreadyHaveValuesNothingChangedClear') }
  const by = suggestion.from.length > 0 ? t('ProjectConfigDialog.basedOn', { value1: suggestion.from.join('、') }) : ''
  return { draft: next, note: t('ProjectConfigDialog.filledReviewTheCommandsBeforeSaving', { by: by, value2: filled.map((name) => FIELD_NAMES[name]).join('、') }) }
}

export function configOf(draft: Draft): ProjectConfig {
  return tidyProjectConfig({ copy: draft.copy.split('\n'), setup: draft.setup, check: draft.check, pullRequest: draft.pullRequest })
}

// A project's .helico/project.json holds worktree settings and pull request defaults.
export function ProjectConfigDialog({ projectPath, onClose, onSaved }: { projectPath: string; onClose: () => void; onSaved?: (config: ProjectConfig | null) => void }) {
  useOccludesBrowser()
  const dialog = useRef<HTMLDialogElement>(null)
  const rpc = useCore((s) => s.rpc)
  const [loaded, setLoaded] = useState<Loaded>({ state: 'loading' })
  const [draft, setDraft] = useState<Draft>({ copy: '', setup: '', check: '' })
  const [saving, setSaving] = useState(false)
  const [saveFailed, setSaveFailed] = useState(false)
  const [suggesting, setSuggesting] = useState(false)
  const [note, setNote] = useState<string | null>(null)

  useEffect(() => { dialog.current?.showModal(); return () => dialog.current?.close() }, [])
  const close = () => { dialog.current?.close(); onClose() }
  useEffect(() => {
    if (!rpc) return
    let current = true
    rpc.call('projects.config', { path: projectPath }).then(
      (info) => {
        if (!current) return
        setLoaded({ state: 'ready', file: info ? `${info.path}/.helico/project.json` : null, config: info?.config ?? {} })
        setDraft(draftOf(info?.config ?? {}))
      },
      (error: unknown) => {
        if (current) setLoaded({ state: 'broken', message: error instanceof Error ? error.message : String(error) })
      }
    )
    return () => { current = false }
  }, [rpc, projectPath])

  const save = async () => {
    if (saving) return
    setSaving(true)
    setSaveFailed(false)
    try {
      const config = configOf(draft)
      const saved = await perform(async (connection) => ({ info: await connection.call('projects.writeConfig', { path: projectPath, config }) }))
      if (saved) {
        onSaved?.(saved.info?.config ?? null)
        close()
      } else setSaveFailed(true)
    } finally {
      setSaving(false)
    }
  }
  const suggest = async () => {
    if (suggesting) return
    setSuggesting(true)
    try {
      const suggestion = await perform((connection) => connection.call('projects.suggestConfig', { path: projectPath }))
      if (!suggestion) return
      const result = fillFromSuggestion(draft, suggestion)
      setDraft(result.draft)
      setNote(result.note)
    } finally {
      setSuggesting(false)
    }
  }
  const field = (name: keyof WorktreeDraft) => ({
    value: draft[name],
    onChange: (event: { target: { value: string } }) => setDraft((current) => ({ ...current, [name]: event.target.value }))
  })
  const setPullRequest = (patch: ProjectPullRequestDefaults) => setDraft((current) => ({
    ...current, pullRequest: { ...current.pullRequest, ...patch }
  }))
  const draftMode = draft.pullRequest?.draft === undefined ? 'default' : draft.pullRequest.draft ? 'draft' : 'ready'

  return <dialog ref={dialog} className="modal project-config-dialog" aria-labelledby="project-config-title" onCancel={(event) => { event.preventDefault(); close() }}>
    <form className="modal-body" onSubmit={(event) => { event.preventDefault(); void save() }}>
      <header className="modal-header"><h2 id="project-config-title">{t('ProjectConfigDialog.projectConfiguration')}</h2><button type="button" className="icon-button modal-close" aria-label={t('BackdropPicker.close')} onClick={close}><CloseIcon /></button></header>
      <div className="project-config-contents">
        <div className="project-config-source">
          <p className="project-trust-path">{loaded.state === 'ready' && loaded.file ? loaded.file : `${projectPath}/.helico/project.json`}</p>
          <button type="button" className="button" disabled={loaded.state === 'loading' || suggesting} onClick={() => void suggest()}>
            <SparkIcon />{suggesting ? t('ProjectConfigDialog.inspectingProject') : t('ProjectConfigDialog.suggestFromProject')}
          </button>
        </div>
        {note && <p className="project-config-note" role="status">{note}</p>}
        {loaded.state === 'broken' && <p className="modal-error">{tr('ProjectConfigDialog.cannotReadExistingFileSavingOverwritesItWith', { value1: loaded.message })}</p>}
        <fieldset className="project-config-group" disabled={loaded.state === 'loading'}>
          <legend>{t('ProjectConfigDialog.worktree')}</legend>
          <label className="modal-field">
            <span className="modal-label">{tr('ProjectConfigDialog.filesToCopyIntoANewWorktree', { value1: <span className="modal-optional">{t('ProjectConfigDialog.onePerLineRelativeToProjectRootE')}</span> })}</span>
            <textarea className="input modal-textarea mono project-config-copy" rows={2} spellCheck={false} placeholder=".env" {...field('copy')} />
          </label>
          <label className="modal-field">
            <span className="modal-label">{tr('ProjectConfigDialog.setupRunOnceAfterCreatingAWorktree', { value1: <span className="modal-optional">{t('ProjectConfigDialog.forExampleInstallDependencies')}</span> })}</span>
            <textarea className="input modal-textarea mono" rows={2} spellCheck={false} placeholder="pnpm install、go mod download、uv sync…" {...field('setup')} />
          </label>
          <label className="modal-field">
            <span className="modal-label">{tr('ProjectConfigDialog.checkRunBeforeSubmittingATaskForReview', { value1: <span className="modal-optional">{t('ProjectConfigDialog.onFailureKeepRunningAndSendOutputTo')}</span> })}</span>
            <textarea className="input modal-textarea mono" rows={2} spellCheck={false} placeholder="pnpm test、go test ./...、mvn -q test…" {...field('check')} />
          </label>
          <p className="project-trust-note">{t('ProjectConfigDialog.commandsRunInYourLoginShellAtThe')}</p>
        </fieldset>
        <fieldset className="project-config-group" disabled={loaded.state === 'loading'}>
          <legend>{t('ProjectConfigDialog.pullRequestDefaults')}</legend>
          <label className="modal-field">
            <span className="modal-label">{t('ProjectConfigDialog.pullRequestBase')}</span>
            <input className="input mono" value={draft.pullRequest?.base ?? ''} maxLength={500} spellCheck={false} placeholder={t('ProjectConfigDialog.pullRequestBaseDefault')}
              onChange={(event) => setPullRequest({ base: event.target.value })} />
          </label>
          <label className="modal-field">
            <span className="modal-label">{t('ProjectConfigDialog.pullRequestMode')}</span>
            <select className="input" value={draftMode} onChange={(event) => setPullRequest({ draft: event.target.value === 'default' ? undefined : event.target.value === 'draft' })}>
              <option value="default">{t('ProjectConfigDialog.pullRequestUseDefault')}</option>
              <option value="draft">{t('ProjectConfigDialog.pullRequestDraft')}</option>
              <option value="ready">{t('ProjectConfigDialog.pullRequestReady')}</option>
            </select>
          </label>
        </fieldset>
      </div>
      <footer className="modal-footer">
        {saveFailed && <p className="modal-error" role="alert">{t('ProjectConfigDialog.saveFailed')}</p>}
        <button type="button" className="button ghost" onClick={close}>{t('ChatCommandSettings.cancel')}</button>
        <button type="submit" className="button primary" disabled={loaded.state === 'loading' || saving}>{saving ? t('McpSettingsSection.saving') : t('FileEditor.save')}</button>
      </footer>
    </form>
  </dialog>
}
