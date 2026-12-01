ALTER TABLE tasks ADD COLUMN channel_source TEXT;
   CREATE UNIQUE INDEX tasks_channel_message ON tasks(json_extract(channel_source, '$.channelId'), json_extract(channel_source, '$.tenant'), json_extract(channel_source, '$.place'), json_extract(channel_source, '$.messageId')) WHERE channel_source IS NOT NULL;
