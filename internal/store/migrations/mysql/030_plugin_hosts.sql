CREATE TABLE plugin_hosts (
    plugin_id VARCHAR(48) NOT NULL,
    source VARCHAR(64) NOT NULL,
    remote_id VARCHAR(64) NOT NULL,
    host_id VARCHAR(32) NOT NULL UNIQUE,
    PRIMARY KEY (plugin_id, source, remote_id),
    FOREIGN KEY (host_id) REFERENCES hosts(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
