import { useEffect, useId, useRef, useState } from 'react'
import { t } from '../i18n'
import { readBackgroundPhoto } from '../photo-background'
import { saveBackgroundPhoto, setPreference, usePreferences } from '../preferences'
import { ImageIcon } from './icons'
import { Segmented, SettingsRow } from './SettingsControls'

export function PhotoBackgroundSettings() {
  const heading = useId()
  const input = useRef<HTMLInputElement>(null)
  const request = useRef(0)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const photo = usePreferences((s) => s.backgroundPhoto)
  const mode = usePreferences((s) => s.backdrop)
  const overlay = usePreferences((s) => s.backgroundOverlay)
  const blur = usePreferences((s) => s.backgroundBlur)
  const fit = usePreferences((s) => s.backgroundFit)
  useEffect(() => () => { request.current++ }, [])

  const importPhoto = async (file: File) => {
    const ticket = ++request.current
    setBusy(true)
    setError(null)
    try {
      const next = await readBackgroundPhoto(file)
      if (ticket !== request.current) return
      if (!saveBackgroundPhoto(next)) setError(t('PhotoBackground.storageError'))
    } catch (cause) {
      if (ticket === request.current) setError(t(cause instanceof Error && ['format', 'size', 'dimensions'].includes(cause.message)
        ? 'PhotoBackground.invalidFile' : 'PhotoBackground.decodeError'))
    } finally {
      if (ticket === request.current) setBusy(false)
    }
  }
  return <section className="photo-background-settings" aria-labelledby={heading} aria-busy={busy || undefined}>
    <h4 id={heading}>{t('PhotoBackground.title')}</h4>
    <p className="settings-note">{t('PhotoBackground.description')}</p>
    <div className="photo-background-modes" role="radiogroup" aria-labelledby={heading}>
      <button type="button" className="button" role="radio" aria-checked={mode === 'none'} disabled={busy} onClick={() => setPreference('backdrop', 'none')}>{t('PhotoBackground.none')}</button>
      <button type="button" className="button" role="radio" aria-checked={mode === 'photo'} disabled={busy} onClick={() => {
        if (photo) setPreference('backdrop', 'photo')
        else input.current?.click()
      }}>{t('PhotoBackground.photo')}</button>
    </div>
    <input ref={input} type="file" accept="image/jpeg,image/png,image/webp" hidden aria-label={t('PhotoBackground.choose')} onChange={(event) => {
      const file = event.currentTarget.files?.[0]
      event.currentTarget.value = ''
      if (file) void importPhoto(file)
    }} />
    <div className="photo-background-import">
      {photo ? <img src={photo.dataUrl} className="photo-background-thumbnail" alt="" /> : <span className="photo-background-placeholder" aria-hidden="true"><ImageIcon /></span>}
      <div className="photo-background-file">
        {photo && <span title={photo.name}>{photo.name}</span>}
        <div className="photo-background-actions">
          <button type="button" className="button" disabled={busy} onClick={() => input.current?.click()}>{t(photo ? 'PhotoBackground.replace' : 'PhotoBackground.choose')}</button>
          {photo && <button type="button" className="button ghost" disabled={busy} onClick={() => {
            setError(saveBackgroundPhoto(null) ? null : t('PhotoBackground.storageError'))
          }}>{t('PhotoBackground.remove')}</button>}
        </div>
        <p className="settings-note">{t('PhotoBackground.formats')}</p>
      </div>
    </div>
    {busy && <p className="settings-note" role="status">{t('PhotoBackground.processing')}</p>}
    {error && <p className="photo-background-error" role="alert">{error}</p>}
    {photo && mode === 'photo' && <div className="photo-background-adjustments">
      <SettingsRow label={t('PhotoBackground.overlay')} control={(labelId) => <div className="photo-background-slider">
        <input type="range" min={60} max={95} step={1} value={overlay} aria-labelledby={labelId} onChange={(event) => setPreference('backgroundOverlay', Number(event.currentTarget.value))} />
        <output>{overlay}%</output>
      </div>} />
      <SettingsRow label={t('PhotoBackground.blur')} control={(labelId) => <div className="photo-background-slider">
        <input type="range" min={0} max={20} step={1} value={blur} aria-labelledby={labelId} onChange={(event) => setPreference('backgroundBlur', Number(event.currentTarget.value))} />
        <output>{blur} px</output>
      </div>} />
      <SettingsRow label={t('PhotoBackground.fit')} control={(labelId) => <Segmented labelId={labelId} value={fit} onChange={(value) => setPreference('backgroundFit', value)} options={[
        { value: 'cover', label: t('PhotoBackground.cover') }, { value: 'contain', label: t('PhotoBackground.contain') }
      ]} />} />
    </div>}
  </section>
}
