CREATE TABLE mobile_devices (id TEXT PRIMARY KEY, name TEXT NOT NULL, platform TEXT NOT NULL, public_key TEXT NOT NULL UNIQUE,
     access TEXT NOT NULL, paired_at INTEGER NOT NULL, last_seen_at INTEGER);
   CREATE TABLE mobile_settings (id INTEGER PRIMARY KEY CHECK (id = 1), data TEXT NOT NULL);
