-- Older runs have no fingerprint and cannot be matched to a commit retry.
ALTER TABLE sync_runs ADD COLUMN commit_payload_sha256 TEXT;
