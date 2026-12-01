ALTER TABLE tasks ADD COLUMN plan TEXT;
   ALTER TABLE conversations ADD COLUMN task_id TEXT;
   CREATE INDEX conversations_task ON conversations(task_id);
   ALTER TABLE conversation_stages ADD COLUMN plan_only INTEGER NOT NULL DEFAULT 0;
