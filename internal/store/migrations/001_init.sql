-- Times are Unix seconds, UTC.

-- Raw data from Gerrit -------------------------------------------------------

CREATE TABLE projects (
    name        TEXT PRIMARY KEY,
    namespace   TEXT NOT NULL,
    state       TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    seen_at     INTEGER NOT NULL
);

CREATE TABLE accounts (
    id           INTEGER PRIMARY KEY,
    username     TEXT NOT NULL DEFAULT '',
    name         TEXT NOT NULL DEFAULT '',
    email        TEXT NOT NULL DEFAULT '',
    service_user INTEGER NOT NULL DEFAULT 0
);

-- Every email seen for an account: its preferred email, and git author
-- emails of its changes when the author name matches the account name.
CREATE TABLE account_emails (
    email      TEXT NOT NULL,
    account_id INTEGER NOT NULL,
    PRIMARY KEY (email, account_id)
);
CREATE INDEX account_emails_account ON account_emails (account_id);

CREATE TABLE changes (
    number       INTEGER PRIMARY KEY,
    project      TEXT NOT NULL,
    branch       TEXT NOT NULL,
    change_id    TEXT NOT NULL,
    subject      TEXT NOT NULL,
    status       TEXT NOT NULL,
    owner_id     INTEGER NOT NULL,
    created      INTEGER NOT NULL,
    updated      INTEGER NOT NULL,
    submitted    INTEGER,
    insertions   INTEGER NOT NULL,
    deletions    INTEGER NOT NULL,
    author_name  TEXT NOT NULL DEFAULT '',
    author_email TEXT NOT NULL DEFAULT ''
);
CREATE INDEX changes_project ON changes (project);
CREATE INDEX changes_updated ON changes (updated);

CREATE TABLE patchsets (
    change      INTEGER NOT NULL,
    number      INTEGER NOT NULL,
    uploader_id INTEGER NOT NULL,
    created     INTEGER NOT NULL,
    PRIMARY KEY (change, number)
);

-- Votes parsed from review messages: the full history, one row per vote.
CREATE TABLE votes (
    change     INTEGER NOT NULL,
    message_id TEXT NOT NULL,
    label      TEXT NOT NULL,
    patchset   INTEGER NOT NULL,
    account_id INTEGER NOT NULL,
    value      INTEGER NOT NULL,
    date       INTEGER NOT NULL,
    PRIMARY KEY (change, message_id, label)
);

CREATE TABLE coauthors (
    change INTEGER NOT NULL,
    email  TEXT NOT NULL,
    name   TEXT NOT NULL,
    PRIMARY KEY (change, email)
);

-- Per change and account: how many review messages, and how many of them
-- look like CI build reports (used to detect CI accounts).
CREATE TABLE message_stats (
    change     INTEGER NOT NULL,
    account_id INTEGER NOT NULL,
    messages   INTEGER NOT NULL,
    ci_reports INTEGER NOT NULL,
    PRIMARY KEY (change, account_id)
);

CREATE TABLE sync_state (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);

-- Affiliation data, replaced on each default_data.json change ------------------

CREATE TABLE people (
    id           INTEGER PRIMARY KEY,
    name         TEXT NOT NULL,
    launchpad_id TEXT NOT NULL DEFAULT ''
);

CREATE TABLE stints (
    person_id INTEGER NOT NULL,
    seq       INTEGER NOT NULL,
    company   TEXT NOT NULL,
    end_date  INTEGER,
    PRIMARY KEY (person_id, seq)
);

CREATE TABLE releases (
    name     TEXT PRIMARY KEY,
    end_date INTEGER NOT NULL
);

-- Attributed facts, rebuilt from the tables above ------------------------------

CREATE TABLE events (
    kind        TEXT NOT NULL,    -- commit, patchset, review, approve
    date        INTEGER NOT NULL,
    release     TEXT NOT NULL,
    project     TEXT NOT NULL,
    namespace   TEXT NOT NULL,
    branch      TEXT NOT NULL,
    person_key  TEXT NOT NULL,    -- p:<default_data id>, a:<account id> or e:<email>
    person_name TEXT NOT NULL,
    company     TEXT NOT NULL,
    change      INTEGER NOT NULL,
    value       INTEGER NOT NULL DEFAULT 0,  -- vote value
    loc         INTEGER NOT NULL DEFAULT 0   -- lines added + removed (commits)
);
