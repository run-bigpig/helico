import { AutoInvestigationSettings } from './AutoInvestigationSettings'
import { getLocale, t, tr } from '../i18n'
import { useId, useState, type FormEvent } from 'react'
import { DEFAULT_INSTANCE, translatedText, type SettingField, type SourceDescriptor } from '@helico/protocol'
import { perform, startLogin, useCore } from '../core-store'
import { inboxKey } from '../source-inboxes'
import { sourceProblemText } from '../labels'
import { SettingsGroup, SettingsRow, Toggle } from './SettingsControls'
import { SourceToolScopes } from './SourceToolScopes'

function FieldInput({
  field,
  id,
  value,
  onChange
}: {
  field: SettingField
  id: string
  value: string
  onChange: (value: string) => void
}) {
  field = translatedText(field, getLocale())
  const className = field.mono ? 'input mono' : 'input'
  if (field.type === 'textarea') {
    return (
      <textarea
        id={id}
        className={`${className} settings-textarea`}
        rows={3}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        placeholder={field.placeholder}
        spellCheck={false}
        required={field.required}
      />
    )
  }
  if (field.type === 'select') {
    return (
      <select id={id} className={className} value={value} onChange={(e) => onChange(e.target.value)}>
        {(field.options ?? []).map((option) => (
          <option key={option.value} value={option.value}>
            {translatedText(option, getLocale()).label}
          </option>
        ))}
      </select>
    )
  }
  return (
    <input
      id={id}
      className={className}
      value={value}
      onChange={(e) => onChange(e.target.value)}
      placeholder={field.placeholder}
      autoComplete="off"
      spellCheck={false}
      required={field.required}
    />
  )
}

// One task source's settings, drawn from the fields its provider declares. Secrets are never
// fields: they come in through the sign-in flow and never come back out.
export function SourceSettingsSection({ source }: { source: SourceDescriptor }) {
  const ids = useId()
  const instance = source.instances.find((entry) => entry.instance === DEFAULT_INSTANCE)
  const inbox = useCore((s) => s.inboxes[inboxKey({ provider: source.provider, instance: DEFAULT_INSTANCE })])
  const toolsAvailable = useCore((s) => s.rpc?.features.includes('plugin-agent-tools') ?? false)
  const investigationAvailable = useCore((s) => s.rpc?.features.includes('source-auto-investigation') ?? false)
  const [edits, setEdits] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)
  const [failed, setFailed] = useState(false)
  if (!instance) return null

  const { credential, settings: saved } = instance
  const values = { ...saved, ...edits }
  const dirty = source.settings.some(({ key }) => (values[key] ?? '') !== (saved[key] ?? ''))
  const complete = (settings: Record<string, string>) => source.settings.every((field) => !field.required || Boolean(settings[field.key]?.trim()))
  const ref = { provider: source.provider, instance: DEFAULT_INSTANCE }
  const connectionFields = source.settings.filter((field) => field.bindsCredential)
  const syncFields = source.settings.filter((field) => !field.bindsCredential)
  const footerWithConnection = syncFields.length === 0

  const save = async (settings: Record<string, string>, enabled?: boolean) => {
    if (busy) return false
    setBusy(true)
    setFailed(false)
    try {
      const result = await perform((rpc) => rpc.call('sources.saveSettings', { ...ref, settings, ...(enabled === undefined ? {} : { enabled }) }))
      if (!result) { setFailed(true); return false }
      useCore.setState((state) => ({
        sources: state.sources?.map((entry) => entry === source ? result : entry) ?? null
      }))
      if (enabled === undefined) setEdits({})
      return true
    } finally { setBusy(false) }
  }
  const onSubmit = (event: FormEvent) => {
    event.preventDefault()
    if (dirty && complete(values)) void save(values)
  }
  const connect = async () => {
    if (busy || !complete(values)) return
    if ((dirty || !complete(saved)) && !await save(values)) return
    void startLogin(source.provider, DEFAULT_INSTANCE, source.name)
  }

  const status = !credential.configured
    ? t('InstalledAgentsSettings.notSignedIn')
    : credential.source === 'env'
      ? t('SourceSettingsSection.signedInFromEnvironmentVariables')
      : t('SourceLoginDialog.signedIn', { value1: credential.account ?? t('SourceSettingsSection.unknownAccount') })

  const fields = (items: SettingField[]) => items.map((original) => {
    const field = translatedText(original, getLocale())
    return <div key={field.key} className="settings-field">
      <label className="settings-field-label" htmlFor={`${ids}-${field.key}`}>{field.label}</label>
      <FieldInput field={field} id={`${ids}-${field.key}`} value={values[field.key] ?? ''}
        onChange={(value) => setEdits((current) => {
          const next = { ...current }
          if (value === (saved[field.key] ?? '')) delete next[field.key]
          else next[field.key] = value
          return next
        })} />
      {field.hint && <p className="settings-field-hint">{field.hint}</p>}
      {field.bindsCredential && credential.source === 'store' && (
        <p className="settings-field-hint">{t('SourceSettingsSection.changingThisRequiresSigningInAgainSavedCredentials')}</p>
      )}
    </div>
  })
  const saveAction = (dirty || busy) && <div className="settings-form-footer">
    <button type="submit" className="button primary" disabled={busy || !dirty || !complete(values)}>
      {busy ? t('SourceSettingsSection.saving') : t('SourceSettingsSection.saveSettings')}
    </button>
  </div>

  return (
    <div className="source-settings">
      <SettingsGroup title={t('SourceSettingsSection.connection')}>
        <div className="source-account">
          <div className="source-account-text">
            <span className="source-account-status" data-connected={credential.configured || undefined}>{status}</span>
            {credential.configured && inbox?.problem && (
              <span className="settings-status" role="status">{tr('SourceSettingsSection.syncFailed', { value1: sourceProblemText(inbox.problem) })}</span>
            )}
            {!complete(values) && credential.source !== 'env' && <span className="settings-field-hint">{t('SourceSettingsSection.completeFields')}</span>}
          </div>
          <div className="settings-inline-actions">
            {credential.source === 'store' && <button type="button" className="button ghost" disabled={busy}
              onClick={() => void perform((rpc) => rpc.call('sources.disconnect', ref))}>{t('SourceSettingsSection.signOut')}</button>}
            {credential.source !== 'env' && <button type="button" className="button" disabled={busy || !complete(values)}
              onClick={() => void connect()}>{credential.configured ? t('SourceSettingsSection.signInAgain') : t('SettingsPage.signIn')}</button>}
          </div>
        </div>
      </SettingsGroup>
      <form className="source-setting-groups" onSubmit={onSubmit}>
        {connectionFields.length > 0 && <SettingsGroup title={t('SourceSettingsSection.connectionParameters')}>
          <fieldset className="source-settings-fields" disabled={busy}>
            {fields(connectionFields)}
            {footerWithConnection && saveAction}
          </fieldset>
        </SettingsGroup>}
        <SettingsGroup title={t('SourceSettingsSection.syncToInbox')}>
          <SettingsRow label={t('SourceSettingsSection.syncEnabled')} control={(labelId) =>
            <Toggle labelId={labelId} checked={instance.enabled} disabled={busy || !complete(saved)} onChange={(enabled) => void save(saved, enabled)} />} />
          {syncFields.length > 0 && <fieldset className="source-settings-fields" disabled={busy}>
            {fields(syncFields)}
            {saveAction}
          </fieldset>}
        </SettingsGroup>
        {failed && <p className="settings-note warning" role="alert">{t('SourceSettingsSection.saveFailed')}</p>}
      </form>
      {toolsAvailable && source.hasWriteTools && credential.configured && (
        <SettingsGroup><SourceToolScopes key={JSON.stringify([source.provider, credential.account, credential.source, instance.toolScopes])}
          provider={source.provider} selected={instance.toolScopes ?? []} /></SettingsGroup>
      )}
      {investigationAvailable && <SettingsGroup>
        <AutoInvestigationSettings provider={source.provider} instance={DEFAULT_INSTANCE} info={instance.autoInvestigation} connected={instance.enabled && credential.configured} />
      </SettingsGroup>}
    </div>
  )
}
