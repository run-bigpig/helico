ALTER TABLE terminals ADD COLUMN conversation_id TEXT;
   ALTER TABLE terminals ADD COLUMN command TEXT;
   ALTER TABLE terminals ADD COLUMN exited INTEGER NOT NULL DEFAULT 0;
   ALTER TABLE terminals ADD COLUMN exit_code INTEGER;
