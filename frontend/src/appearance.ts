import { setNativeTheme } from './desktop-bridge'
import { photoBackgroundStyle } from './photo-background'
import { usePreferences, type Preferences } from './preferences'

const systemDark = window.matchMedia('(prefers-color-scheme: dark)')

// Palette tokens and the workspace photo are shared by the main window and detached panels.
function apply(preferences: Preferences): void {
  const { theme, palette, backdrop, backgroundPhoto } = preferences
  const root = document.documentElement
  if (theme === 'system') delete root.dataset.theme
  else root.dataset.theme = theme
  root.dataset.palette = palette
  if (backdrop === 'photo' && backgroundPhoto) root.dataset.backdrop = 'photo'
  else delete root.dataset.backdrop
  for (const name of ['--background-photo', '--background-overlay', '--background-blur', '--background-size']) root.style.removeProperty(name)
  for (const [name, value] of Object.entries(photoBackgroundStyle(preferences))) root.style.setProperty(name, String(value))
}

export function startAppearance(): void {
  apply(usePreferences.getState())
  setNativeTheme(usePreferences.getState().theme)
  usePreferences.subscribe((next, previous) => {
    if (next.theme !== previous.theme || next.palette !== previous.palette || next.backdrop !== previous.backdrop
      || next.backgroundPhoto !== previous.backgroundPhoto || next.backgroundOverlay !== previous.backgroundOverlay
      || next.backgroundBlur !== previous.backgroundBlur || next.backgroundFit !== previous.backgroundFit) apply(next)
    if (next.theme !== previous.theme) setNativeTheme(next.theme)
  })
}

export function isDarkTheme(): boolean {
  return getComputedStyle(document.documentElement).colorScheme === 'dark'
}

// Background changes also update terminal transparency.
export function onThemeChange(listener: () => void): () => void {
  systemDark.addEventListener('change', listener)
  const unsubscribe = usePreferences.subscribe((next, previous) => {
    if (next.theme !== previous.theme || next.palette !== previous.palette || next.backdrop !== previous.backdrop) {
      listener()
    }
  })
  return () => {
    systemDark.removeEventListener('change', listener)
    unsubscribe()
  }
}
