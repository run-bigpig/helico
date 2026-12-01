CREATE TABLE tasks (
     id TEXT PRIMARY KEY,
     title TEXT NOT NULL,
     details TEXT NOT NULL DEFAULT '',
     status TEXT NOT NULL,
     repo_path TEXT,
     agent TEXT,
     worktree_path TEXT,
     branch TEXT,
     session_id TEXT,
     created_at INTEGER NOT NULL,
     updated_at INTEGER NOT NULL
   );
   CREATE INDEX tasks_status ON tasks(status);
   CREATE INDEX tasks_session ON tasks(session_id);
