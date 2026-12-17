-- Time to merge of commit events: seconds from the change's creation (first
-- patch set) to its merge. Filled by the next events rebuild.
ALTER TABLE events ADD COLUMN ttm INTEGER NOT NULL DEFAULT 0;
