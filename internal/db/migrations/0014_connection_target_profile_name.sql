-- Add optional target_profile_name on connections for multi-profile provider syncs (#44).

ALTER TABLE connections
    ADD COLUMN target_profile_name TEXT NOT NULL DEFAULT '';
