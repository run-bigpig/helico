CREATE TABLE agent_profiles (id TEXT PRIMARY KEY, data TEXT NOT NULL);
   CREATE TABLE agent_calls (id TEXT PRIMARY KEY, parent_id TEXT NOT NULL, data TEXT NOT NULL);
   CREATE INDEX agent_calls_parent ON agent_calls(parent_id);
   ALTER TABLE conversations ADD COLUMN agent_profile TEXT;
   ALTER TABLE conversations ADD COLUMN parent_conversation_id TEXT;
   ALTER TABLE conversations ADD COLUMN agent_call_id TEXT;
