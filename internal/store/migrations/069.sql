CREATE TABLE source_investigation_settings (id TEXT PRIMARY KEY, data TEXT NOT NULL);
   CREATE TABLE source_investigation_seen (binding TEXT NOT NULL, key TEXT NOT NULL, run_id TEXT, PRIMARY KEY(binding,key));
   CREATE TABLE source_investigation_runs (id TEXT PRIMARY KEY, instance_key TEXT NOT NULL, binding TEXT NOT NULL, key TEXT NOT NULL, data TEXT NOT NULL, UNIQUE(binding,key));
   CREATE INDEX source_investigation_runs_instance ON source_investigation_runs(instance_key);
   CREATE INDEX source_investigation_runs_status ON source_investigation_runs(json_extract(data,'$.status'));
   ALTER TABLE conversations ADD COLUMN auto_investigation_id TEXT;
