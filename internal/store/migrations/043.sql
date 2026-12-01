ALTER TABLE conversations ADD COLUMN helper_of TEXT;
   CREATE UNIQUE INDEX conversations_helper ON conversations(helper_of) WHERE helper_of IS NOT NULL;
