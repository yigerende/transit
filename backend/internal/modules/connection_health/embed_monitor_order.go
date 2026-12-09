package connection_health

import "context"

// Reorder only display positions. Detection configuration, jobs and history are
// untouched, and private monitors retain their place when publication changes.
func (r *embedMonitorRepository) reorder(ctx context.Context, user, workspace string, ids []string) error {
	if ids == nil || len(ids) > 50 {
		return requestError("请提交当前工作区的完整检测项顺序")
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id == "" || len(id) > 120 || seen[id] {
			return requestError("检测项顺序包含无效或重复项目")
		}
		seen[id] = true
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "embed-monitor:"+user+":"+workspace); err != nil {
		return err
	}
	// Lock targets against concurrent deletion; creates/edits share the workspace lock.
	rows, err := tx.Query(ctx, `SELECT id FROM embed_group_monitors WHERE user_id=$1 AND admin_account_id=$2 ORDER BY id FOR UPDATE`, user, workspace)
	if err != nil {
		return err
	}
	count, valid := 0, true
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		count++
		if !seen[id] {
			valid = false
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if !valid || count != len(ids) {
		return requestError("检测项已发生变化，请取消排序、刷新后重试")
	}
	_, err = tx.Exec(ctx, `UPDATE embed_group_monitors m SET sort_order=o.position::integer
        FROM unnest($3::text[]) WITH ORDINALITY AS o(id,position)
        WHERE m.id=o.id AND m.user_id=$1 AND m.admin_account_id=$2`, user, workspace, ids)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}
