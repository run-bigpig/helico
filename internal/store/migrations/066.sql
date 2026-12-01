CREATE TABLE pull_requests(
     task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
     repo_path TEXT NOT NULL,
     data TEXT NOT NULL,
     suppressed TEXT NOT NULL DEFAULT '[]',
     PRIMARY KEY(task_id, repo_path)
   );
