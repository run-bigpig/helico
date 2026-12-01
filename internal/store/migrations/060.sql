CREATE TABLE browser_history (url TEXT NOT NULL, opened_by TEXT NOT NULL, title TEXT NOT NULL, visited_at INTEGER NOT NULL, visits INTEGER NOT NULL, PRIMARY KEY (url, opened_by));
   CREATE INDEX browser_history_visited ON browser_history (visited_at);
