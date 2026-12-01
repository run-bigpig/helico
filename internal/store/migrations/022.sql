CREATE TABLE agent_runs (
     id TEXT PRIMARY KEY, task_id TEXT NOT NULL, kind TEXT NOT NULL, view TEXT NOT NULL,
     agent TEXT NOT NULL, model TEXT, effort TEXT,
     started_at INTEGER NOT NULL, ended_at INTEGER, ended_by TEXT, exit_code INTEGER,
     input_tokens INTEGER, output_tokens INTEGER, total_tokens INTEGER, work_ms INTEGER,
     outcome TEXT, outcome_at INTEGER
   );
   CREATE INDEX agent_runs_task ON agent_runs(task_id, started_at DESC);
