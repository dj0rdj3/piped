ALTER TABLE jobs ADD COLUMN notification_policy VARCHAR(16) NOT NULL DEFAULT 'always' CHECK (notification_policy IN ('always', 'non_success'));
