CREATE TABLE restore_state (
    id BIGINT PRIMARY KEY CHECK (id = 1),
    snapshot_id VARCHAR(64) NOT NULL
) ENGINE=InnoDB;
