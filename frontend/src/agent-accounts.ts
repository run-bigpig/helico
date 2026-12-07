import { getLocale, t } from './i18n'
import { agentDescriptor, activeAccount, DEFAULT_ACCOUNT, type AgentAccount, type AgentAccounts, type AgentKind, type Environment } from '@helico/protocol'

export function agentSignedIn(agent: AgentKind, accounts: AgentAccounts | null, environment: Environment | null): boolean {
  const accountId = activeAccount(accounts, agent)
  const account = accounts?.accounts.find((entry) => entry.agent === agent && entry.id === accountId)
  return account ? account.signedIn : environment?.checks.find((check) => check.tool === agent)?.signedIn === true
}

// What the user calls an account: their name for it, else who signed in, else which it is.
export function accountName(account: Pick<AgentAccount, 'id' | 'label' | 'email'>): string {
  return account.label || account.email || (account.id === DEFAULT_ACCOUNT ? t('AgentAccounts.own') : t('AgentAccounts.unnamed', { value1: account.id }))
}

export function accountsOf(accounts: AgentAccounts | null, agent: AgentKind): AgentAccount[] {
  return accounts?.accounts.filter((account) => account.agent === agent) ?? []
}

// An account's name where the agent has more than one to tell apart; null where it has just one.
export function shownAccountName(accounts: AgentAccounts | null, agent: AgentKind, id: string | null | undefined): string | null {
  const own = accountsOf(accounts, agent)
  const account = own.length > 1 && id ? own.find((each) => each.id === id) : undefined
  return account ? accountName(account) : null
}

// What a row says of an account besides its name: the edition its API key is for, else who signed in.
export function accountDetail(account: AgentAccount): string | null {
  if (!account.edition) return account.label ? account.email : null
  const edition = agentDescriptor(account.agent, getLocale()).accountKeys?.editions.find((each) => each.id === account.edition)?.label ?? account.edition
  return t('AgentAccounts.keyAccount', { value1: edition })
}
