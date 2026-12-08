CREATE TABLE restore_state (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    snapshot_id VARCHAR(64) NOT NULL
);
