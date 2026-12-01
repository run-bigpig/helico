CREATE TABLE task_repos (
     task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
     position INTEGER NOT NULL,
     path TEXT NOT NULL,
     worktree_path TEXT,
     branch TEXT,
     PRIMARY KEY (task_id, position)
   );
   INSERT INTO task_repos (task_id, position, path, worktree_path, branch)
     SELECT id, 0, repo_path, worktree_path, branch FROM tasks WHERE repo_path IS NOT NULL;
   ALTER TABLE tasks DROP COLUMN repo_path;
   ALTER TABLE tasks DROP COLUMN worktree_path;
   ALTER TABLE tasks DROP COLUMN branch;
   CREATE TABLE task_dependencies (
     task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
     depends_on TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
     PRIMARY KEY (task_id, depends_on)
   );
   CREATE INDEX task_dependencies_depends_on ON task_dependencies(depends_on);
