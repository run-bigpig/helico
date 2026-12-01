CREATE TABLE small_model_jobs (id TEXT PRIMARY KEY, conversation_id TEXT, ended_at INTEGER, data TEXT NOT NULL);
   CREATE INDEX small_model_jobs_ended ON small_model_jobs(ended_at);
