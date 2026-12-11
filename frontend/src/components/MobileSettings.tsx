import { useEffect, useMemo, useState } from 'react'
import QRCode from 'qrcode'
import type { MobileAccess, MobileDevice, MobilePairing, MobileStatus } from '@helico/protocol'
import { askConfirm } from '../confirm-dialog'
import { perform, useCore } from '../core-store'
import { projectGitHubURL } from '../desktop-bridge'
import { getLocale, t, useLocale } from '../i18n'
import { agoText } from '../labels'
import { CopyButton } from './CopyButton'
import { Segmented, SettingsGroup, SettingsRow, Toggle } from './SettingsControls'
import { DownloadIcon, GlobeIcon, PhoneIcon } from './icons'

const remoteText = {
  en: {
    title: 'Remote access', description: 'Connect the mobile app and web client through one HTTPS service.',
    publicService: 'HTTPS remote service', allow: 'Allow remote access',
    url: 'Service address', token: 'Enrollment token', tokenHint: 'Use the token configured on your server to enroll this computer.',
    connect: 'Save and connect', retryToken: 'Update enrollment token', saved: 'Save token',
    remove: 'Remove service', removeConfirm: 'Disconnect all remote devices and remove Feishu bindings for this service?',
    removing: 'Removing Feishu bindings…', enableRemoval: 'Enable remote access to finish removing Feishu bindings.',
    off: 'Paused', connecting: 'Connecting…', connected: 'Connected', failed: 'Connection failed',
    connectionHint: 'Check the service address and TLS certificate. Helico will retry automatically.',
    enrollmentRejected: 'The service rejected enrollment. Check the server’s token and enter it again.',
    wrongService: 'This address does not expose the Helico HTTPS service. Check the reverse proxy and server configuration.',
    pairTitle: 'Add a device', addDevice: 'Generate pairing link', app: 'Mobile app', web: 'Web client',
    clientType: 'Client type', webHint: 'Pair in a browser or scan with your phone.',
    openWeb: 'Open web client', pairInBrowser: 'Pair in browser',
    pairingUnavailable: 'Connect the HTTPS service to start pairing.',
    feishuReminders: 'Feishu reminder recipients', removeRecipient: 'Remove recipient',
    removeRecipientConfirm: 'Stop Feishu reminders for {name}?', authorized: 'Authorized devices'
  },
  zh: {
    title: '远程访问', description: '通过同一个 HTTPS 服务连接移动 App 和网页端。',
    publicService: 'HTTPS 远程服务', allow: '允许远程访问',
    url: '服务地址', token: '登记令牌', tokenHint: '首次登记此电脑时，填写服务端配置的令牌。',
    connect: '保存并连接', retryToken: '更新登记令牌', saved: '保存令牌',
    remove: '移除服务', removeConfirm: '确定断开远程设备，并移除此服务上的飞书账号绑定？',
    removing: '正在移除飞书账号绑定…', enableRemoval: '开启远程访问，以完成飞书绑定的移除。',
    off: '已暂停', connecting: '正在连接…', connected: '已连接', failed: '连接失败',
    connectionHint: '请检查服务地址和 TLS 证书。Helico 会自动重试。',
    enrollmentRejected: '服务拒绝登记。请核对服务器上的登记令牌，再重新填写。',
    wrongService: '该地址未提供 Helico HTTPS 远程服务。请检查反向代理和服务端配置。',
    pairTitle: '添加设备', addDevice: '生成配对链接', app: '移动 App', web: '网页端',
    clientType: '客户端类型', webHint: '在浏览器中配对，或用手机扫码。',
    openWeb: '打开网页端', pairInBrowser: '在浏览器中配对',
    pairingUnavailable: '连接 HTTPS 服务后即可配对。',
    feishuReminders: '飞书提醒接收人', removeRecipient: '移除接收人',
    removeRecipientConfirm: '停止向 {name} 发送飞书提醒？', authorized: '已授权设备'
  }
}

export function remoteAccessText() {
  return remoteText[getLocale() === 'en' ? 'en' : 'zh']
}

export function useMobileSupported(): boolean {
  return useCore((s) => s.rpc?.features.includes('remote-access-https') ?? false)
}

function useMobileStatus(): MobileStatus | null {
  const rpc = useCore((s) => s.rpc)
  const [current, setCurrent] = useState<{ rpc: typeof rpc; status: MobileStatus } | null>(null)
  useEffect(() => {
    if (!rpc) return
    let live = true
    let received = false
    const off = rpc.on('mobile.changed', ({ status }) => {
      received = true
      if (live) setCurrent({ rpc, status })
    })
    void perform((connection) => connection.call('mobile.status', {})).then((status) => {
      if (live && !received && status) setCurrent({ rpc, status })
    })
    return () => {
      live = false
      off()
    }
  }, [rpc])
  return current && current.rpc === rpc ? current.status : null
}

export function MobileSettings() {
  const status = useMobileStatus()
  useLocale((s) => s.locale)
  const labels = remoteAccessText()
  if (!status) return <p className="muted">{t('MobileSettings.loading')}</p>
  const devices = status.devices.filter((device) => device.source !== 'feishu')
  const recipients = status.devices.filter((device) => device.source === 'feishu')
  const connected = status.state === 'running' && status.feishu?.state === 'connected' && status.feishu.error !== 'removing'
  return (
    <div className="remote-access-settings">
      <ServiceSettings key={status.feishu?.url ?? ''} status={status} />
      {status.feishu && <SettingsGroup title={labels.pairTitle} icon={<PhoneIcon />}>
        {status.pairing ? <PairingPanel key={status.pairing.id} pairing={status.pairing} serviceURL={status.feishu.url} /> : <>
          <div className="remote-pair-options">
            <button type="button" className="button" disabled={!connected}
              onClick={() => void perform((rpc) => rpc.call('mobile.beginPairing', {}))}>{labels.addDevice}</button>
          </div>
          {!connected && <p className="settings-row-description remote-pair-message">{labels.pairingUnavailable}</p>}
        </>}
      </SettingsGroup>}
      {(status.feishu || devices.length > 0) && <SettingsGroup title={labels.authorized}>
        {devices.length === 0 && <p className="settings-row-description mobile-empty">{t('MobileSettings.noDevices')}</p>}
        {devices.map((device) => <DeviceRow key={device.id} device={device} />)}
      </SettingsGroup>}
      {recipients.length > 0 && <SettingsGroup title={labels.feishuReminders}>
        {recipients.map((recipient) => <SettingsRow key={recipient.id} label={recipient.name}
          control={() => <button type="button" className="button small" onClick={async () => {
            if (await askConfirm({ message: labels.removeRecipientConfirm.replace('{name}', recipient.name), confirm: labels.removeRecipient, danger: true })) {
              await perform((rpc) => rpc.call('mobile.revoke', { deviceId: recipient.id }))
            }
          }}>{labels.removeRecipient}</button>} />)}
      </SettingsGroup>}
      {status.feishu && <details className="remote-notifications">
        <summary>{t('MobileSettings.push')}</summary>
        <PushRow status={status} />
      </details>}
    </div>
  )
}

function ServiceSettings({ status }: { status: MobileStatus }) {
  const labels = remoteAccessText()
  const service = status.feishu
  const projectURL = projectGitHubURL() ?? 'https://github.com/run-bigpig/helico'
  const apkURL = `${projectURL}/releases/download/mobile-latest/helico-android.apk`
  const [url, setUrl] = useState(service?.url ?? '')
  const [token, setToken] = useState('')
  const [busy, setBusy] = useState(false)
  const [editing, setEditing] = useState(false)
  const removing = service?.error === 'removing'
  const state = status.state === 'failed' ? 'failed' : service?.state ?? 'off'
  const detail = removing ? status.enabled ? labels.removing : labels.enableRemoval
    : service?.error === 'enrollment-rejected' ? labels.enrollmentRejected
    : service?.error === 'wrong-service' ? labels.wrongService
    : state === 'failed' ? labels.connectionHint : undefined
  const canEdit = service && !removing && (!service.enrolled || service.error === 'enrollment-rejected')
  const save = async () => {
    setBusy(true)
    try {
      const saved = await perform((rpc) => rpc.call('mobile.setFeishu', { url: url.trim(), enrollmentToken: token.trim() }))
      if (saved) {
        setToken('')
        setEditing(false)
      }
    } finally {
      setBusy(false)
    }
  }
  const toggle = async (enabled: boolean) => {
    setBusy(true)
    try {
      await perform((rpc) => rpc.call('mobile.setEnabled', { enabled }))
    } finally {
      setBusy(false)
    }
  }
  const remove = async () => {
    if (!await askConfirm({ message: labels.removeConfirm, confirm: labels.remove, danger: true })) return
    setBusy(true)
    try {
      await perform((rpc) => rpc.call('mobile.removeFeishu', {}))
    } finally {
      setBusy(false)
    }
  }
  return <SettingsGroup title={labels.publicService} icon={<GlobeIcon />}>
    {service && <>
      <div className="remote-service-header">
        <div className="remote-service-address">
          <span className="remote-service-state" data-state={state} role="status"><span aria-hidden="true" />{labels[state]}</span>
          <p>{service.url}</p>
        </div>
        <span id="remote-access-toggle-label" className="visually-hidden">{labels.allow}</span>
        <Toggle labelId="remote-access-toggle-label" checked={status.enabled} disabled={busy} onChange={(enabled) => void toggle(enabled)} />
      </div>
      {detail && <p className="settings-row-description remote-feedback" data-error={!removing && state === 'failed'} role="status">{detail}</p>}
    </>}
    {(!service || editing && canEdit) && <form className="mobile-service-form" onSubmit={(event) => {
      event.preventDefault()
      if (!busy && token.trim()) void save()
    }}>
      {!service && <label>{labels.url}<input className="input" type="url" required placeholder="https://remote.example.com"
        maxLength={500} value={url} onChange={(event) => setUrl(event.target.value)} /></label>}
      <label>{labels.token}<input className="input" type="password" autoComplete="off" spellCheck={false} maxLength={500} required
        aria-describedby="remote-enrollment-hint" value={token} onChange={(event) => setToken(event.target.value)} /></label>
      <div className="remote-service-form-footer">
        <p className="settings-row-description" id="remote-enrollment-hint">{labels.tokenHint}</p>
        <div className="remote-service-actions">
          {editing && <button type="button" className="button ghost" disabled={busy} onClick={() => { setToken(''); setEditing(false) }}>{t('MobileSettings.cancel')}</button>}
          <button type="submit" className="button primary" disabled={busy || !/^https:\/\//i.test(url.trim()) || !token.trim()}>{service ? labels.saved : labels.connect}</button>
        </div>
      </div>
    </form>}
    <div className="remote-service-footer">
      <div className="remote-service-links">
        <a href={apkURL} target="_blank" rel="noreferrer"><DownloadIcon />{t('MobileSettings.download')}</a>
        {service && <a href={service.url} target="_blank" rel="noreferrer"><GlobeIcon />{labels.openWeb}</a>}
      </div>
      {service && !removing && <div className="remote-service-actions">
        {canEdit && !editing && <button type="button" className="button" disabled={busy} onClick={() => setEditing(true)}>{labels.retryToken}</button>}
        <button type="button" className="button ghost" disabled={busy} onClick={() => void remove()}>{labels.remove}</button>
      </div>}
    </div>
  </SettingsGroup>
}

type PairingChannel = 'app' | 'web'

function qrDrawing(text: string, nativeModules: boolean[][] | null) {
  const browserModules = nativeModules ? null : QRCode.create(text, { errorCorrectionLevel: 'M' }).modules
  const size = nativeModules?.length ?? browserModules?.size ?? 0
  let path = ''
  for (let row = 0; row < size; row++) {
    for (let column = 0; column < size; column++) {
      if (nativeModules ? nativeModules[row]?.[column] : browserModules?.get(row, column)) path += `M${column} ${row}h1v1h-1z`
    }
  }
  return { size, path }
}

function PairingQr({ appLink, webLink, channel }: { appLink: string; webLink: string; channel: PairingChannel }) {
  const native = typeof window !== 'undefined' ? window.helico?.qrModules : undefined
  const [codes, setCodes] = useState<{
    appLink: string; webLink: string; app: boolean[][] | null; web: boolean[][] | null
  } | null>(null)
  useEffect(() => {
    if (!native) return
    let current = true
    // Prepare both codes together so switching clients needs no round trip to the desktop.
    void Promise.all([native(appLink), native(webLink)]).then(
      ([app, web]) => { if (current) setCodes({ appLink, webLink, app, web }) },
      () => { if (current) setCodes({ appLink, webLink, app: null, web: null }) }
    )
    return () => { current = false }
  }, [native, appLink, webLink])
  const drawings = useMemo(() => {
    const loaded = codes?.appLink === appLink && codes.webLink === webLink ? codes : null
    if (native && !loaded) return null
    return {
      app: qrDrawing(appLink, loaded?.app ?? null),
      web: qrDrawing(webLink, loaded?.web ?? null)
    }
  }, [codes, native, appLink, webLink])
  const drawing = drawings?.[channel]
  return (
    <div className="mobile-qr-slot">
      {drawing && <svg className="mobile-qr" viewBox={`-4 -4 ${drawing.size + 8} ${drawing.size + 8}`} role="img"
        aria-label={t('MobileSettings.qrLabel')} shapeRendering="crispEdges">
        <path d={drawing.path} className="mobile-qr-modules" />
      </svg>}
    </div>
  )
}

function useNow(every: number): number {
  const [now, setNow] = useState(Date.now())
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), every)
    return () => clearInterval(timer)
  }, [every])
  return now
}

function PairingPanel({ pairing, serviceURL }: { pairing: MobilePairing; serviceURL: string }) {
  const labels = remoteAccessText()
  const [channel, setChannel] = useState<PairingChannel>('app')
  const now = useNow(1000)
  const left = Math.max(0, Math.round((pairing.expiresAt - now) / 1000))
  const answer = (access: MobileAccess | null) => void perform((rpc) => rpc.call('mobile.confirmPairing', { pairingId: pairing.id, access }))
  const cancel = () => void perform((rpc) => rpc.call('mobile.cancelPairing', {}))
  if (pairing.request) {
    const { request } = pairing
    return (
      <div className="mobile-pairing" role="alertdialog" aria-labelledby="mobile-confirm-title">
        <p id="mobile-confirm-title" className="settings-row-label">{t('MobileSettings.confirmTitle', { name: request.name })}</p>
        {!request.verified && <p className="mobile-code" aria-label={t('MobileSettings.codeLabel')}>{request.code.slice(0, 3)} {request.code.slice(3)}</p>}
        <p className="settings-row-description" role="status">{t(request.verified ? 'MobileSettings.codeVerified' : 'MobileSettings.confirmHint')}</p>
        {request.verified && <p className="settings-row-description">{t('MobileSettings.operateWarning')}</p>}
        <div className="mobile-pairing-actions">
          <button type="button" className="button" disabled={!request.verified} onClick={() => answer('view')}>{t('MobileSettings.allowView')}</button>
          <button type="button" className="button primary" disabled={!request.verified} onClick={() => answer('operate')}>{t('MobileSettings.allowOperate')}</button>
          <button type="button" className="button ghost" onClick={() => answer(null)}>{t('MobileSettings.refuse')}</button>
        </div>
      </div>
    )
  }
  const webLink = serviceURL + '/#pair=' + pairing.uri.slice('helico://pair?p='.length)
  const link = channel === 'web' ? webLink : pairing.uri
  return (
    <div className="mobile-pairing remote-pairing">
      <PairingQr appLink={pairing.uri} webLink={webLink} channel={channel} />
      <div className="mobile-pairing-text">
        <div className="remote-pairing-header">
          <span id="remote-pair-client-type" className="visually-hidden">{labels.clientType}</span>
          <Segmented labelId="remote-pair-client-type" value={channel}
            options={[{ value: 'app', label: labels.app }, { value: 'web', label: labels.web }]}
            onChange={setChannel} />
          <button type="button" className="button ghost" onClick={cancel}>{t('MobileSettings.cancel')}</button>
        </div>
        <div className="remote-pairing-hints">
          <p className="settings-row-label" aria-hidden={channel !== 'app'}>{t('MobileSettings.scan')}</p>
          <p className="settings-row-label" aria-hidden={channel !== 'web'}>{labels.webHint}</p>
        </div>
        <p className="settings-row-description remote-pairing-countdown">{t('MobileSettings.scanHint', { minutes: Math.floor(left / 60), seconds: String(left % 60).padStart(2, '0') })}</p>
        <div className="mobile-pairing-actions">
          <CopyButton text={link} label={t('MobileSettings.copyLink')}>{t('MobileSettings.copyLink')}</CopyButton>
          <a className="button" aria-hidden={channel !== 'web'} href={webLink} target="_blank" rel="noreferrer">{labels.pairInBrowser}</a>
        </div>
      </div>
    </div>
  )
}

function DeviceRow({ device }: { device: MobileDevice }) {
  const seen = device.online ? t('MobileSettings.online') : device.lastSeenAt ? t('MobileSettings.lastSeen', { ago: agoText(device.lastSeenAt) }) : t('MobileSettings.neverSeen')
  const revoke = async () => {
    const confirmed = await askConfirm({ message: t('MobileSettings.revokeConfirm', { name: device.name }), confirm: t('MobileSettings.revoke'), danger: true })
    if (confirmed) await perform((rpc) => rpc.call('mobile.revoke', { deviceId: device.id }))
  }
  return (
    <SettingsRow
      // The dot only adds to the words, which still say it is online.
      label={<span className="mobile-device-name">{device.online ? <span className="mobile-device-online" aria-hidden="true" /> : null}{device.name}</span>}
      description={`${platformName(device.platform)} · ${seen} · ${t('MobileSettings.pairedAgo', { ago: agoText(device.pairedAt) })}`}
      control={(labelId) => (
        <div className="mobile-device-controls">
          <Segmented
            labelId={labelId}
            value={device.access}
            options={[{ value: 'view', label: t('MobileSettings.view') }, { value: 'operate', label: t('MobileSettings.operate') }]}
            onChange={(access) => void perform((rpc) => rpc.call('mobile.setAccess', { deviceId: device.id, access }))}
          />
          <button type="button" className="button small" onClick={() => void revoke()}>{t('MobileSettings.revoke')}</button>
        </div>
      )}
    />
  )
}

function platformName(platform: MobileDevice['platform']): string {
  return platform === 'android' ? 'Android' : platform === 'ios' ? 'iOS' : platform === 'web' ? t('MobileSettings.web') : t('MobileSettings.otherPlatform')
}

function PushRow({ status }: { status: MobileStatus }) {
  const [draft, setDraft] = useState(status.pushUrl ?? '')
  useEffect(() => setDraft(status.pushUrl ?? ''), [status.pushUrl])
  const trimmed = draft.trim()
  const valid = trimmed === '' || /^https?:\/\/\S+$/i.test(trimmed)
  return (
    <SettingsRow
      label={t('MobileSettings.pushUrl')}
      description={t('MobileSettings.pushDescription')}
      control={(labelId) => (
        <form className="mobile-inline-form" onSubmit={(event) => {
          event.preventDefault()
          if (valid) void perform((rpc) => rpc.call('mobile.setPushUrl', { url: trimmed || null }))
        }}>
          <input className="input mobile-push" aria-labelledby={labelId} placeholder="https://ntfy.sh/…" value={draft} onChange={(event) => setDraft(event.target.value)} />
          <button type="submit" className="button" disabled={!valid || trimmed === (status.pushUrl ?? '')}>{t('MobileSettings.save')}</button>
        </form>
      )}
    />
  )
}
