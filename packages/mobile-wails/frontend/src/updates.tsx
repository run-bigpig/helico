import { useEffect, useRef, useState } from 'react'
import type { AndroidUpdateStatus, MobileNative } from './native-contract'
import type { Strings } from './strings'

const dismissedKey = 'helico:mobile-update-dismissed'
type UpdateActivity = 'checking' | 'downloading' | 'installing'
type UpdateMessage = 'updateCurrent' | 'updateCheckFailed' | 'updateUnverified' | 'updateDownloadFailed' |
  'updateInstallFailed' | 'updateDownloadAgain' | 'updateIncompatible' | 'updateInstallPermission'

export function useAndroidUpdates(native: MobileNative, active: boolean) {
  const [status, setStatus] = useState<AndroidUpdateStatus | null>(null)
  const [activity, setActivity] = useState<UpdateActivity>()
  const [message, setMessage] = useState<UpdateMessage>()
  const [dismissed, setDismissed] = useState(() => {
    try { return localStorage.getItem(dismissedKey) } catch { return null }
  })
  const busy = useRef(false)
  const action = useRef(0)
  const latestVersion = useRef<string | undefined>(undefined)
  const download = useRef<ReturnType<MobileNative['downloadUpdate']> | null>(null)

  useEffect(() => {
    if (!active || busy.current) return
    let current = true
    const revision = action.current
    void native.checkUpdate(false).then((result) => {
      if (!current || action.current !== revision) return
      if (latestVersion.current !== result?.available) setMessage(undefined)
      latestVersion.current = result?.available
      setStatus(result)
    }).catch(() => {})
    return () => { current = false }
  }, [active, native])

  async function run(operation: UpdateActivity) {
    if (!active || busy.current) return
    const version = status?.available
    if (operation !== 'checking' && !version) return
    busy.current = true
    action.current++
    setActivity(operation)
    setMessage(undefined)
    try {
      if (operation === 'checking') {
        const checked = await native.checkUpdate(true)
        latestVersion.current = checked?.available
        setStatus(checked)
        if (checked?.problem === 'unverified') setMessage('updateUnverified')
        else if (checked?.problem === 'check-failed') setMessage('updateCheckFailed')
        else if (checked && !checked.available) setMessage('updateCurrent')
      } else if (version && operation === 'downloading') {
        const request = native.downloadUpdate(version)
        download.current = request
        await request
        setStatus((previous) => previous?.available === version ? { ...previous, downloaded: true } : previous)
      } else if (version) {
        const result = await native.installUpdate(version)
        switch (result) {
          case 'download-required':
            setStatus((previous) => previous?.available === version ? { ...previous, downloaded: false } : previous)
            setMessage('updateDownloadAgain')
            break
          case 'incompatible': setMessage('updateIncompatible'); break
          case 'permission-required': setMessage('updateInstallPermission'); break
          case 'installer-opened': break
        }
      }
    } catch {
      if (operation === 'checking') setMessage('updateCheckFailed')
      if (operation === 'downloading' && download.current) setMessage('updateDownloadFailed')
      if (operation === 'installing') setMessage('updateInstallFailed')
    } finally {
      download.current = null
      busy.current = false
      setActivity(undefined)
    }
  }

  function cancelDownload() {
    const request = download.current
    download.current = null
    if (request) void request.cancel().catch(() => {})
  }

  function dismissNotice() {
    const version = status?.available
    if (!version) return
    setDismissed(version)
    try { localStorage.setItem(dismissedKey, version) } catch { return }
  }

  const notice = status?.available !== dismissed ? status?.available : undefined
  return { status, activity, message, notice, run, cancelDownload, dismissNotice }
}

export function UpdateSettings({ update, text }: { update: ReturnType<typeof useAndroidUpdates>; text: Strings }) {
  const { status, activity, message } = update
  const available = status?.available
  const progress = activity === 'checking' ? text.updateChecking
    : activity === 'downloading' ? text.updateDownloading : activity === 'installing' ? text.updateOpening : undefined
  return <section className="update-settings" aria-labelledby="app-updates">
    <div className="settings-row">
      <div className="settings-name">
        <strong id="app-updates">{text.updateTitle}</strong>
        {status?.installed && <span>{text.updateVersion} {status.installed}</span>}
      </div>
      <button className="quiet" disabled={!!activity} onClick={() => void update.run('checking')}>{text.updateCheck}</button>
    </div>
    {available && <div className="settings-row">
      <div className="settings-name">
        <strong>{text.updateAvailable.replace('{version}', available)}</strong>
        {status.downloaded && <span>{text.updateVerified}</span>}
      </div>
      {activity === 'downloading' ? <button className="quiet" onClick={update.cancelDownload}>{text.cancel}</button>
        : <button className="secondary" disabled={!!activity || message === 'updateIncompatible'}
          onClick={() => void update.run(status.downloaded ? 'installing' : 'downloading')}>
          {status.downloaded ? text.updateInstall : text.updateDownload}
        </button>}
    </div>}
    {(progress || message) && <p className="mobile-notice" role="status">{progress ?? (message && text[message])}</p>}
  </section>
}
