import { agentDescriptor, type Conversation, type UiLocale } from '@helico/protocol'

const english = {
  computerBack: 'Computers', back: 'Back', backToList: 'Back to list', online: 'Online', offline: 'Offline', view: 'View only', operate: 'Can operate', chatActions: 'Conversation actions',
  chats: 'Chats', tasks: 'Tasks', pending: 'Needs you', refresh: 'Refresh', loading: 'Loading…', search: 'Filter by title or project',
  noChats: 'No conversations', noTasks: 'No tasks', noRequests: 'Nothing needs your attention', select: 'Select a conversation or task',
  archived: 'Archived', task: 'Task', gone: 'This item is not available on this computer.', unavailableOffline: 'This item is not in the offline cache.',
  newChat: 'New chat', startingChat: 'Starting the conversation…', newTask: 'New task', new: 'Create', taskTitle: 'Title', taskDetails: 'Details', agent: 'Agent', primary: 'Primary project',
  projects: 'Additional projects', noProject: 'No project', noRecentProjects: 'Open a project on the computer first.', noAgent: 'No agent detected. Check the computer.',
  noEnabledAgents: 'No Agent is enabled on this computer.', enabledAgentsChanged: 'The enabled Agents have changed. Check the selection and send again.',
  enabledAgentsUpgrade: 'Update Helico on your computer to load the enabled Agents.',
  defaultModel: 'Default',
  askMode: 'Permission mode', pendingTask: 'Pending', runningTask: 'Running', reviewTask: 'In review', doneTask: 'Done', abandonedTask: 'Cancelled',
  start: 'Start task', plan: 'Start planning', analyze: 'Start analysis', finish: 'Mark done', accept: 'Accept', cancel: 'Cancel task', cancelReason: 'Reason (optional)',
  finishConfirm: 'Mark this task done?', cancelConfirm: 'Cancel this task? Any active run will stop.', close: 'Close', confirm: 'Confirm',
  showChat: 'Open chat', missingRepo: 'Choose a project on the computer before starting.', missingAgent: 'Assign an agent on the computer before starting.',
  blocked: 'Waiting for dependencies.', planning: 'Continue planning in the task chat.', taskPlan: 'Plan',
  older: 'Load earlier messages', latest: 'Jump to latest', truncated: 'Part of this history is not available remotely.', noMessages: 'No messages yet',
  updated: 'This request is no longer pending.', requestMissing: 'The pending request is not in this page. Refresh to check again.',
  approval: 'Approval required', question: 'Answer required', waiting: 'Awaiting a response', allow: 'Allow', allowForSession: 'Allow for this session',
  deny: 'Deny', answer: 'Submit answer', allowed: 'Allowed', allowedForSession: 'Allowed for this session', denied: 'Denied',
  answered: 'Answered', cancelled: 'Cancelled', you: 'You', assistant: 'Assistant', reasoning: 'Reasoning', working: 'Working', failed: 'Failed', interrupted: 'Interrupted',
  in_progress: 'In progress', completed: 'Completed', toolRunning: 'Running', toolDone: 'Done', output: 'Output', input: 'Input',
  usageLimit: 'Usage limit reached', addImage: 'Add image', removeImage: 'Remove image', attachment: 'Image attachment',
  loadImage: 'Load image', viewImage: 'View image', saveImage: 'Save image', imageUnavailable: 'This image could not be displayed.',
  preview: 'Preview', viewSource: 'View source', htmlPreview: 'HTML preview', htmlPreviewUnavailable: 'Could not display this HTML preview.',
  uploading: 'Uploading image…', invalidImage: 'Choose a PNG, JPEG, GIF, or WebP image up to 10 MiB.',
  send: 'Send', queue: 'Queue', queued: 'Queued', held: 'Held', release: 'Release to queue', drop: 'Remove', interrupt: 'Interrupt', steer: 'Send into this turn',
  continue: 'Resume', typeMessage: 'Write a message', retryTurn: 'Retry turn', messageUnknown: 'Delivery is unconfirmed. Check the chat before sending again.',
  checkMessage: 'Check delivery', retryMessage: 'Retry the same message', restoreDraft: 'Restore draft', model: 'Model', effort: 'Reasoning effort',
  options: 'Chat options', contextUse: 'Context', caller: 'Caller chat', firstMessage: 'First message (optional)', agentDefault: 'Agent default',
  loadingModels: 'Checking available models…', worktree: 'Create Git worktrees', worktreeNeedsGit: 'Every selected project must be a Git repository to create worktrees.',
  bypassWarning: 'Bypass runs without approvals or sandboxing.', handoff: 'Hand off chat', handoffTo: 'New agent', handoffNote: 'Handoff note (optional)',
  noOtherAgents: 'No other agent is available on this computer.', noHandoffMode: 'This agent does not support the permission mode required by this chat.',
  stopAndHandoff: 'Stop and hand off', handoffStops: 'Handing off will stop the current agent and any work still running.',
  sessionChanged: 'The agent session changed. Review the chat before confirming again.',
  quotaSession: 'Session limit', quotaDaily: 'Daily limit', quotaWeekly: 'Weekly limit', quotaMonthly: 'Monthly limit', quotaReset: 'Resets', quotaStale: 'Reading may be out of date',
  permissionsChanged: 'Remote connection or permission changed', chatReadOnly: 'Read-only conversation', retry: 'Try again'
}

const chinese: typeof english = {
  computerBack: '我的电脑', back: '返回', backToList: '返回列表', online: '在线', offline: '离线', view: '仅查看', operate: '可操作', chatActions: '会话操作',
  chats: '会话', tasks: '任务', pending: '待处理', refresh: '刷新', loading: '加载中…', search: '按标题或项目筛选',
  noChats: '暂无会话', noTasks: '暂无任务', noRequests: '没有待处理的请求', select: '选择一个会话或任务',
  archived: '已归档', task: '任务', gone: '这台电脑上无法查看该内容。', unavailableOffline: '离线缓存中没有该内容。',
  newChat: '新建会话', startingChat: '正在创建会话…', newTask: '新建任务', new: '创建', taskTitle: '标题', taskDetails: '详情', agent: 'Agent', primary: '主项目',
  projects: '其他项目', noProject: '不选项目', noRecentProjects: '请先在电脑上打开项目。', noAgent: '未检测到 Agent，请在电脑上检查。',
  noEnabledAgents: '这台电脑没有启用的 Agent。', enabledAgentsChanged: '电脑上的 Agent 设置已更新，请确认当前选择后再发送。',
  enabledAgentsUpgrade: '请更新电脑上的袖蝶，以读取已开启的 Agent。',
  defaultModel: '默认模型',
  askMode: '权限模式', pendingTask: '待开始', runningTask: '进行中', reviewTask: '待验收', doneTask: '已完成', abandonedTask: '已取消',
  start: '开始任务', plan: '开始规划', analyze: '开始分析', finish: '标记完成', accept: '验收', cancel: '取消任务', cancelReason: '原因（可选）',
  finishConfirm: '将此任务标记为已完成？', cancelConfirm: '取消任务？如果 Agent 正在运行，也会停止。', close: '关闭', confirm: '确认',
  showChat: '打开会话', missingRepo: '请在电脑上为任务选择项目。', missingAgent: '请在电脑上为任务分配 Agent。',
  blocked: '正在等待依赖任务完成。', planning: '可在任务会话中继续规划。', taskPlan: '计划',
  older: '加载更早的消息', latest: '跳到最新消息', truncated: '部分历史记录无法远程查看。', noMessages: '暂无消息',
  updated: '此请求已不再等待处理。', requestMissing: '当前页未找到待处理请求，请刷新后重试。',
  approval: '等待审批', question: '等待回答', waiting: '等待处理', allow: '允许', allowForSession: '本会话允许',
  deny: '拒绝', answer: '提交答案', allowed: '已允许', allowedForSession: '本会话已允许', denied: '已拒绝',
  answered: '已回答', cancelled: '已取消', you: '你', assistant: '助手', reasoning: '推理过程', working: '正在处理', failed: '失败', interrupted: '已中断',
  in_progress: '进行中', completed: '已完成', toolRunning: '运行中', toolDone: '已完成', output: '输出', input: '输入',
  usageLimit: '已达到用量上限', addImage: '添加图片', removeImage: '移除图片', attachment: '图片附件',
  loadImage: '加载图片', viewImage: '查看图片', saveImage: '保存图片', imageUnavailable: '这张图片无法显示。',
  preview: '预览', viewSource: '查看源码', htmlPreview: 'HTML 预览', htmlPreviewUnavailable: '无法显示 HTML 预览。',
  uploading: '正在上传图片…', invalidImage: '请选择不超过 10 MiB 的 PNG、JPEG、GIF 或 WebP 图片。',
  send: '发送', queue: '加入队列', queued: '待发送', held: '暂停发送', release: '恢复排队', drop: '移除', interrupt: '中断', steer: '发到当前轮次',
  continue: '恢复会话', typeMessage: '输入消息', retryTurn: '重试当前轮次', messageUnknown: '消息状态未确认。请先检查会话，再决定是否重发。',
  checkMessage: '检查发送状态', retryMessage: '重试同一条消息', restoreDraft: '恢复为草稿', model: '模型', effort: '推理强度',
  options: '会话选项', contextUse: '上下文', caller: '主会话', firstMessage: '第一条消息（可选）', agentDefault: 'Agent 默认',
  loadingModels: '正在检查可用模型…', worktree: '创建 Git 工作树', worktreeNeedsGit: '仅当所有选定项目都是 Git 仓库时，才能创建工作树。',
  bypassWarning: '此模式不请求审批，也不使用沙箱。', handoff: '移交会话', handoffTo: '接手的 Agent', handoffNote: '移交说明（可选）',
  noOtherAgents: '这台电脑上没有其他可用的 Agent。', noHandoffMode: '此 Agent 不支持会话所需的权限模式。',
  stopAndHandoff: '停止并移交', handoffStops: '移交会停止当前 Agent 及其尚未完成的工作。',
  sessionChanged: 'Agent 会话已变更，请先检查会话再确认。',
  quotaSession: '会话用量上限', quotaDaily: '每日用量上限', quotaWeekly: '每周用量上限', quotaMonthly: '每月用量上限', quotaReset: '重置时间', quotaStale: '读数可能已过期',
  permissionsChanged: '连接或权限已变更', chatReadOnly: '只读会话', retry: '重试'
}

export type WorkspaceLabels = typeof english
export const labelsFor = (locale: UiLocale): WorkspaceLabels => locale === 'en' ? english : chinese

export function folderName(path: string): string {
  return path.replace(/[\\/]+$/, '').split(/[\\/]/).at(-1) || path
}

export function conversationTitle(conversation: Conversation, locale: UiLocale): string {
  return conversation.title || (conversation.projectPaths[0] ? folderName(conversation.projectPaths[0]) : agentDescriptor(conversation.agent, locale).label)
}
