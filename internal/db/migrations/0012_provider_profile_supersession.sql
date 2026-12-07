-- Record explicit legacy name-only profile retirement when upgraded to a verified durable id: profile.
ALTER TABLE provider_profiles ADD COLUMN superseded_by_profile_key TEXT;
