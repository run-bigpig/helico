CREATE TABLE conversations (
     id TEXT PRIMARY KEY, title TEXT NOT NULL, title_locked INTEGER NOT NULL,
     agent TEXT NOT NULL, workspace_path TEXT NOT NULL, managed_workspace INTEGER NOT NULL,
     session_id TEXT, output_offset INTEGER NOT NULL DEFAULT 0,
     created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL
   );
   CREATE INDEX conversations_updated ON conversations(updated_at DESC);
   CREATE INDEX conversations_session ON conversations(session_id);
   CREATE TABLE conversation_stages (
     id TEXT PRIMARY KEY, conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
     agent TEXT NOT NULL, provider_session_id TEXT, session_id TEXT,
     received_sequence INTEGER NOT NULL DEFAULT 0,
     started_at INTEGER NOT NULL, ended_at INTEGER, exit_code INTEGER
   );
   CREATE INDEX conversation_stages_history ON conversation_stages(conversation_id, started_at DESC);
   CREATE TABLE conversation_messages (
     sequence INTEGER PRIMARY KEY AUTOINCREMENT,
     conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
     stage_id TEXT NOT NULL REFERENCES conversation_stages(id) ON DELETE CASCADE,
     role TEXT NOT NULL, agent TEXT NOT NULL, text TEXT NOT NULL,
     event_key TEXT NOT NULL, complete INTEGER NOT NULL, created_at INTEGER NOT NULL,
     UNIQUE(stage_id, event_key)
   );
   CREATE INDEX conversation_messages_history ON conversation_messages(conversation_id, sequence);
