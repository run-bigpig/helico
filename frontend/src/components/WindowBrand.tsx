import { t, useLocale } from '../i18n'
import { setPreference, usePreferences } from '../preferences'
import { useShortcutLabel } from '../keyboard-shortcuts'
import helicoLogo from '../assets/helico.webp'
import { MenuLayoutIcon } from './icons'

export function toggleSidebar(): void {
  setPreference('sidebarMenuCollapsed', !usePreferences.getState().sidebarMenuCollapsed)
}

// The app's name and the sidebar's switch, in the title bar beside the traffic lights. It stays
// put whether the sidebar shows or not, so the switch is always where it was.
export function WindowBrand() {
  useLocale((state) => state.locale)
  const hidden = usePreferences((s) => s.sidebarMenuCollapsed)

  const shortcut = useShortcutLabel('toggle-sidebar')

  const label = hidden ? t('WindowBrand.expandSidebar') : t('WindowBrand.collapseSidebar')
  return (
    <div className="window-brand">
      <span className="window-brand-name">
        <img src={helicoLogo} alt="" width={22} height={22} draggable={false} />
        {t('WindowBrand.appName')}
      </span>
      <button
        type="button"
        className="icon-button window-brand-toggle"
        aria-label={label}
        aria-pressed={!hidden}
        aria-controls="sidebar"
        data-tooltip={[label, shortcut].filter(Boolean).join(' · ')}
        data-tooltip-align="start"
        onClick={toggleSidebar}
      >
        <MenuLayoutIcon collapsed={hidden} />
      </button>
    </div>
  )
}
