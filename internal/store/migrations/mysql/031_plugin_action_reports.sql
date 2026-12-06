CREATE TABLE plugin_action_reports (
    plugin_id VARCHAR(48) NOT NULL,
    action VARCHAR(48) NOT NULL,
    target_id VARCHAR(32),
    owner_id BIGINT,
    package_hash VARCHAR(64) NOT NULL DEFAULT '',
    version BIGINT NOT NULL DEFAULT 0,
    attempt_id VARCHAR(32) NOT NULL DEFAULT '',
    runtime_id VARCHAR(32) NOT NULL DEFAULT '',
    state VARCHAR(16) NOT NULL DEFAULT 'never',
    started_at BIGINT NOT NULL DEFAULT 0,
    finished_at BIGINT NOT NULL DEFAULT 0,
    notification VARCHAR(16) NOT NULL DEFAULT 'disabled',
    PRIMARY KEY (plugin_id, action),
    FOREIGN KEY (owner_id) REFERENCES users(id) ON DELETE SET NULL,
    FOREIGN KEY (target_id) REFERENCES notification_targets(id) ON DELETE RESTRICT
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
