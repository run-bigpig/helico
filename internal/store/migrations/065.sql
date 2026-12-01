CREATE TABLE source_items(id TEXT PRIMARY KEY, data TEXT NOT NULL);
   CREATE TABLE source_targets(id TEXT PRIMARY KEY, data TEXT NOT NULL);
   CREATE TABLE source_comments(sequence INTEGER PRIMARY KEY AUTOINCREMENT, item_id TEXT NOT NULL, external_id TEXT NOT NULL, data TEXT NOT NULL, UNIQUE(item_id,external_id));
   CREATE INDEX source_comments_item ON source_comments(item_id,sequence);
   CREATE TABLE source_deliveries(id TEXT PRIMARY KEY, data TEXT NOT NULL);
   CREATE TABLE source_delivery_comments(delivery_id TEXT NOT NULL, comment_id TEXT NOT NULL, PRIMARY KEY(delivery_id,comment_id));
