CREATE TABLE plugin_schedules (
    plugin_id VARCHAR(48) PRIMARY KEY,
    package_hash VARCHAR(64) NOT NULL,
    action VARCHAR(48) NOT NULL,
    owner_id BIGINT NOT NULL,
    scopes TEXT NOT NULL,
    interval_minutes INTEGER NOT NULL,
    enabled INTEGER NOT NULL,
    next_run BIGINT NOT NULL,
    version BIGINT NOT NULL,
    FOREIGN KEY (owner_id) REFERENCES users(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
