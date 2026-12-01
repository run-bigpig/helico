import type { UiLocale } from '@helico/protocol'
import zh from '../../docs/GETTING-STARTED.md?raw'
import en from '../../docs/GETTING-STARTED.en.md?raw'
import { t } from './i18n'

const images = import.meta.glob<string>('../../docs/assets/guide/*.png', { eager: true, query: '?url', import: 'default' })

export function guideImage(path: string): string | undefined {
  return images[`../../docs/${path}`]
}

// The guide's own heading names the page; the rest is its body.
export function guidePage(text: string): { title: string; body: string } {
  const match = /^# (.+)\n+/.exec(text)
  const title = match?.[1]
  return match && title ? { title, body: text.slice(match[0].length) } : { title: t('GuideView.guide'), body: text }
}

export function guideFor(locale: UiLocale): { title: string; body: string } {
  return guidePage(locale === 'en' ? en : zh)
}

// `helico:settings/<section>`: a place in Settings the guide names, opened by a click in the app.
// GitHub drops a link of an unknown scheme and shows its text, so the guide still reads there.
export function guideSettingsSection(href: string): string | null {
  return /^helico:settings\/([a-z-]+)$/.exec(href)?.[1] ?? null
}
