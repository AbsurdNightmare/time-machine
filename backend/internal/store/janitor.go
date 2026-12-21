package store

import (
	"context"
	"time"
)

// ReapStaleRuns 把"创建超过 idleBeforeMS 且最近没有事件"的 running run 标为 failed。
// 场景：Agent 进程崩了、网络断了，run 会永远停在 running。
func (s *SQLite) ReapStaleRuns(ctx context.Context, idleBeforeMS int64) (int64, error) {
	now := time.Now().UnixMilli()
	res, err := s.db.ExecContext(ctx, `UPDATE runs
		SET status='failed', finished_at=?
		WHERE status='running'
		  AND created_at < ?
		  AND NOT EXISTS (
			SELECT 1 FROM events e
			WHERE e.run_id = runs.id AND e.timestamp > ?
		  )`, now, idleBeforeMS, idleBeforeMS)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// DeleteRunsOlderThan 删除过期 run；events/checkpoints 由外键级联删除。
func (s *SQLite) DeleteRunsOlderThan(ctx context.Context, beforeMS int64) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM runs WHERE created_at < ?`, beforeMS)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
