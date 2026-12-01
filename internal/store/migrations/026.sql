CREATE TABLE scheduled_runs (
     id TEXT PRIMARY KEY, target TEXT NOT NULL, title TEXT NOT NULL, agent TEXT NOT NULL,
     not_before INTEGER, check_at INTEGER, resets_at INTEGER, position REAL NOT NULL,
     status TEXT NOT NULL, conversation_id TEXT, attempts INTEGER NOT NULL DEFAULT 0, error TEXT,
     created_at INTEGER NOT NULL, settled_at INTEGER, updated_at INTEGER NOT NULL
   );
   CREATE INDEX scheduled_runs_status ON scheduled_runs(status, position);
