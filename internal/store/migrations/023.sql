CREATE TABLE chat_turns (
     stage_id TEXT NOT NULL, item_id TEXT NOT NULL, conversation_id TEXT NOT NULL, task_id TEXT,
     agent TEXT NOT NULL, model TEXT, state TEXT NOT NULL, duration_ms INTEGER,
     input_tokens INTEGER, output_tokens INTEGER, total_tokens INTEGER,
     usage_limit INTEGER NOT NULL DEFAULT 0, ended_at INTEGER NOT NULL,
     PRIMARY KEY (stage_id, item_id)
   );
   CREATE INDEX chat_turns_agent ON chat_turns(agent, model);
   CREATE TABLE chat_turn_stages (stage_id TEXT PRIMARY KEY, counted_at INTEGER NOT NULL);
