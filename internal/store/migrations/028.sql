CREATE TABLE chat_commands (
     id TEXT PRIMARY KEY, name TEXT NOT NULL, description TEXT NOT NULL, prompt TEXT NOT NULL,
     project_path TEXT, created_at INTEGER NOT NULL
   );
   CREATE UNIQUE INDEX chat_commands_name ON chat_commands(lower(name), coalesce(project_path, ''));
