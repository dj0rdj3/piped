CREATE TABLE plugin_connection_trust (
    plugin_id TEXT PRIMARY KEY,
    verification TEXT NOT NULL,
    FOREIGN KEY (plugin_id) REFERENCES plugin_settings(plugin_id) ON DELETE CASCADE
);
