CREATE TABLE known_repos (path TEXT PRIMARY KEY, used_at INTEGER NOT NULL);
   INSERT INTO known_repos (path, used_at)
     SELECT r.path, MAX(t.updated_at) FROM task_repos r JOIN tasks t ON t.id = r.task_id GROUP BY r.path;
