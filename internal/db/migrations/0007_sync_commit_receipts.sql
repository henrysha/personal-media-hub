-- A receipt binds the original result to its lease owner. Older runs have no receipt.
ALTER TABLE sync_runs ADD COLUMN commit_receipt_json TEXT;
