CREATE TABLE terminal_commands (
     id TEXT PRIMARY KEY, label TEXT NOT NULL, command TEXT NOT NULL, run INTEGER NOT NULL,
     project_path TEXT, created_at INTEGER NOT NULL
   );
