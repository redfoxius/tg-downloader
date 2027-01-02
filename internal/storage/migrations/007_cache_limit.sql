-- Per-channel size limit for the reader's file cache (data/<channel>/cache); 0 = unlimited.
ALTER TABLE channel_settings ADD COLUMN cache_limit_mb INTEGER NOT NULL DEFAULT 0;
