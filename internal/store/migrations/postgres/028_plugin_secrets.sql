CREATE TABLE plugin_secrets (
    plugin_id TEXT NOT NULL,
    name VARCHAR(48) NOT NULL,
    encrypted_value BYTEA NOT NULL,
    PRIMARY KEY (plugin_id, name),
    FOREIGN KEY (plugin_id) REFERENCES plugin_settings(plugin_id) ON DELETE CASCADE
);
