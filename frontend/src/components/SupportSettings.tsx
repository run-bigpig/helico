import { useEffect, useState } from 'react'
import { t } from '../i18n'
import { projectGitHubURL } from '../desktop-bridge'
import { ProjectStarSettings } from './ProjectStarSettings'
import { SettingsGroup, SettingsRow } from './SettingsControls'
import { CheckIcon, CopyIcon } from './icons'

export function SupportSettings() {
  const projectURL = projectGitHubURL()
  const [result, setResult] = useState<'idle' | 'success' | 'error'>('idle')
  const [copiedAt, setCopiedAt] = useState<number | null>(null)
  const [copying, setCopying] = useState(false)

  useEffect(() => {
    if (copiedAt === null) return
    const timer = setTimeout(() => setCopiedAt(null), 3000)
    return () => clearTimeout(timer)
  }, [copiedAt])

  const share = async () => {
    if (copying || !projectURL) return
    setCopying(true)
    try {
      await navigator.clipboard.writeText(t('SupportSettings.shareText', { url: projectURL }))
      setResult('success')
      setCopiedAt(Date.now())
    } catch {
      setResult('error')
      setCopiedAt(null)
    } finally {
      setCopying(false)
    }
  }

  if (!projectURL) return <p className="settings-note">{t('SupportSettings.repositoryUnavailable')}</p>

  return <>
    <SettingsGroup>
      <SettingsRow label={t('SupportSettings.feedback')} description={t('SupportSettings.feedbackDescription')} control={() => (
        <a className="button support-feedback-link" href={`${projectURL}/issues/new`} target="_blank" rel="noreferrer">{t('SupportSettings.openFeedback')}</a>
      )} />
    </SettingsGroup>
    <SettingsGroup title={t('SupportSettings.project')}>
      <ProjectStarSettings projectURL={projectURL} />
      <SettingsRow label={t('SupportSettings.share')} description={<>
        {t('SupportSettings.shareDescription')}
        <span className="support-share-status" role="status" aria-atomic="true" data-error={result === 'error' || undefined}>
          {result === 'success' ? t('SupportSettings.shareThanks') : result === 'error' ? t('SupportSettings.shareFailed') : null}
        </span>
      </>} control={() => (
        <button type="button" className="button support-share-button" disabled={copying} onClick={() => void share()}>
          {copiedAt !== null ? <CheckIcon /> : <CopyIcon />}
          {t(copiedAt !== null ? 'BranchStatus.copied' : 'SupportSettings.copyShare')}
        </button>
      )} />
      <SettingsRow label={t('SettingsPage.projectWebsite')} control={() => (
        <a className="settings-project-link" href={projectURL} target="_blank" rel="noreferrer">{projectURL}</a>
      )} />
    </SettingsGroup>
  </>
}
