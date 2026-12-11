import { getLocale } from '../../i18n'
import type { DesktopPetBridge } from '../../desktop-pet'
import type { NativeFileDrop } from '../../desktop-bridge'
import { nativeLocalPathForFile, nativePathForFile, registerNativeFiles } from '../../native-file-paths'
import { matchesShortcut, ShortcutAction, ShortcutSettings, shortcutWorksInBrowser } from '../../../../shared/keyboard-shortcuts'
import { browserPresentation } from './browser-presentation'

type NativeWindow = Window & {
  chrome?: { webview?: unknown }
  webkit?: { messageHandlers?: { external?: unknown } }
}

function followAutoHideMenu(setVisible: (visible: boolean | null) => Promise<boolean>): void {
  let bareAlt = false
  let visible = false
  let update = Promise.resolve()
  const change = (show: boolean | null) => {
    update = update.then(async () => { visible = await setVisible(show) }).catch(() => {})
  }
  window.addEventListener('keydown', (event) => {
    if (event.repeat) return
    bareAlt = event.key === 'Alt' && !event.ctrlKey && !event.shiftKey && !event.metaKey && !event.getModifierState('AltGraph')
    if (event.key === 'Escape' && visible && !event.defaultPrevented) change(false)
  })
  window.addEventListener('keyup', (event) => {
    if (event.key !== 'Alt') return
    if (bareAlt && !event.defaultPrevented) {
      event.preventDefault()
      change(null)
    }
    bareAlt = false
  })
  window.addEventListener('blur', () => { bareAlt = false })
  window.addEventListener('pointerdown', () => { if (visible) change(false) }, { capture: true })
}

export async function installDesktopBridge(): Promise<void> {
  const native = window as NativeWindow
  if (!native.chrome?.webview && !native.webkit?.messageHandlers?.external) return

  const { Events } = await import('@wailsio/runtime')
  const desktop = await import('../../../bindings/helico/internal/desktop/bridge')
  const updates = await import('../../../bindings/helico/internal/desktop/updates')
  const browser = await import('../../../bindings/helico/internal/desktop/browserview')
  const files = await import('../../../bindings/helico/internal/system/files')
  const notices = await import('../../../bindings/helico/internal/system/notices')
  const { QRModules } = await import('../../../bindings/helico/internal/system/qr')
  const panels = await import('../../../bindings/helico/internal/windows/panels')
  const menu = await import('../../../bindings/helico/internal/windows/appmenu')
  const theme = await import('../../../bindings/helico/internal/windows/theme')
  const titleBar = await import('../../../bindings/helico/internal/windows/titlebar')
  const requestPopup = await import('../../../bindings/helico/internal/windows/requestpopup')
  const pluginPages = await import('../../../bindings/helico/internal/content/pluginpages')

  const [platform, projectRepository] = await Promise.all([desktop.Platform(), desktop.ProjectRepository()])
  const pet = platform === 'win32' ? await import('../../../bindings/helico/internal/windows/desktoppet') : undefined
  const desktopPet: DesktopPetBridge | undefined = pet && {
    ...pet,
    State: () => pet.State() as ReturnType<DesktopPetBridge['State']>,
    onDisplay: (listener) => Events.On('helico:desktop-pet-display', ({ data }) => listener(data)),
    onState: (listener) => Events.On('helico:desktop-pet-state', ({ data }) => listener(data)),
    onGesture: (listener) => Events.On('helico:desktop-pet-gesture', ({ data }) => listener(data)),
    onGaze: (listener) => Events.On('helico:desktop-pet-gaze', ({ data }) => listener(data ?? null)),
  }
  const shortcutPlatform = platform === 'win32' || platform === 'darwin' ? platform : 'linux'
  if (platform !== 'darwin') followAutoHideMenu(menu.SetVisible)
  let titleBarUpdate = Promise.resolve()
  let themeUpdate = Promise.resolve()
  let popupLayoutUpdate = Promise.resolve()
  const noticeListeners = new Set<(target: unknown) => void>()
  let noticeDelivery = Promise.resolve()
  const receiveNoticeTargets = () => {
    if (!noticeListeners.size) return
    noticeDelivery = noticeDelivery.then(async () => {
      if (!noticeListeners.size) return
      const targets = await notices.TakeNoticeTargets()
      for (const target of targets ?? []) {
        for (const listener of noticeListeners) listener(target)
      }
    }).catch(() => {})
  }
  Events.On('helico:notification-click', receiveNoticeTargets)
  window.addEventListener('focus', receiveNoticeTargets)
  document.addEventListener('visibilitychange', () => {
    if (!document.hidden) receiveNoticeTargets()
  })
  let browserShortcuts = ShortcutSettings.parse({})
  const browserEvents = new EventTarget()
  const presentation = browserPresentation(browser.Attach, browser.Detach)
  Events.On('helico:browser-surface-revoked', ({ data }) => {
    if (typeof data === 'string') presentation.revoke(data)
  })
  const onBrowserEvent = (name: string, listener: (data: unknown) => void) => {
    const receive = (event: Event) => listener((event as CustomEvent).detail)
    browserEvents.addEventListener(name, receive)
    return () => browserEvents.removeEventListener(name, receive)
  }
  window.helico = {
    platform,
    desktopPet,
    projectRepository,
    setLanguage: menu.SetLanguage,
    setTheme: (value) => {
      const update = themeUpdate.then(() => theme.SetTheme(value))
      themeUpdate = update.catch(() => {})
      return update
    },
    appVersion: desktop.AppVersion,
    getCoreEndpoint: desktop.GetCoreEndpoint,
    backendLocation: desktop.BackendLocation,
    backendAccess: desktop.BackendAccess,
    setBackendLocation: (value) => desktop.SetBackendLocation(value as Parameters<typeof desktop.SetBackendLocation>[0]),
    updateState: updates.UpdateState,
    checkForUpdate: updates.CheckForUpdate,
    installUpdate: updates.InstallUpdate,
    skipUpdate: updates.SkipUpdate,
    setUpdateAutomatic: updates.SetUpdateAutomatic,
    setUpdatePrerelease: updates.SetUpdatePrerelease,
    onUpdate: (listener) => Events.On('helico:app-update', ({ data }) => listener(data)),
    pickFolder: (defaultPath, title) => files.PickFolder(defaultPath ?? '', title ?? '', getLocale()),
    pathForFile: nativePathForFile,
    localPathForFile: nativeLocalPathForFile,
    pickLocalFiles: async () => {
      const picked = await files.PickLocalFiles(getLocale())
      if (picked) registerNativeFiles(picked)
      return picked
    },
    readClipboardImage: platform === 'linux' ? files.ReadClipboardImage : undefined,
    writeClipboardImage: platform === 'linux' ? files.WriteClipboardImage : undefined,
    readLocalDropImage: files.ReadLocalDropImage,
    saveImage: (filename, data) => files.SaveImage(filename, data, getLocale()),
    putDropped: (path) => files.PutDropped(path, getLocale()),
    pickPlugin: (kind) => files.PickPlugin(kind, getLocale()),
    browserShow: (tabId) => presentation.show(typeof tabId === 'string' ? tabId : null),
    browserBounds: presentation.setBounds,
    browserOccluded: (occluded) => presentation.setOccluded(occluded === true),
    browserHomepage: files.BrowserHomepage,
    bookmarkSources: files.BookmarkSources,
    readBookmarks: files.ReadBookmarks,
    pickBookmarksFile: () => files.PickBookmarksFile(getLocale()),
    visualizationCreate: (document) => pluginPages.CreateVisualization(document),
    visualizationRemove: pluginPages.RemoveVisualization,
    previewCreate: pluginPages.CreatePreview,
    htmlPreviewCreate: pluginPages.CreateHTMLPreview,
    previewRemove: pluginPages.RemovePreview,
    syncPanelShortcuts: (settings) => {
      const parsed = ShortcutSettings.safeParse(settings)
      if (parsed.success) browserShortcuts = parsed.data
    },
    onBrowserFocused: (listener) => onBrowserEvent('focus', listener),
    onBrowserShortcut: (listener) => onBrowserEvent('shortcut', listener),
    browserSurface: {
      presentation,
      attach: browser.Attach,
      detach: browser.Detach,
      frame: async (token, viewport) => {
        const frame = await browser.Frame(token, viewport)
        if (frame.jpeg === null) throw new Error('Browser frame unavailable')
        return { jpeg: frame.jpeg, viewport: frame.viewport }
      },
      input: (token, event) => browser.Input(token, {
        x: 0, y: 0, deltaX: 0, deltaY: 0, button: 0, buttons: 0, clicks: 0, modifiers: 0, text: '', key: '', ...event,
      }),
      focusChanged: (tabId, focused) => {
        browserEvents.dispatchEvent(new CustomEvent('focus', { detail: { tabId, focused } }))
      },
      shortcut: (event) => {
        const action = ShortcutAction.options.find((candidate) => shortcutWorksInBrowser(candidate) &&
          matchesShortcut(candidate, event, browserShortcuts, shortcutPlatform))
        if (!action) return false
        if (!event.repeat) browserEvents.dispatchEvent(new CustomEvent('shortcut', { detail: { kind: action } }))
        return true
      },
    },
    pluginPageCreate: (page) => pluginPages.Create(page),
    pluginPageRemove: pluginPages.Remove,
    revealFile: files.RevealFile,
    openFile: (path) => files.OpenFile(path, getLocale()),
    openWithApps: files.OpenWithApps,
    openWith: (path, app) => files.OpenWith(path, app, getLocale()),
    qrModules: async (text) => {
      const modules = await QRModules(text)
      if (!modules || modules.some((row) => row === null)) throw new Error('Invalid QR matrix')
      return modules.filter((row) => row !== null)
    },
    notify: (value) => notices.Notify(value as Parameters<typeof notices.Notify>[0]),
    mainWindowActive: desktop.MainWindowActive,
    setBadge: notices.SetBadge,
    onNotificationClick: (listener) => {
      const subscription = (target: unknown) => listener(target)
      noticeListeners.add(subscription)
      receiveNoticeTargets()
      return () => { noticeListeners.delete(subscription) }
    },
    requestPopup: requestPopup.Want,
    requestPopupDefaultMode: requestPopup.DefaultMode,
    requestPopupMode: requestPopup.SetMode,
    requestPopupAttention: (unseen) => void requestPopup.SetAttention(unseen).catch(() => {}),
    onRequestPopupAttention: (listener) => Events.On('helico:request-popup-attention', ({ data }) => listener(data)),
    onRequestPopupWanted: (listener) => Events.On('helico:request-popup-wanted', ({ data }) => {
      if (typeof data === 'boolean') listener(data)
    }),
    onRequestPopupGeometry: (listener) => Events.On('helico:request-popup-geometry', ({ data }) => listener(data)),
    requestPopupReady: () => void requestPopup.Ready().catch(() => {}),
    requestPopupLayout: ({ visible, height }) => {
      // A late hide must not overwrite a newer layout from the renderer.
      popupLayoutUpdate = popupLayoutUpdate.then(() => requestPopup.Layout(visible, height)).catch(() => {})
    },
    requestPopupInteractive: (interactive) => {
      if (typeof interactive === 'boolean') void requestPopup.SetInteractive(interactive).catch(() => {})
    },
    openFromRequestPopup: (target) => requestPopup.OpenTarget(target ?? null),
    openPanelWindow: (kind, commands) => panels.OpenPanelWindow(kind, commands as unknown[]),
    focusPanelWindow: panels.FocusPanelWindow,
    closePanelWindow: panels.ClosePanelWindow,
    sendPanelCommand: (kind, command) => void panels.SendPanelCommand(kind, command).catch(() => {}),
    onPanelWindows: (listener) => Events.On('helico:panel-windows', ({ data }) => listener(data)),
    onPanelCommand: (listener) => Events.On('helico:panel-command', ({ data }) => listener(data)),
    onPanelRequestClose: (listener) => Events.On('helico:panel-request-close', () => listener()),
    dockPanelWindow: (payload) => void panels.DockPanelWindow(payload).catch(() => {}),
    hidePanelWindow: (payload) => void panels.HidePanelWindow(payload).catch(() => {}),
    panelHostReady: () => void panels.PanelHostReady().catch(() => {}),
    panelReceipt: (receipt) => {
      const value = receipt as { id: number; accepted: boolean }
      void panels.PanelReceipt(value.id, value.accepted).catch(() => {})
    },
    sendPanelQuote: panels.SendPanelQuote,
    sendPanelBrowserContext: panels.SendPanelBrowserContext,
    forwardPanelShortcut: (shortcut) => void panels.ForwardPanelShortcut(shortcut).catch(() => {}),
    onPanelShortcut: (listener) => Events.On('helico:panel-shortcut', ({ data }) => listener(data)),
    compactTitleBar: (compact) => {
      if (typeof compact !== 'boolean') return
      titleBarUpdate = titleBarUpdate.then(() => titleBar.Compact(compact)).catch(() => {})
    },
    onFullScreenChange: (listener) => {
      let last: boolean | undefined
      let active = true
      const update = (data: unknown) => {
        if (active && typeof data === 'boolean' && data !== last) {
          last = data
          listener(data)
        }
      }
      const off = Events.On('helico:fullscreen', ({ data }) => update(data))
      void titleBar.Fullscreen().then((data) => { if (last === undefined) update(data) }).catch(() => {})
      return () => { active = false; off() }
    }
  }
  Events.On('helico:file-drop', ({ data }) => {
    const drop = data as NativeFileDrop
    const target = document.getElementById(drop.target)
    if (!target) return
    registerNativeFiles(drop.files)
    target.dispatchEvent(new CustomEvent('helico:file-drop', { detail: drop, bubbles: true }))
  })
}
