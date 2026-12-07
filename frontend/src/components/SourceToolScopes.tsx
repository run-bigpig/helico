import { useState } from 'react'
import { DEFAULT_INSTANCE, type SourceToolScope } from '@helico/protocol'
import { perform } from '../core-store'
import { t } from '../i18n'

export function SourceToolScopes({ provider, selected }: { provider: string; selected: readonly string[] }) {
  const ref = { provider, instance: DEFAULT_INSTANCE }
  const [options, setOptions] = useState<SourceToolScope[] | null>(null)
  const [draft, setDraft] = useState<string[]>([])
  const [busy, setBusy] = useState(false)

  const edit = async () => {
    setBusy(true)
    const scopes = await perform((rpc) => rpc.call('sources.toolScopes', ref))
    setBusy(false)
    if (scopes) {
      setDraft(scopes.filter(({ id }) => selected.includes(id)).map(({ id }) => id))
      setOptions(scopes)
    }
  }
  const save = async (scopes: string[]) => {
    setBusy(true)
    const result = await perform((rpc) => rpc.call('sources.setToolScopes', { ...ref, scopes }))
    setBusy(false)
    if (result) setOptions(null)
  }

  return (
    <fieldset className="source-tool-scopes" disabled={busy}>
      <legend className="settings-field-label">{t('SourceToolScopes.title')}</legend>
      {options === null ? (
        <div className="source-tool-actions">
          <span className="settings-field-hint" role="status">
            {selected.length === 0 ? t('SourceToolScopes.none') : t('SourceToolScopes.selected', { value1: selected.length })}
          </span>
          <button type="button" className="button" onClick={() => void edit()}>{t('SourceToolScopes.edit')}</button>
          {selected.length > 0 && (
            <button type="button" className="button ghost" onClick={() => void save([])}>{t('SourceToolScopes.revoke')}</button>
          )}
        </div>
      ) : (
        <>
          {options.length === 0 && <span className="settings-field-hint">{t('SourceToolScopes.noOptions')}</span>}
          {options.length > 0 && (
            <div className="source-tool-options">
              {options.map(({ id, name }) => (
                <label key={id}>
                  <input
                    type="checkbox"
                    checked={draft.includes(id)}
                    onChange={(event) => {
                      const { checked } = event.currentTarget
                      setDraft((current) => checked ? [...current, id] : current.filter((value) => value !== id))
                    }}
                  />
                  <span>{name}</span>
                </label>
              ))}
            </div>
          )}
          <div className="source-tool-actions">
            <button type="button" className="button primary" onClick={() => void save(draft)}>{t('SourceSettingsSection.saveSettings')}</button>
            <button type="button" className="button ghost" onClick={() => setOptions(null)}>{t('SourceToolScopes.cancel')}</button>
          </div>
        </>
      )}
    </fieldset>
  )
}
