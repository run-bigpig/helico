import { useState } from 'react'
import { agentDescriptor, type AgentKind } from '@helico/protocol'
import { t } from '../i18n'
import { setChatSettings, useCore } from '../core-store'
import { agentSignedIn } from '../agent-accounts'
import { setPreference, usePreferences } from '../preferences'
import { Segmented, SettingsRow, Toggle } from './SettingsControls'
import { UsageAutomationSettings } from './UsageAutomationSettings'
import { ChevronDownIcon } from './icons'

export function AgentUsageSettings({ agent, expanded }: { agent: AgentKind; expanded: boolean }) {
  const signedIn = useCore((state) => agentSignedIn(agent, state.accounts, state.environment))
  const usage = useCore((state) => state.usage?.[agent])
  const automationSupported = useCore((state) => state.rpc?.features.includes('usage-analytics') === true)
  const automation = automationSupported && Boolean(agentDescriptor(agent).quotaAutomation)
  const hidden = usePreferences((state) => state.hiddenUsageAgents.includes(agent))
  const showUsage = usePreferences((state) => state.showUsage)
  const [automationOpen, setAutomationOpen] = useState(false)
  const hasQuota = signedIn && usage && usage.status !== 'signed-out' && usage.error !== 'auth-expired'

  if (!hasQuota && !automation) return null
  return (
    <div className="agent-settings-quota">
      <h4>{t('UsageSettings.agentSettings')}</h4>
      {hasQuota && <SettingsRow
        label={t('UsageSettings.showAgentBadge')}
        description={!showUsage ? t('UsageSettings.badgesDisabled') : undefined}
        control={(labelId) => <Toggle labelId={labelId} checked={!hidden} disabled={!showUsage} onChange={(next) => {
          const current = usePreferences.getState().hiddenUsageAgents
          setPreference('hiddenUsageAgents', next ? current.filter((entry) => entry !== agent) : [...new Set([...current, agent])])
        }} />}
      />}
      {automation && <details className="agent-settings-inline-disclosure" onToggle={(event) => setAutomationOpen(event.currentTarget.open)}>
        <summary>{t('UsageAnalytics.automation')}</summary>
        {expanded && automationOpen && <UsageAutomationSettings embedded agent={agent} />}
      </details>}
    </div>
  )
}

// Common preferences live with the external agents. Quota readings belong to each agent's badge.
export function UsageSettings() {
  const showUsage = usePreferences((state) => state.showUsage)
  const display = usePreferences((state) => state.usageDisplay)
  const advice = usePreferences((state) => state.quotaAdvice)
  const announcements = useCore((state) => state.chatSettings?.resetAnnouncements)
  return (
    <details className="agent-settings-group">
      <summary><span>{t('UsageSettings.commonSettings')}</span><ChevronDownIcon /></summary>
      <div className="agent-settings-common-quota">
        <SettingsRow
          label={t('UsageSettings.showBadges')}
          control={(labelId) => <Toggle labelId={labelId} checked={showUsage} onChange={(next) => setPreference('showUsage', next)} />}
        />
        <SettingsRow
          label={t('SettingsPage.percentageDisplay')}
          description={t('SettingsPage.changesTheDisplayedNumberOnlyLowQuotaWarning')}
          control={(labelId) => <Segmented
            labelId={labelId}
            value={display}
            onChange={(next) => setPreference('usageDisplay', next)}
            options={[
              { value: 'used', label: t('SettingsPage.used') },
              { value: 'remaining', label: t('SettingsPage.remaining') }
            ]}
          />}
        />
        <SettingsRow
          label={t('SettingsPage.quotaAdviceAndAlerts')}
          description={t('SettingsPage.estimateUsagePaceAgainstResetTimesShowAdvice')}
          control={(labelId) => <Toggle labelId={labelId} checked={advice} onChange={(next) => setPreference('quotaAdvice', next)} />}
        />
        {announcements !== undefined && <SettingsRow
          label={t('SettingsPage.showServiceWideResetAnnouncements')}
          description={t('SettingsPage.showUpcomingAndRecentResetsWhenServicesSuch')}
          control={(labelId) => <Toggle labelId={labelId} checked={announcements} onChange={(next) => void setChatSettings({ resetAnnouncements: next })} />}
        />}
      </div>
    </details>
  )
}
