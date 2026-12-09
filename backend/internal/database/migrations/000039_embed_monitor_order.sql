-- Equal positions preserve the existing creation order until explicitly sorted.
ALTER TABLE embed_group_monitors
 ADD COLUMN IF NOT EXISTS sort_order integer NOT NULL DEFAULT 0 CHECK (sort_order >= 0);
