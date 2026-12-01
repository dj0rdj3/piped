CREATE TABLE plugin_secrets (
    plugin_id VARCHAR(48) NOT NULL,
    name VARCHAR(48) NOT NULL,
    encrypted_value MEDIUMBLOB NOT NULL,
    PRIMARY KEY (plugin_id, name),
    FOREIGN KEY (plugin_id) REFERENCES plugin_settings(plugin_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
