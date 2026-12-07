import { attentionCount, noticesBetween, unseenConversations, type Notice } from './attention'
import { maximizedUtilityPanel, openAttentionItem, openConversationTarget, openUsageCard, selectTask, setInboxOpen, setInboxTab, setInspectorOpen, setRoutinesOpen, setTaskInspectorTab, useCore } from './core-store'
import { prNoticesBetween } from './pr-notices'
import { canNotify, canShowIsland, canShowRequestPopup, notify, onNotificationClick, setBadge, setRequestPopupMode, tellRequestPopupAttention, wantRequestPopup, whenMainWindowIsAway } from './desktop-bridge'
import { inboxNoticesBetween } from './inbox-news'
import { currentInstalledAgents } from './installed-agents'
import { usePreferences, type Preferences } from './preferences'
import { quotaNoticesBetween } from './quota-notices'
import { newlyWaiting } from './request-popup'
import { routineNoticesBetween } from './routines'
import { scheduleNoticesBetween } from './schedules'
import { activeInboxes } from './source-inboxes'

// Tells the user what happened while they were away: a system notification when the window is
// not in front, and the count of what waits on them on the dock icon; an agent held up on them,
// on the card at the top of the screen (request-popup.ts) when that is on. Reads the store from
// outside React, so a change is told of once however many views show it.
export function startNotifications(): void {
  startRequestPopup()
  if (!canNotify()) return
  let prev = useCore.getState()
  let badge = -1
  useCore.subscribe((next) => {
    if (next.conversations !== prev.conversations || next.tasks !== prev.tasks || next.unseen !== prev.unseen || next.routines !== prev.routines) {
      const count = attentionCount(next)
      if (count !== badge) {
        badge = count
        setBadge(count)
      }
    }
    const notices: Notice[] = []
    const enabled = usePreferences.getState().notifications
    if (next.conversations !== prev.conversations && enabled) {
      notices.push(...noticesBetween(prev, next, !popupOn(), !islandUp()))
    }
    if (next.schedules !== prev.schedules && enabled) {
      notices.push(...scheduleNoticesBetween(prev.schedules, next.schedules))
    }
    if (next.routines !== prev.routines && enabled) {
      notices.push(...routineNoticesBetween(prev.routines, next.routines))
    }
    if (next.inboxes !== prev.inboxes && enabled) {
      notices.push(...inboxNoticesBetween(prev.inboxes, activeInboxes(next.sources, next.inboxes)))
    }
    if (next.pullRequests !== prev.pullRequests && enabled) {
      notices.push(...prNoticesBetween(prev.pullRequests, next.pullRequests, next.tasks))
    }
    // Advice seen while the window is in front counts as told: the usage bar shows it there.
    if (next.usage !== prev.usage && usePreferences.getState().quotaAdvice) {
      const quotaNotices = quotaNoticesBetween(prev.usage, next.usage, Date.now(), sentAdvice, currentInstalledAgents())
      saveSentAdvice()
      if (enabled) notices.push(...quotaNotices)
    }
    prev = next
    if (notices.length) whenMainWindowIsAway(() => {
      if (usePreferences.getState().notifications) notices.forEach(notify)
    })
  })
  onNotificationClick((target) => {
    if (target.kind === 'task') {
      if (target.conversationId) openAttentionItem({ target, conversationId: target.conversationId })
      else selectTask(target.id)
    }
    else if (target.kind === 'pullRequest') { selectTask(target.taskId); setInspectorOpen(true); setTaskInspectorTab('pullRequest') }
    else if (target.kind === 'conversation') openConversationTarget(target.id)
    else if (target.kind === 'usage') openUsageCard(target.agent)
    else if (target.kind === 'inbox') {
      setInboxOpen(true)
      setInboxTab(target.key)
    } else setRoutinesOpen(true, 'routines')
    if ((target.kind === 'task' || target.kind === 'conversation') && maximizedUtilityPanel(useCore.getState())) {
      useCore.setState({ browserMaximized: false, terminalMaximized: false, portsMaximized: false, filesMaximized: false, gitMaximized: false })
    }
  })
}

// The quota advice already told of, kept across restarts so a relaunch does not tell it again.
// Only a convenience: without storage it is told again once per launch.
const SENT_ADVICE_KEY = 'helico.quotaAdviceSent'
const SENT_ADVICE_MAX = 200
const sentAdvice = loadSentAdvice()

function loadSentAdvice(): Set<string> {
  try {
    const saved: unknown = JSON.parse(localStorage.getItem(SENT_ADVICE_KEY) ?? '[]')
    return new Set(Array.isArray(saved) ? saved.filter((key) => typeof key === 'string') : [])
  } catch {
    return new Set()
  }
}

function saveSentAdvice(): void {
  try {
    localStorage.setItem(SENT_ADVICE_KEY, JSON.stringify([...sentAdvice].slice(-SENT_ADVICE_MAX)))
  } catch {
    // Storage is blocked or full; the set in memory still holds for this launch.
  }
}

const popupOn = () => canShowRequestPopup() && usePreferences.getState().island !== 'off'
// The island is up at the notch, showing what waits and what replied: those need no notification.
const islandUp = () => canShowIsland() && usePreferences.getState().island === 'always'

// The card comes up for a request that arrives while the user is elsewhere, and goes when the
// setting is turned off; main puts it away when the window is back in front. Kept always, main
// holds the island up by itself and the card only expands it; the island hears from here which
// replies the user has not looked at, since only this window knows what it showed them.
function startRequestPopup(): void {
  if (!canShowRequestPopup()) return
  const tell = (island: Preferences['island']) => setRequestPopupMode(island === 'always' ? 'always' : 'requests')
  tell(usePreferences.getState().island)
  let told = ''
  const tellUnseen = (s: Parameters<typeof unseenConversations>[0]) => {
    const unseen = unseenConversations(s)
    const key = unseen.join('\n')
    if (key === told) return
    told = key
    tellRequestPopupAttention(unseen)
  }
  tellUnseen(useCore.getState())
  useCore.subscribe((next, prev) => {
    if (next.conversations !== prev.conversations && popupOn() && newlyWaiting(prev.conversations, next.conversations)) {
      whenMainWindowIsAway(() => { if (popupOn()) wantRequestPopup(true) })
    }
    if (next.conversations !== prev.conversations || next.unseen !== prev.unseen || next.tasks !== prev.tasks) tellUnseen(next)
  })
  usePreferences.subscribe((next, prev) => {
    if (next.island === prev.island) return
    tell(next.island)
    if (next.island === 'off') wantRequestPopup(false)
  })
}
