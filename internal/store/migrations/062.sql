ALTER TABLE discussions ADD COLUMN format TEXT NOT NULL DEFAULT 'roundtable';
   ALTER TABLE discussion_posts ADD COLUMN stage TEXT;
   ALTER TABLE discussion_posts ADD COLUMN version INTEGER;
   ALTER TABLE discussion_posts ADD COLUMN verdict TEXT;
