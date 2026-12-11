ALTER TABLE discussions ADD COLUMN meeting_options TEXT;
ALTER TABLE discussions ADD COLUMN round_roster TEXT NOT NULL DEFAULT '[]';
ALTER TABLE discussions ADD COLUMN end_reason TEXT;
ALTER TABLE discussion_posts ADD COLUMN reply_to TEXT;
ALTER TABLE discussion_posts ADD COLUMN stance TEXT;
