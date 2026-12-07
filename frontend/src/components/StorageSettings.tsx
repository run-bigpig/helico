import { useEffect, useState } from 'react'
import { askConfirm } from '../confirm-dialog'
import { perform, useCore } from '../core-store'
import { t } from '../i18n'
import { formatBytes } from '../worktree-groups'
import { SettingsGroup, SettingsRow } from './SettingsControls'

// 设置 → 存储: how much the attachment store holds, and letting go of what nothing refers to any more
// (core's attachment-sweep.ts). Counting reads every conversation's logs, so it is done on opening.

type Usage = { files: number; bytes: number; unusedFiles: number; unusedBytes: number }

export function useAttachmentSweepSupported(): boolean {
  return useCore((s) => s.rpc?.features.includes('attachment-sweep') ?? false)
}

export function StorageSettings() {
  const rpc = useCore((s) => s.rpc)
  const [usage, setUsage] = useState<Usage | 'failed' | null>(null)
  const [attempt, setAttempt] = useState(0)
  const [sweeping, setSweeping] = useState(false)
  const [swept, setSwept] = useState<{ files: number; bytes: number } | 'failed' | null>(null)
  useEffect(() => {
    if (!rpc) return
    let live = true
    setUsage(null)
    void rpc.call('attachments.usage', {}).then((found) => { if (live) setUsage(found) }, () => { if (live) setUsage('failed') })
    return () => { live = false }
  }, [rpc, attempt])
  const sweep = async () => {
    if (!usage || usage === 'failed' || !usage.unusedFiles || sweeping) return
    setSweeping(true)
    try {
      const confirmed = await askConfirm({
        message: t('StorageSettings.sweepConfirm', { files: usage.unusedFiles, size: formatBytes(usage.unusedBytes) }),
        confirm: t('StorageSettings.sweep'),
        danger: true
      })
      if (!confirmed) return
      setSwept(null)
      const done = await perform((connection) => connection.call('attachments.sweep', {}))
      setSwept(done ?? 'failed')
      if (done) {
        const next = await perform((connection) => connection.call('attachments.usage', {}))
        setUsage(next ?? 'failed')
      }
    } finally { setSweeping(false) }
  }
  return (
    <>
      <SettingsGroup title={t('StorageSettings.attachments')}>
        {usage === 'failed' ? <div className="settings-card-actions">
          <span role="status">{t('StorageSettings.usageFailed')}</span>
          <button type="button" className="button" onClick={() => setAttempt(attempt + 1)}>{t('AutoInvestigation.retry')}</button>
        </div> : usage === null ? <p className="settings-empty" role="status">{t('StorageSettings.counting')}</p> : <>
          <dl className="storage-usage">
            <div><dt>{t('StorageSettings.total')}</dt><dd>{formatBytes(usage.bytes)}</dd><dd>{usage.files === 1 ? t('StorageSettings.fileCount') : t('StorageSettings.filesCount', { count: usage.files })}</dd></div>
            <div><dt>{t('StorageSettings.reclaimable')}</dt><dd>{formatBytes(usage.unusedBytes)}</dd><dd>{usage.unusedFiles === 1 ? t('StorageSettings.fileCount') : t('StorageSettings.filesCount', { count: usage.unusedFiles })}</dd></div>
          </dl>
          <div className="settings-card-actions">
            <button type="button" className="button" disabled={!usage.unusedFiles || sweeping} onClick={() => void sweep()}>
              {t(sweeping ? 'StorageSettings.sweeping' : 'StorageSettings.sweep')}
            </button>
          </div>
        </>}
        {swept && <p className={`settings-note${swept === 'failed' ? ' warning' : ''}`} role="status">
          {swept === 'failed' ? t('StorageSettings.sweepFailed') : t('StorageSettings.swept', { files: swept.files, size: formatBytes(swept.bytes) })}
        </p>}
      </SettingsGroup>
      <SettingsGroup>
        <SettingsRow label={t('StorageSettings.automatic')} description={t('StorageSettings.automaticDescription')} control={() => null} />
      </SettingsGroup>
    </>
  )
}
