ALTER TABLE tasks ADD COLUMN source TEXT;
   CREATE TABLE dismissed_issues (
     kind TEXT NOT NULL,
     key TEXT NOT NULL,
     dismissed_at INTEGER NOT NULL,
     PRIMARY KEY (kind, key)
   );
