CREATE TABLE session_import_items (
     agent TEXT NOT NULL, session_id TEXT NOT NULL, item_key TEXT NOT NULL,
     conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
     stage_id TEXT REFERENCES conversation_stages(id) ON DELETE CASCADE,
     fingerprint TEXT NOT NULL,
     PRIMARY KEY (agent, session_id, item_key)
   );
   CREATE TABLE session_import_observations (
     conversation_id TEXT PRIMARY KEY REFERENCES conversations(id) ON DELETE CASCADE,
     agent TEXT NOT NULL, session_id TEXT NOT NULL, before_items TEXT NOT NULL
   );
