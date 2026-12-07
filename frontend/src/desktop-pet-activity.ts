import { actionableItems, unseenConversations, type ActionableItem, type ActionableTarget, type Snapshot } from './attention'
import type { Mood } from './pet-brain'
import { islandActivity } from './request-popup'
import type { ScheduledRun } from '@helico/protocol'

export type DesktopPetSignal = 'idle' | 'running' | 'approval' | 'question' | 'reply' | 'review' | 'failed'
export type DesktopPetActivity = {
  mood: Mood
  signal: DesktopPetSignal
  title: string
  revision: string
  target: ActionableTarget | null
}

const idle: DesktopPetActivity = { mood: 'idle', signal: 'idle', title: '', revision: '', target: null }

function activityTarget({ target, conversationId }: { target: ActionableTarget; conversationId: string | null }): ActionableTarget {
  return target.kind === 'task' && conversationId ? { ...target, conversationId } : target
}

export function desktopPetActivity(snapshot: (Snapshot & {
  schedules?: readonly ScheduledRun[]
  viewedFailures?: Readonly<Record<string, number>>
}) | null): DesktopPetActivity {
  if (!snapshot) return idle
  const items = actionableItems(snapshot)
  const waiting = (item: ActionableItem): DesktopPetActivity => ({
    mood: 'waiting', signal: item.request?.kind === 'approval' || (!item.request && item.primaryReason === 'awaiting') ? 'approval' : 'question',
    title: item.title, target: activityTarget(item), revision: item.request ? `${item.request.requestId}:${item.request.open}` : '',
  })
  const needsInput = items.find((item) => item.primaryReason === 'awaiting' || (item.primaryReason === 'reply' && item.request))
  if (needsInput) return waiting(needsInput)
  const failed = items.find((item) => {
    if (item.primaryReason !== 'crashed') return false
    const id = item.conversationId
    const exit = id ? snapshot.conversations[id]?.lastExit : undefined
    return !id || !exit || snapshot.viewedFailures?.[id] !== exit.at
  })
  if (failed) {
    const conversation = failed.conversationId ? snapshot.conversations[failed.conversationId] : undefined
    return { mood: 'failed', signal: 'failed', title: failed.title, target: activityTarget(failed), revision: String(conversation?.lastExit?.at ?? '') }
  }
  const chats = islandActivity(snapshot, new Set(unseenConversations(snapshot)))
  const reply = chats.find((entry) => entry.state === 'replied')
  if (reply) return { mood: 'review', signal: 'reply', title: reply.title, target: activityTarget(reply), revision: '' }
  const review = items.find((item) => item.reasons.includes('review'))
  if (review) return { mood: 'review', signal: 'review', title: review.title, target: activityTarget(review), revision: '' }
  const running = chats.find((entry) => entry.state === 'running')
  if (running) return { mood: 'running', signal: 'running', title: running.title, target: activityTarget(running), revision: '' }
  const readyForReply = items.find((item) => item.primaryReason === 'reply')
  return readyForReply ? waiting(readyForReply) : idle
}
