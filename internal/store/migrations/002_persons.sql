-- One row per person seen in events, for the person search. Rebuilt with
-- the events table.
CREATE TABLE persons (
    person_key TEXT PRIMARY KEY,
    name       TEXT NOT NULL,
    emails     TEXT NOT NULL DEFAULT '',  -- lowercase, space separated
    company    TEXT NOT NULL DEFAULT '',  -- company of the latest event
    last_at    INTEGER NOT NULL DEFAULT 0,
    events     INTEGER NOT NULL DEFAULT 0
);
