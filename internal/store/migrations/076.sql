CREATE TABLE squad_calls (id TEXT PRIMARY KEY, parent_id TEXT NOT NULL, ref TEXT NOT NULL,
     task_id TEXT NOT NULL UNIQUE, data TEXT NOT NULL, UNIQUE(parent_id, ref));
   CREATE TABLE delegation_deliveries (id TEXT PRIMARY KEY, parent_id TEXT NOT NULL, data TEXT NOT NULL, sent INTEGER NOT NULL DEFAULT 0);
   CREATE INDEX delegation_deliveries_parent ON delegation_deliveries(parent_id, sent);
