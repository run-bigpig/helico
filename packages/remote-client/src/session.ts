import {
  appendChatText, chatItemKey, mergeChatItems, mobileMayCall, prependChatItems, replaceChatStage,
  rpcSchemas, ATTACHMENT_CHUNK_BYTES, AttachmentId, IMAGE_MIME_TYPES, MAX_ATTACHMENT_BYTES,
  RpcError, USAGE_WINDOW_KINDS, canReuseConversation, type AgentUsage, type ChatItem, type Conversation, type MobileAccess, type RpcClient, type RpcMethod,
  type RpcParams, type RpcResult, type Task
} from '@helico/protocol'

export type RemoteRpc = Pick<RpcClient, 'call' | 'on'>
export type RemoteChatPage = RpcResult<'conversations.watchChat'>
export type RemoteWorkspaceCache = {
  computerId: string
  conversations: Conversation[]
  tasks: Task[]
  chats: Record<string, RemoteChatPage>
}

type ChatUpdate =
  | { items: ChatItem[]; replaceStage?: string }
  | { itemId: string; stageId?: string; append: string }
type Watch = { id: string; started: boolean; updates: ChatUpdate[] | null; replaced: Set<string> }
type Binding = {
  rpc: RemoteRpc
  access: MobileAccess
  unsubscribe: (() => void)[]
  versions: { conversations: Map<string, number>; tasks: Map<string, number> }
  usageVersions: Map<string, number>
  sequence: number
  refresh: number
  watch: Watch | null
}
type SendInput = Omit<RpcParams<'conversations.send'>, 'ref'>
type Delivery = { input: SendInput; ref: string; sessionId: string | null; status: 'sending' | 'unknown' | 'retryable' }
type PendingRequest = Extract<ChatItem, { kind: 'approval' | 'question' }>
type WorkspaceState = {
  online: boolean
  access: MobileAccess
  conversations: ReadonlyMap<string, Conversation>
  tasks: ReadonlyMap<string, Task>
  usage: ReadonlyMap<string, AgentUsage>
  chats: ReadonlyMap<string, RemoteChatPage>
  activeChat: string | null
  watchStatus: 'idle' | 'loading' | 'ready' | 'failed'
  historyBusy: boolean
  loading: boolean
  ready: boolean
  listError: string | null
  chatError: string | null
  deliveries: ReadonlyMap<string, Delivery>
}

const PAGE_LIMIT = 1000
const HISTORY_LIMIT = 200
const watchCommands = new WeakMap<RemoteRpc, Map<string, Promise<void>>>()

function orderedWatch(rpc: RemoteRpc, id: string, command: () => Promise<void>): void {
  const commands = watchCommands.get(rpc) ?? new Map<string, Promise<void>>()
  watchCommands.set(rpc, commands)
  const last = commands.get(id) ?? Promise.resolve()
  const next = last.then(command).catch(() => {})
  commands.set(id, next)
  void next.then(() => { if (commands.get(id) === next) commands.delete(id) })
}

function byId<Resource extends { id: string }>(items: Resource[]): Map<string, Resource> {
  return new Map(items.map((item) => [item.id, item]))
}

function withEntry<Value>(current: ReadonlyMap<string, Value>, id: string, value?: Value): Map<string, Value> {
  const next = new Map(current)
  if (value === undefined) next.delete(id)
  else next.set(id, value)
  return next
}

function withSnapshot<Resource extends { id: string }>(
  items: Resource[], current: ReadonlyMap<string, Resource>, versions: ReadonlyMap<string, number>, since: number
): Map<string, Resource> {
  const snapshot = byId(items)
  for (const [id, version] of versions) {
    if (version <= since) continue
    const latest = current.get(id)
    if (latest) snapshot.set(id, latest)
    else snapshot.delete(id)
  }
  return snapshot
}

function applyChatUpdate(current: ChatItem[], update: ChatUpdate): ChatItem[] {
  if ('append' in update) return appendChatText(current, update.stageId, update.itemId, update.append)
  if (update.replaceStage) {
    return replaceChatStage(current, update.replaceStage, update.items) ?? mergeChatItems(current, update.items)
  }
  const revisions = new Map(current.map((item) => [chatItemKey(item), item.revision]))
  return mergeChatItems(current, update.items.filter((item) => item.revision >= (revisions.get(chatItemKey(item)) ?? 0)))
}

function hasMessage(items: ChatItem[], ref: string): boolean {
  return items.some((item) => (item.kind === 'user' && item.id === `u:${ref}`) ||
    (item.kind === 'state' && item.queue.some((queued) => queued.ref === ref)))
}

export function readRemoteWorkspaceCache(computerId: string, value: unknown): RemoteWorkspaceCache | null {
  if (value === null || typeof value !== 'object' || !('computerId' in value) || value.computerId !== computerId) return null
  const candidate = value as Partial<RemoteWorkspaceCache>
  const conversations = rpcSchemas['conversations.list'].result.safeParse(candidate.conversations)
  const tasks = rpcSchemas['tasks.list'].result.safeParse(candidate.tasks)
  if (!conversations.success || !tasks.success || !candidate.chats || typeof candidate.chats !== 'object') return null
  const visible = byId(conversations.data)
  const chats = Object.fromEntries(Object.entries(candidate.chats).flatMap(([id, page]) => {
    if (!visible.has(id)) return []
    const parsed = rpcSchemas['conversations.watchChat'].result.safeParse(page)
    return parsed.success ? [[id, parsed.data]] : []
  }))
  return { computerId, conversations: conversations.data, tasks: tasks.data, chats }
}

export const remoteError = (error: unknown): string => error instanceof Error ? error.message : String(error)

const usageKey = ({ agent, account }: AgentUsage): string => `${agent}/${account ?? ''}`

export function canHandOffConversation(conversation: Conversation): boolean {
  return canReuseConversation(conversation) && !conversation.profile && !conversation.workspaceReadOnly &&
    !conversation.archivedAt && !conversation.preparing && !conversation.starting
}

export function handoffMayStopWork(conversation: Conversation): boolean {
  return !!conversation.sessionId && (conversation.chat?.turn !== 'idle' || !!conversation.delegation?.open)
}

export function pendingChatRequests(page: RemoteChatPage | undefined, conversation: Conversation): PendingRequest[] {
  if (!conversation.sessionId || !conversation.chat?.request || !page?.items.length) return []
  const lastItem = page.items.at(-1)
  return page.items.filter((item): item is PendingRequest =>
    (item.kind === 'approval' || item.kind === 'question') && item.resolution === null && item.stageId === lastItem?.stageId)
}

export class RemoteSession {
  private binding: Binding | null = null
  private state: WorkspaceState
  private readonly listeners = new Set<() => void>()
  private readonly downloads = new Map<string, Promise<Blob>>()
  private readonly responses = new Map<string, object>()

  constructor(readonly computerId: string, cache?: unknown) {
    const cached = readRemoteWorkspaceCache(computerId, cache)
    this.state = {
      online: false, access: 'view', conversations: byId(cached?.conversations ?? []), tasks: byId(cached?.tasks ?? []),
      chats: new Map(Object.entries(cached?.chats ?? {})), usage: new Map(), activeChat: null, watchStatus: 'idle',
      historyBusy: false, loading: false, ready: false, listError: null, chatError: null, deliveries: new Map()
    }
  }

  getSnapshot = (): WorkspaceState => this.state

  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener)
    return () => this.listeners.delete(listener)
  }

  cache(): RemoteWorkspaceCache {
    return {
      computerId: this.computerId,
      conversations: [...this.state.conversations.values()], tasks: [...this.state.tasks.values()],
      chats: Object.fromEntries(this.state.chats)
    }
  }

  private update(patch: Partial<WorkspaceState>): void {
    this.state = { ...this.state, ...patch }
    this.listeners.forEach((listener) => listener())
  }

  connect(rpc: RemoteRpc, access: MobileAccess): () => void {
    this.disconnect()
    const binding: Binding = { rpc, access, sequence: 0, refresh: 0, watch: null, unsubscribe: [], usageVersions: new Map(),
      versions: { conversations: new Map(), tasks: new Map() } }
    this.binding = binding
    binding.unsubscribe = [
      rpc.on('conversations.changed', ({ conversation }) => this.keepConversation(binding, conversation.id, conversation)),
      rpc.on('conversations.deleted', ({ id }) => this.keepConversation(binding, id)),
      rpc.on('tasks.changed', ({ task }) => this.keepTask(binding, task.id, task)),
      rpc.on('tasks.deleted', ({ id }) => this.keepTask(binding, id)),
      rpc.on('conversations.chatItems', ({ conversationId, items, replaceStage }) => this.receiveChat(binding, conversationId, { items, replaceStage })),
      rpc.on('conversations.chatDelta', ({ conversationId, stageId, itemId, append }) => this.receiveChat(binding, conversationId, { stageId, itemId, append })),
      rpc.on('usage.changed', ({ usage }) => {
        if (this.binding !== binding) return
        const key = usageKey(usage)
        binding.usageVersions.set(key, ++binding.sequence)
        this.update({ usage: withEntry(this.state.usage, key, usage) })
      })
    ]
    this.update({ online: true, access })
    void this.refresh()
    if (this.state.activeChat) this.watch(this.state.activeChat, true)
    return () => {
      if (this.binding === binding) this.disconnect()
    }
  }

  private disconnect(): void {
    const binding = this.binding
    if (!binding) return
    this.binding = null
    this.unwatch(binding)
    binding.unsubscribe.forEach((unsubscribe) => unsubscribe())
    this.downloads.clear()
    this.responses.clear()
    const deliveries = new Map(this.state.deliveries)
    for (const [id, delivery] of deliveries) deliveries.set(id, { ...delivery, status: 'unknown' })
    this.update({ online: false, access: 'view', loading: false, ready: false, watchStatus: 'idle', historyBusy: false, usage: new Map(), deliveries })
  }

  private async checkedCall<Method extends RpcMethod>(binding: Binding, method: Method, params: RpcParams<Method>): Promise<RpcResult<Method>> {
    if (this.binding !== binding || !mobileMayCall(method, binding.access)) throw new Error('Remote connection or permission changed')
    const result = await binding.rpc.call(method, params)
    if (this.binding !== binding) throw new Error('Remote connection changed')
    return result
  }

  private connected(): Binding {
    if (!this.binding) throw new Error('Remote computer is offline')
    return this.binding
  }

  private keepConversation(binding: Binding, id: string, conversation?: Conversation): void {
    if (this.binding !== binding) return
    binding.versions.conversations.set(id, ++binding.sequence)
    const previous = this.state.conversations.get(id)
    const conversations = withEntry(this.state.conversations, id, conversation)
    if (conversation) {
      this.update({ conversations })
      if (previous && (previous.sessionId !== conversation.sessionId || previous.agent !== conversation.agent) && binding.watch?.id === id) this.watch(id, true)
      return
    }
    const chats = withEntry(this.state.chats, id)
    const deliveries = withEntry(this.state.deliveries, id)
    if (this.state.activeChat === id) this.watch(null)
    this.update({ conversations, chats, deliveries })
  }

  private keepTask(binding: Binding, id: string, task?: Task): void {
    if (this.binding !== binding) return
    binding.versions.tasks.set(id, ++binding.sequence)
    this.update({ tasks: withEntry(this.state.tasks, id, task) })
  }

  async refresh(): Promise<void> {
    const binding = this.binding
    if (!binding) return
    const refresh = ++binding.refresh
    const since = binding.sequence
    this.update({ loading: true, listError: null })
    void this.refreshUsage(binding, refresh, since)
    const [conversations, tasks] = await Promise.allSettled([
      this.checkedCall(binding, 'conversations.list', { includeTasks: true, includeDelegates: true }),
      this.checkedCall(binding, 'tasks.list', {})
    ])
    if (this.binding !== binding || binding.refresh !== refresh) return
    const next = conversations.status === 'fulfilled'
      ? withSnapshot(conversations.value, this.state.conversations, binding.versions.conversations, since)
      : this.state.conversations
    const nextTasks = tasks.status === 'fulfilled'
      ? withSnapshot(tasks.value, this.state.tasks, binding.versions.tasks, since)
      : this.state.tasks
    const error = conversations.status === 'rejected' ? remoteError(conversations.reason)
      : tasks.status === 'rejected' ? remoteError(tasks.reason) : null
    const chats = new Map([...this.state.chats].filter(([id]) => next.has(id) || id === this.state.activeChat))
    this.update({ conversations: next, tasks: nextTasks, chats, loading: false, ready: !error, listError: error })
    const id = this.state.activeChat
    if (id && this.state.watchStatus === 'ready') this.reconcileMessage(id, chats.get(id)?.items ?? [], true)
  }

  private async refreshUsage(binding: Binding, refresh: number, since: number): Promise<void> {
    try {
      const readings = await this.checkedCall(binding, 'usage.list', { windowKinds: [...USAGE_WINDOW_KINDS] })
      if (binding.refresh !== refresh) return
      const usage = new Map(readings.map((reading) => [usageKey(reading), reading]))
      for (const [key, version] of binding.usageVersions) {
        const reading = this.state.usage.get(key)
        if (reading && version > since) usage.set(key, reading)
      }
      this.update({ usage })
    } catch {
      return
    }
  }

  async getConversation(id: string): Promise<Conversation | undefined> {
    const binding = this.connected()
    const since = binding.sequence
    const conversation = await this.checkedCall(binding, 'conversations.get', { id })
    if ((binding.versions.conversations.get(id) ?? 0) <= since) this.keepConversation(binding, id, conversation)
    return this.state.conversations.get(id)
  }

  private unwatch(binding: Binding): void {
    const old = binding.watch
    binding.watch = null
    if (old?.started) orderedWatch(binding.rpc, old.id, async () => { await binding.rpc.call('conversations.unwatchChat', { id: old.id }) })
  }

  watch(id: string | null, reload = false): void {
    const binding = this.binding
    if (!reload && id === this.state.activeChat && (id === null || binding?.watch?.id === id)) return
    if (binding && (reload || !id || binding.watch?.id !== id)) this.unwatch(binding)
    this.update({ activeChat: id, watchStatus: binding && id ? 'loading' : 'idle', chatError: null, historyBusy: false })
    if (!binding || !id) return
    const watch: Watch = { id, started: false, updates: [], replaced: new Set() }
    binding.watch = watch
    orderedWatch(binding.rpc, id, async () => {
      if (this.binding !== binding || binding.watch !== watch) return
      watch.started = true
      try {
        const page = await this.checkedCall(binding, 'conversations.watchChat', { id, limit: PAGE_LIMIT })
        if (binding.watch !== watch) return
        const items = (watch.updates ?? []).reduce(applyChatUpdate, page.items)
        watch.updates = null
        this.update({ chats: withEntry(this.state.chats, id, { ...page, items }), watchStatus: 'ready' })
        this.reconcileMessage(id, items, true)
      } catch (error) {
        if (this.binding === binding && binding.watch === watch) {
          watch.updates = null
          this.update({ watchStatus: 'failed', chatError: remoteError(error) })
        }
      }
    })
  }

  private receiveChat(binding: Binding, id: string, update: ChatUpdate): void {
    const watch = binding.watch
    if (this.binding !== binding || watch?.id !== id || !watch.started) return
    if (watch.updates) {
      watch.updates.push(update)
      return
    }
    const page = this.state.chats.get(id)
    if (!page || this.state.watchStatus !== 'ready') return
    if ('replaceStage' in update && update.replaceStage) watch.replaced.add(update.replaceStage)
    const items = applyChatUpdate(page.items, update)
    this.update({ chats: withEntry(this.state.chats, id, { ...page, items }) })
    this.reconcileMessage(id, items)
  }

  async loadOlder(): Promise<void> {
    const binding = this.binding
    const watch = binding?.watch
    const page = watch ? this.state.chats.get(watch.id) : undefined
    if (!binding || !watch || !page?.before || this.state.historyBusy || this.state.watchStatus !== 'ready') return
    this.update({ historyBusy: true, chatError: null })
    try {
      const older = await this.checkedCall(binding, 'conversations.chatItems', { id: watch.id, before: page.before, limit: HISTORY_LIMIT })
      const latest = this.state.chats.get(watch.id)
      if (binding.watch !== watch || !latest) return
      const items = prependChatItems(latest.items, older.items.filter((item) => !watch.replaced.has(item.stageId)))
      this.update({ chats: withEntry(this.state.chats, watch.id, { ...older, items, truncated: latest.truncated || older.truncated }) })
      this.reconcileMessage(watch.id, items)
    } catch (error) {
      if (this.binding === binding && binding.watch === watch) this.update({ chatError: remoteError(error) })
    } finally {
      if (this.binding === binding && binding.watch === watch) this.update({ historyBusy: false })
    }
  }

  async call<Method extends RpcMethod>(method: Method, params: RpcParams<Method>): Promise<RpcResult<Method>> {
    return this.checkedCall(this.connected(), method, params)
  }

  async createConversation(params: RpcParams<'conversations.create'>): Promise<Conversation> {
    const binding = this.connected()
    const since = binding.sequence
    const conversation = await this.checkedCall(binding, 'conversations.create', params)
    if ((binding.versions.conversations.get(conversation.id) ?? 0) <= since) this.keepConversation(binding, conversation.id, conversation)
    return conversation
  }

  async resumeConversation(id: string): Promise<Conversation> {
    return this.resume(this.connected(), id)
  }

  private async resume(binding: Binding, id: string): Promise<Conversation> {
    const since = binding.sequence
    const conversation = await this.checkedCall(binding, 'conversations.continue', { id })
    if ((binding.versions.conversations.get(id) ?? 0) <= since) this.keepConversation(binding, id, conversation)
    return conversation
  }

  async handoffConversation(expected: Conversation, input: Omit<RpcParams<'conversations.handoff'>, 'id'>): Promise<Conversation> {
    const binding = this.connected()
    const current = this.state.conversations.get(expected.id)
    if (!current || !canHandOffConversation(current) || current.agent !== expected.agent || current.sessionId !== expected.sessionId || current.agent === input.agent) {
      throw new Error('The conversation changed before the handoff')
    }
    const since = binding.sequence
    const conversation = await this.checkedCall(binding, 'conversations.handoff', { ...input, id: current.id })
    if ((binding.versions.conversations.get(current.id) ?? 0) <= since) this.keepConversation(binding, current.id, conversation)
    return conversation
  }

  async taskAction<Method extends 'tasks.create' | 'tasks.start' | 'tasks.cancel' | 'tasks.move'>(
    method: Method, params: RpcParams<Method>
  ): Promise<Task> {
    const binding = this.connected()
    const since = binding.sequence
    const task = await this.checkedCall(binding, method, params)
    if ((binding.versions.tasks.get(task.id) ?? 0) <= since) this.keepTask(binding, task.id, task)
    return this.state.tasks.get(task.id) ?? task
  }

  async respond(item: PendingRequest, input: RpcParams<'conversations.respond'>): Promise<void> {
    const binding = this.connected()
    const conversation = this.state.conversations.get(input.id)
    if (this.state.watchStatus !== 'ready' || binding.watch?.id !== input.id || !conversation ||
      item.requestId !== input.requestId || !pendingChatRequests(this.state.chats.get(input.id), conversation).some((request) => chatItemKey(request) === chatItemKey(item))) return
    const key = `${input.id}/${chatItemKey(item)}`
    if (this.responses.has(key)) return
    const operation = {}
    this.responses.set(key, operation)
    try {
      await this.checkedCall(binding, 'conversations.respond', input)
    } catch (error) {
      if (!['chat-request-gone', 'chat-not-running'].includes(error instanceof RpcError ? error.reason ?? '' : '')) throw error
    } finally {
      if (this.responses.get(key) === operation) this.responses.delete(key)
      if (this.binding === binding && binding.watch?.id === input.id) {
        this.watch(input.id, true)
        void this.getConversation(input.id).catch(() => {})
      }
    }
  }

  private setDelivery(id: string, delivery?: Delivery): void {
    this.update({ deliveries: withEntry(this.state.deliveries, id, delivery) })
  }

  private reconcileMessage(id: string, items: ChatItem[], snapshot = false): void {
    const delivery = this.state.deliveries.get(id)
    if (!delivery) return
    if (hasMessage(items, delivery.ref)) this.setDelivery(id)
    else if (snapshot && delivery.status !== 'sending' && this.state.ready) {
      const status = !delivery.input.steer && delivery.sessionId && this.state.conversations.get(id)?.sessionId === delivery.sessionId ? 'retryable' : 'unknown'
      if (status !== delivery.status) this.setDelivery(id, { ...delivery, status })
    }
  }

  async send(input: SendInput): Promise<boolean> {
    const binding = this.connected()
    if (!mobileMayCall('conversations.send', binding.access)) throw new Error('Remote access is read-only')
    if (this.state.deliveries.has(input.id)) return false
    let conversation = this.state.conversations.get(input.id)
    const delivery: Delivery = { input, ref: crypto.randomUUID(), sessionId: conversation?.sessionId ?? null, status: 'sending' }
    this.setDelivery(input.id, delivery)
    if (!conversation?.sessionId) {
      try {
        conversation = await this.resume(binding, input.id)
        if (!conversation.sessionId || this.state.conversations.get(input.id)?.sessionId !== conversation.sessionId) {
          throw new Error('The agent session changed before the message was sent')
        }
      } catch (error) {
        if (this.state.deliveries.get(input.id)?.ref === delivery.ref) this.setDelivery(input.id)
        throw error
      }
    }
    return this.sendDelivery(binding, { ...delivery, sessionId: conversation.sessionId })
  }

  async retrySend(id: string): Promise<boolean> {
    const delivery = this.state.deliveries.get(id)
    const conversation = this.state.conversations.get(id)
    if (delivery?.status !== 'retryable' || !delivery.sessionId || conversation?.sessionId !== delivery.sessionId || !this.state.ready) return false
    const binding = this.connected()
    if (!mobileMayCall('conversations.send', binding.access)) throw new Error('Remote access is read-only')
    return this.sendDelivery(binding, { ...delivery, status: 'sending' })
  }

  dismissDelivery(id: string): void {
    if (this.state.deliveries.get(id)?.status !== 'sending') this.setDelivery(id)
  }

  private async sendDelivery(binding: Binding, delivery: Delivery): Promise<boolean> {
    const { id } = delivery.input
    this.setDelivery(id, delivery)
    try {
      await this.checkedCall(binding, 'conversations.send', { ...delivery.input, ref: delivery.ref })
      if (this.state.deliveries.get(id) === delivery) this.setDelivery(id)
      return true
    } catch (error) {
      if (this.state.deliveries.get(id) !== delivery) return hasMessage(this.state.chats.get(id)?.items ?? [], delivery.ref)
      if (this.binding !== binding) return false
      if (error instanceof RpcError && error.code !== -32603 && error.reason !== null) {
        this.setDelivery(id)
        throw error
      }
      this.setDelivery(id, { ...delivery, status: 'unknown' })
      if (binding.watch?.id === id) this.watch(id, true)
      return false
    }
  }

  async uploadImage(image: Blob): Promise<RpcResult<'attachments.commit'>> {
    if (image.size < 1 || image.size > MAX_ATTACHMENT_BYTES || !IMAGE_MIME_TYPES.some((mime) => mime === image.type)) {
      throw new Error('Use a PNG, JPEG, GIF, or WebP image up to 10 MiB')
    }
    const binding = this.connected()
    const { uploadId } = await this.checkedCall(binding, 'attachments.begin', { size: image.size })
    for (let offset = 0; offset < image.size; offset += ATTACHMENT_CHUNK_BYTES) {
      const bytes = new Uint8Array(await image.slice(offset, offset + ATTACHMENT_CHUNK_BYTES).arrayBuffer())
      let binary = ''
      for (let start = 0; start < bytes.length; start += 8192) binary += String.fromCharCode(...bytes.subarray(start, start + 8192))
      await this.checkedCall(binding, 'attachments.append', { uploadId, offset, data: btoa(binary) })
    }
    return this.checkedCall(binding, 'attachments.commit', { uploadId })
  }

  downloadImage(id: string): Promise<Blob> {
    const known = this.downloads.get(id)
    if (known) return known
    const download = this.readImage(id)
    if (this.downloads.size >= 16) {
      const oldest = this.downloads.keys().next().value
      if (oldest !== undefined) this.downloads.delete(oldest)
    }
    this.downloads.set(id, download)
    void download.catch(() => { if (this.downloads.get(id) === download) this.downloads.delete(id) })
    return download
  }

  async downloadChatImage(reference: RpcParams<'conversations.chatImage'>): Promise<Blob> {
    const binding = this.connected()
    const info = await this.checkedCall(binding, 'conversations.chatImage', reference)
    if (this.binding !== binding) throw new Error('Remote connection changed')
    return this.downloadImage(info.id)
  }

  private async readImage(id: string): Promise<Blob> {
    if (!AttachmentId.safeParse(id).success) throw new Error('Invalid attachment reference')
    const binding = this.connected()
    const info = await this.checkedCall(binding, 'attachments.stat', { id })
    if (info.id !== id || info.size < 1 || info.size > MAX_ATTACHMENT_BYTES) throw new Error('Invalid attachment size or reference')
    const bytes = new Uint8Array(info.size)
    for (let offset = 0; offset < info.size; offset += ATTACHMENT_CHUNK_BYTES) {
      const length = Math.min(ATTACHMENT_CHUNK_BYTES, info.size - offset)
      const { data } = await this.checkedCall(binding, 'attachments.read', { id, offset, length })
      const binary = atob(data)
      if (binary.length !== length) throw new Error('Incomplete attachment')
      bytes.set(Uint8Array.from(binary, (value) => value.charCodeAt(0)), offset)
    }
    return new Blob([bytes], { type: info.mime })
  }
}
