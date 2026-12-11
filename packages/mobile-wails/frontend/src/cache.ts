import { Conversation, Task, rpcSchemas } from '@helico/protocol'
import type { RemoteWorkspaceCache } from '@helico/remote-client'

const maxBytes = 3 * 1024 * 1024
const chatPage = rpcSchemas['conversations.chatItems'].result

export function parseCache(value: unknown, key: string): RemoteWorkspaceCache | undefined {
  if (!value || typeof value !== 'object' || !('conversations' in value) || !('chats' in value)) return
  const legacy = !('computerId' in value) && !('tasks' in value)
  if (!legacy && (!('computerId' in value) || value.computerId !== key)) return
  if (!Array.isArray(value.conversations) || (!legacy && (!('tasks' in value) || !Array.isArray(value.tasks)))) return
  if (!value.chats || typeof value.chats !== 'object' || Array.isArray(value.chats)) return
  const conversations = value.conversations.flatMap((entry: unknown) => {
    const parsed = Conversation.safeParse(entry)
    return parsed.success ? [parsed.data] : []
  })
  const tasks = 'tasks' in value ? Task.array().safeParse(value.tasks) : undefined
  const chats: RemoteWorkspaceCache['chats'] = {}
  for (const conversation of conversations) {
    if (!Object.hasOwn(value.chats, conversation.id)) continue
    const raw = Reflect.get(value.chats, conversation.id)
    const page = chatPage.safeParse(legacy && raw && typeof raw === 'object' ? { items: raw.items, before: null, truncated: true } : raw)
    if (page.success) chats[conversation.id] = page.data
  }
  return { computerId: key, conversations, tasks: tasks?.success ? tasks.data : [], chats }
}

export function limitCache(cache: RemoteWorkspaceCache): RemoteWorkspaceCache {
  const bytes = (value: unknown) => new TextEncoder().encode(JSON.stringify(value)).byteLength
  const result: RemoteWorkspaceCache = { computerId: cache.computerId, conversations: [], tasks: [], chats: {} }
  let remaining = maxBytes - 1024
  const conversations = [...cache.conversations].sort((first, second) => second.updatedAt - first.updatedAt)
  const tasks = [...cache.tasks].sort((first, second) => second.updatedAt - first.updatedAt)
  for (const conversation of conversations.slice(0, 100)) {
    const size = bytes(conversation) + 1
    if (size > remaining / 2) continue
    result.conversations.push(conversation)
    remaining -= size
  }
  for (const task of tasks.slice(0, 100)) {
    const size = bytes(task) + 1
    if (size > remaining / 2) continue
    result.tasks.push(task)
    remaining -= size
  }
  for (const conversation of result.conversations) {
    const page = cache.chats[conversation.id]
    if (!page) continue
    const recent = page.items.length > 100 ? { items: page.items.slice(-100), before: null, truncated: true } : page
    const size = bytes(recent) + bytes(conversation.id) + 2
    if (size > remaining) continue
    result.chats[conversation.id] = recent
    remaining -= size
  }
  return result
}
