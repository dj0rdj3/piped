CREATE TABLE plugin_settings (
    plugin_id VARCHAR(48) PRIMARY KEY,
    version BIGINT NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
