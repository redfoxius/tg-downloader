-- Posts with content protection are kept only as thread anchors: id, date and comment count, never text or files.
ALTER TABLE posts ADD COLUMN protected INTEGER NOT NULL DEFAULT 0;
