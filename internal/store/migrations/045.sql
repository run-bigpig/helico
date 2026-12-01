CREATE TABLE small_model_price_versions (id TEXT PRIMARY KEY, data TEXT NOT NULL);
   ALTER TABLE small_model_jobs ADD COLUMN price_version TEXT;
   ALTER TABLE small_model_jobs ADD COLUMN stats_data TEXT;
   CREATE INDEX small_model_jobs_unversioned ON small_model_jobs(id) WHERE price_version IS NULL;
