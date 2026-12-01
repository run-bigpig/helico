export const MANAGEMENT_TOOLS = {
  profileList: 'helico_agent_profile_list',
  profileCreate: 'helico_agent_profile_create',
  profileUpdate: 'helico_agent_profile_update',
  squadList: 'helico_squad_list',
  squadCreate: 'helico_squad_create',
  squadUpdate: 'helico_squad_update',
  scheduleList: 'helico_schedule_list',
  scheduleCreate: 'helico_schedule_create',
  scheduleUpdate: 'helico_schedule_update',
  routineList: 'helico_routine_list',
  routineCreate: 'helico_routine_create',
  routineUpdate: 'helico_routine_update',
  skillList: 'helico_skill_list',
  skillSearch: 'helico_skill_search',
  skillInstall: 'helico_skill_install',
  skillSetActivation: 'helico_skill_set_activation',
  commandList: 'helico_chat_command_list',
  commandCreate: 'helico_chat_command_create',
  commandUpdate: 'helico_chat_command_update'
} as const

export const MANAGEMENT_READ_TOOLS: readonly string[] = [
  MANAGEMENT_TOOLS.profileList, MANAGEMENT_TOOLS.squadList,
  MANAGEMENT_TOOLS.scheduleList, MANAGEMENT_TOOLS.routineList,
  MANAGEMENT_TOOLS.skillList, MANAGEMENT_TOOLS.skillSearch, MANAGEMENT_TOOLS.commandList
]

// Edits of what is already saved: they change it in place, and the same call twice leaves it as once.
export const MANAGEMENT_EDIT_TOOLS: readonly string[] = [
  MANAGEMENT_TOOLS.profileUpdate, MANAGEMENT_TOOLS.squadUpdate, MANAGEMENT_TOOLS.scheduleUpdate,
  MANAGEMENT_TOOLS.routineUpdate, MANAGEMENT_TOOLS.commandUpdate
]
