CREATE TABLE plugin_configurations (
    id VARCHAR(48) PRIMARY KEY,
    plugin_id VARCHAR(48) NOT NULL,
    name VARCHAR(100) NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
