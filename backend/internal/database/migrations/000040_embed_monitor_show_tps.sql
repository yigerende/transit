-- Preserve existing visibility; this affects only the public embed board.
ALTER TABLE embed_group_monitor_boards
 ADD COLUMN IF NOT EXISTS show_tps boolean NOT NULL DEFAULT true;
