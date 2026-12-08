CREATE TABLE plugin_connection_trust (
    plugin_id VARCHAR(48) PRIMARY KEY,
    verification TEXT NOT NULL,
    FOREIGN KEY (plugin_id) REFERENCES plugin_settings(plugin_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
