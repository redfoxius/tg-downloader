-- Protected posts and comments viewed in the client: their text and file list are kept only
-- encrypted (AES-GCM, key next to the session). Plain text columns stay empty for them.
ALTER TABLE posts ADD COLUMN sealed BLOB;
ALTER TABLE comments ADD COLUMN protected INTEGER NOT NULL DEFAULT 0;
ALTER TABLE comments ADD COLUMN sealed BLOB;
