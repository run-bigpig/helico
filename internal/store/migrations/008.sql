ALTER TABLE tasks ADD COLUMN source_snapshot TEXT;
   UPDATE tasks SET source = json_object(
       'provider', 'jira', 'instance', 'default', 'name', 'Jira',
       'key', json_extract(source, '$.key'), 'url', json_extract(source, '$.url'))
     WHERE source IS NOT NULL AND json_valid(source) AND json_extract(source, '$.kind') = 'jira';
   CREATE TABLE dismissed_issues_v2 (
     provider TEXT NOT NULL,
     instance TEXT NOT NULL,
     key TEXT NOT NULL,
     dismissed_at INTEGER NOT NULL,
     PRIMARY KEY (provider, instance, key)
   );
   INSERT INTO dismissed_issues_v2 (provider, instance, key, dismissed_at)
     SELECT kind, 'default', key, dismissed_at FROM dismissed_issues;
   DROP TABLE dismissed_issues;
   ALTER TABLE dismissed_issues_v2 RENAME TO dismissed_issues;
