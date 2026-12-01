ALTER TABLE tasks ADD COLUMN refine_session_id TEXT;
   ALTER TABLE tasks ADD COLUMN proposal TEXT;
   ALTER TABLE tasks ADD COLUMN previous_details TEXT;
   CREATE INDEX tasks_refine_session ON tasks(refine_session_id);
