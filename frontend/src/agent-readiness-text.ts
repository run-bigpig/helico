import { agentDescriptor, type AgentKind, type AgentReadiness } from '@helico/protocol'
import { t } from './i18n'

export function agentReadinessText(readiness: AgentReadiness, agent?: AgentKind): string {
  if (readiness.state === 'ready') {
    switch (readiness.via) {
      case 'account': return t('Readiness.accountReady')
      case 'api-key': return t('Readiness.apiKeyReady')
      case 'access-key': return t('Readiness.accessKeyReady')
      case 'external-provider': return t('Readiness.externalProviderReady')
      case 'provider': return t('Readiness.providerReady')
    }
  }
  if (readiness.state === 'provider-failed') return t('SetupGuide.providerFailed')
  if (readiness.state === 'unknown-auth' && agent && agentDescriptor(agent).setup === 'provider') return t('Readiness.unknownProvider')
  return t(`Readiness.${readiness.state}`)
}
