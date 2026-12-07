import { useEffect, useState, type ReactNode } from 'react'
import { useCore } from '../core-store'
import { t, useLocale } from '../i18n'
import helicoLogo from '../assets/helico.webp'
import { CheckIcon } from './icons'
import './startup-screen.css'

const steps = ['connecting', 'sessions', 'workspace', 'agents'] as const

export function StartupGate({ children }: { children: ReactNode }) {
  const phase = useCore((state) => state.startupPhase)
  return phase === 'ready' ? children : <StartupScreen />
}

export function StartupScreen() {
  useLocale((state) => state.locale)
  const phase = useCore((state) => state.startupPhase)
  const error = useCore((state) => state.startupError)
  const waiting = useCore((state) => state.connection === 'waiting-for-core')
  const [slow, setSlow] = useState(false)

  useEffect(() => {
    const timer = window.setTimeout(() => setSlow(true), 10_000)
    return () => window.clearTimeout(timer)
  }, [])

  const current = phase === 'ready' ? steps.length : steps.findIndex((step) => step === phase)
  const status = waiting ? t('StartupScreen.waiting') : t(`StartupScreen.${steps[current] ?? 'connecting'}`)

  return (
    <main className="startup-screen" aria-label={t('StartupScreen.starting')}>
      <div className="startup-screen-drag" aria-hidden="true" />
      <div className="startup-screen-content">
        <div className="startup-screen-brand">
          <img src={helicoLogo} alt="" width={76} height={76} draggable={false} />
          <h1>{t('WindowBrand.appName')}</h1>
        </div>
        <ol className="startup-screen-steps" aria-label={t('StartupScreen.progress')}>
          {steps.map((step, index) => {
            const state = index < current ? 'complete' : index === current ? 'active' : 'pending'
            return (
              <li key={step} data-state={state} aria-current={state === 'active' ? 'step' : undefined}>
                <span className="startup-screen-indicator" aria-hidden="true">
                  {state === 'complete' ? <CheckIcon /> : <span />}
                </span>
                <span>{t(`StartupScreen.${step}`)}</span>
              </li>
            )
          })}
        </ol>
        <span className="startup-screen-announcement" role="status">{status}</span>
      </div>
      {(slow || error) && (
        <div className="startup-screen-notice" role="status">
          <p>{error ? t('StartupScreen.retrying') : waiting ? t('StartupScreen.waiting') : t('StartupScreen.takingLonger')}</p>
          {error && <p className="startup-screen-error">{error}</p>}
        </div>
      )}
    </main>
  )
}
