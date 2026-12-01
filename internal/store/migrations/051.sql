CREATE TABLE session_imports (
     agent TEXT NOT NULL, provider_session_id TEXT NOT NULL,
     conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
     imported_through INTEGER NOT NULL, source_modified_at INTEGER NOT NULL,
     PRIMARY KEY (agent, provider_session_id)
   );
