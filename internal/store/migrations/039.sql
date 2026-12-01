ALTER TABLE tasks ADD COLUMN squad_id TEXT;
   ALTER TABLE conversations ADD COLUMN squad_run_id TEXT;
   ALTER TABLE conversations ADD COLUMN workspace_read_only INTEGER NOT NULL DEFAULT 0;
   CREATE TABLE squads (id TEXT PRIMARY KEY, data TEXT NOT NULL);
   CREATE TABLE squad_runs (id TEXT PRIMARY KEY, task_id TEXT NOT NULL, data TEXT NOT NULL);
   CREATE INDEX squad_runs_task ON squad_runs(task_id);
