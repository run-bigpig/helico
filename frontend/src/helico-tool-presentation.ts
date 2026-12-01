import { AGENT_CALL_TOOLS, MANAGEMENT_TOOLS, PULL_REQUEST_TOOLS, SQUAD_TOOL_NAMES, helicoToolName, type ChatItem } from '@helico/protocol'
import { t, type MessageKey } from './i18n'

type ToolName = typeof MANAGEMENT_TOOLS[keyof typeof MANAGEMENT_TOOLS]
  | typeof AGENT_CALL_TOOLS[keyof typeof AGENT_CALL_TOOLS] | typeof SQUAD_TOOL_NAMES[keyof typeof SQUAD_TOOL_NAMES]
  | typeof PULL_REQUEST_TOOLS[keyof typeof PULL_REQUEST_TOOLS]
type Definition = { label: MessageKey; icon: 'agent' | 'list' | 'edit' | 'search'; subject: 'name' | 'title' | 'id' | 'query' | 'url' | 'delegation' | 'member' | 'schedule' | 'summary' | null }

const definitions = {
  [MANAGEMENT_TOOLS.profileList]: { label: 'helicoTools.profileList', icon: 'agent', subject: null },
  [MANAGEMENT_TOOLS.profileCreate]: { label: 'helicoTools.profileCreate', icon: 'agent', subject: 'name' },
  [MANAGEMENT_TOOLS.profileUpdate]: { label: 'helicoTools.profileUpdate', icon: 'agent', subject: 'name' },
  [MANAGEMENT_TOOLS.squadList]: { label: 'helicoTools.squadList', icon: 'agent', subject: null },
  [MANAGEMENT_TOOLS.squadCreate]: { label: 'helicoTools.squadCreate', icon: 'agent', subject: 'name' },
  [MANAGEMENT_TOOLS.squadUpdate]: { label: 'helicoTools.squadUpdate', icon: 'agent', subject: 'name' },
  [MANAGEMENT_TOOLS.scheduleList]: { label: 'helicoTools.scheduleList', icon: 'list', subject: null },
  [MANAGEMENT_TOOLS.scheduleCreate]: { label: 'helicoTools.scheduleCreate', icon: 'list', subject: 'schedule' },
  [MANAGEMENT_TOOLS.scheduleUpdate]: { label: 'helicoTools.scheduleUpdate', icon: 'edit', subject: 'schedule' },
  [MANAGEMENT_TOOLS.routineList]: { label: 'helicoTools.routineList', icon: 'list', subject: null },
  [MANAGEMENT_TOOLS.routineCreate]: { label: 'helicoTools.routineCreate', icon: 'list', subject: 'title' },
  [MANAGEMENT_TOOLS.routineUpdate]: { label: 'helicoTools.routineUpdate', icon: 'edit', subject: 'title' },
  [MANAGEMENT_TOOLS.skillList]: { label: 'helicoTools.skillList', icon: 'list', subject: null },
  [MANAGEMENT_TOOLS.skillSearch]: { label: 'helicoTools.skillSearch', icon: 'search', subject: 'query' },
  [MANAGEMENT_TOOLS.skillInstall]: { label: 'helicoTools.skillInstall', icon: 'edit', subject: 'url' },
  [MANAGEMENT_TOOLS.skillSetActivation]: { label: 'helicoTools.skillSetActivation', icon: 'edit', subject: 'id' },
  [MANAGEMENT_TOOLS.commandList]: { label: 'helicoTools.commandList', icon: 'list', subject: null },
  [MANAGEMENT_TOOLS.commandCreate]: { label: 'helicoTools.commandCreate', icon: 'edit', subject: 'name' },
  [MANAGEMENT_TOOLS.commandUpdate]: { label: 'helicoTools.commandUpdate', icon: 'edit', subject: 'name' },
  [AGENT_CALL_TOOLS.list]: { label: 'helicoTools.agentList', icon: 'agent', subject: null },
  [AGENT_CALL_TOOLS.dispatch]: { label: 'helicoTools.agentDispatch', icon: 'agent', subject: 'delegation' },
  [AGENT_CALL_TOOLS.status]: { label: 'helicoTools.agentStatus', icon: 'agent', subject: null },
  [AGENT_CALL_TOOLS.cancel]: { label: 'helicoTools.agentCancel', icon: 'agent', subject: 'delegation' },
  [AGENT_CALL_TOOLS.resume]: { label: 'helicoTools.agentResume', icon: 'agent', subject: 'delegation' },
  [SQUAD_TOOL_NAMES.roster]: { label: 'helicoTools.squadRoster', icon: 'agent', subject: null },
  [SQUAD_TOOL_NAMES.dispatch]: { label: 'helicoTools.squadDispatch', icon: 'agent', subject: 'member' },
  [SQUAD_TOOL_NAMES.finish]: { label: 'helicoTools.squadFinish', icon: 'agent', subject: 'summary' },
  [PULL_REQUEST_TOOLS.status]: { label: 'helicoTools.pullRequestStatus', icon: 'list', subject: null },
  [PULL_REQUEST_TOOLS.create]: { label: 'helicoTools.pullRequestCreate', icon: 'edit', subject: 'title' }
} as const satisfies Record<ToolName, Definition>

const tools = new Map(Object.entries(definitions))

// Exact ownership keeps a third-party tool with the same name on its normal MCP path.
export function helicoToolPresentation(name: string) {
  return tools.get(helicoToolName(name) ?? '') ?? null
}

function record(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
}

function parsed(text: string | null): unknown {
  try { return JSON.parse(text ?? 'null') } catch { return null }
}

function text(value: unknown, field: string): string {
  const result = record(value) ? value[field] : null
  return typeof result === 'string' ? result.trim().split(/\r?\n/)[0] ?? '' : ''
}

function field(value: unknown, key: string): unknown {
  return record(value) ? value[key] : null
}

// Drivers usually unwrap MCP content; tolerate the envelope when replaying older transcripts.
function resultOf(output: string | null): unknown {
  const result = parsed(output)
  if (!record(result) || !Array.isArray(result.content)) return result
  if (result.isError === true) return null
  const blocks = result.content.filter(record)
  return parsed(blocks.filter((block) => block.type === 'text' && typeof block.text === 'string').map((block) => block.text).join('\n'))
}

export function helicoToolTitle(tool: Pick<Extract<ChatItem, { kind: 'tool' }>, 'name' | 'title' | 'input' | 'output' | 'status'>): string | null {
  const definition = helicoToolPresentation(tool.name)
  if (!definition) return null
  const input = parsed(tool.input)
  const result = tool.status === 'done' ? resultOf(tool.output) : null
  if (definition.subject === null) return Array.isArray(result) ? t('helicoTools.resultCount', { count: result.length }) : ''
  let subject = ''
  switch (definition.subject) {
    case 'delegation':
      subject = text(input, 'ref') || text(field(result, 'profile'), 'name') || text(input, 'profileId') || text(input, 'callId')
      break
    case 'member':
      subject = text(input, 'memberId')
      break
    case 'schedule': {
      const target = field(input, 'target') ?? field(result, 'target')
      subject = text(input, 'text') || text(target, 'text') || text(target, 'taskId') || text(target, 'conversationId')
      break
    }
    default:
      subject = text(input, definition.subject) || text(result, definition.subject)
  }
  if (!subject) subject = text(input, 'id') || text(result, 'id')
  if (subject && (helicoToolName(tool.name) === MANAGEMENT_TOOLS.commandCreate || helicoToolName(tool.name) === MANAGEMENT_TOOLS.commandUpdate)
    && (text(input, 'name') || text(result, 'name'))) return `/${subject.replace(/^\//, '')}`
  // A cut-off argument still has the driver's original title; raw parameters stay in the disclosure.
  return subject || tool.title
}
