package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"

	_ "modernc.org/sqlite"

	"backend/internal/model"
)

var (
	ErrNotFound                   = errors.New("not found")
	ErrRunFinished                = errors.New("run is already finished")
	ErrStepOutOfOrder             = errors.New("step_id must not decrease")
	ErrCheckpointNotFound         = errors.New("checkpoint not found")
	ErrCheckpointNotForkable      = errors.New("checkpoint is not forkable")
	ErrSideEffectsNotAcknowledged = errors.New("irreversible side effects were not acknowledged")
	ErrIdempotencyConflict        = errors.New("idempotency key is already in use")
)

const runColumns = `id,parent_run_id,kind,agent_version,fork_from_step,fork_requested_step,checkpoint_step,
	agent_name,title,input,status,metadata,override,resume_url,resume_mode,idempotency_key,created_at,finished_at`

const eventColumns = `id,run_id,seq,step_id,parent_seq,node_name,event_type,content,payload,status,timestamp,client_event_id`

const checkpointColumns = `run_id,step_id,state,created_at,forkable,side_effects,agent_version,schema_version`

type SQLite struct {
	db     *sql.DB
	cipher *fieldCipher
}

type rowScanner interface {
	Scan(dest ...any) error
}

var tableStatements = []string{
	`CREATE TABLE IF NOT EXISTS runs (
		id                    TEXT PRIMARY KEY,
		parent_run_id         TEXT NOT NULL DEFAULT '',
		kind                  TEXT NOT NULL DEFAULT 'root',
		agent_version         TEXT NOT NULL DEFAULT '',
		fork_from_step        INTEGER NOT NULL DEFAULT 0,
		fork_requested_step   INTEGER NOT NULL DEFAULT 0,
		checkpoint_step       INTEGER NOT NULL DEFAULT 0,
		agent_name            TEXT NOT NULL,
		title                 TEXT NOT NULL DEFAULT '',
		input                 TEXT NOT NULL DEFAULT '',
		status                TEXT NOT NULL DEFAULT 'running',
		metadata              TEXT NOT NULL DEFAULT '{}',
		override              TEXT NOT NULL DEFAULT '',
		resume_url            TEXT NOT NULL DEFAULT '',
		resume_mode           TEXT NOT NULL DEFAULT 'none',
		idempotency_key       TEXT NOT NULL DEFAULT '',
		created_at            INTEGER NOT NULL,
		finished_at           INTEGER
	)`,
	`CREATE TABLE IF NOT EXISTS events (
		id              INTEGER PRIMARY KEY AUTOINCREMENT,
		run_id          TEXT NOT NULL,
		seq             INTEGER NOT NULL,
		step_id         INTEGER NOT NULL,
		parent_seq      INTEGER,
		node_name       TEXT NOT NULL,
		event_type      TEXT NOT NULL,
		content         TEXT NOT NULL DEFAULT '',
		payload         TEXT NOT NULL DEFAULT '{}',
		status          TEXT NOT NULL DEFAULT 'ok',
		timestamp       INTEGER NOT NULL,
		client_event_id TEXT NOT NULL DEFAULT '',
		UNIQUE (run_id, seq),
		FOREIGN KEY (run_id) REFERENCES runs(id) ON DELETE CASCADE
	)`,
	`CREATE TABLE IF NOT EXISTS checkpoints (
		run_id         TEXT NOT NULL,
		step_id        INTEGER NOT NULL,
		state          TEXT NOT NULL,
		created_at     INTEGER NOT NULL,
		forkable       INTEGER NOT NULL DEFAULT 1,
		side_effects   TEXT NOT NULL DEFAULT 'none',
		agent_version  TEXT NOT NULL DEFAULT '',
		schema_version INTEGER NOT NULL DEFAULT 1,
		PRIMARY KEY (run_id, step_id),
		FOREIGN KEY (run_id) REFERENCES runs(id) ON DELETE CASCADE
	)`,
}

// columnMigrations 让旧版本创建的 SQLite 文件可以就地升级。
// 新库虽然建表时已有这些列，但 ensureColumn 会安全地跳过它们。
var columnMigrations = []struct {
	table  string
	column string
	ddl    string
}{
	{"runs", "kind", "TEXT NOT NULL DEFAULT 'root'"},
	{"runs", "agent_version", "TEXT NOT NULL DEFAULT ''"},
	{"runs", "fork_from_step", "INTEGER NOT NULL DEFAULT 0"},
	{"runs", "fork_requested_step", "INTEGER NOT NULL DEFAULT 0"},
	{"runs", "checkpoint_step", "INTEGER NOT NULL DEFAULT 0"},
	{"runs", "idempotency_key", "TEXT NOT NULL DEFAULT ''"},
	{"events", "client_event_id", "TEXT NOT NULL DEFAULT ''"},
	{"checkpoints", "forkable", "INTEGER NOT NULL DEFAULT 1"},
	{"checkpoints", "side_effects", "TEXT NOT NULL DEFAULT 'none'"},
	{"checkpoints", "agent_version", "TEXT NOT NULL DEFAULT ''"},
	{"checkpoints", "schema_version", "INTEGER NOT NULL DEFAULT 1"},
}

var indexStatements = []string{
	`CREATE INDEX IF NOT EXISTS idx_events_run_seq ON events (run_id, seq)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_runs_idempotency
		ON runs (idempotency_key) WHERE idempotency_key != ''`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_events_client_event
		ON events (run_id, client_event_id) WHERE client_event_id != ''`,
	`CREATE INDEX IF NOT EXISTS idx_runs_parent ON runs (parent_run_id)`,
}

func OpenSQLite(path, encryptionKey string) (*SQLite, error) {
	c, err := newFieldCipher(encryptionKey)
	if err != nil {
		return nil, fmt.Errorf("init cipher: %w", err)
	}
	dsn := fmt.Sprintf(
		"file:%s?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)",
		filepath.ToSlash(path),
	)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	for _, stmt := range tableStatements {
		if _, err := db.Exec(stmt); err != nil {
			db.Close()
			return nil, fmt.Errorf("migrate tables: %w", err)
		}
	}
	for _, m := range columnMigrations {
		if err := ensureColumn(db, m.table, m.column, m.ddl); err != nil {
			db.Close()
			return nil, fmt.Errorf("migrate %s.%s: %w", m.table, m.column, err)
		}
	}
	for _, stmt := range indexStatements {
		if _, err := db.Exec(stmt); err != nil {
			db.Close()
			return nil, fmt.Errorf("migrate indexes: %w", err)
		}
	}
	return &SQLite{db: db, cipher: c}, nil
}

func ensureColumn(db *sql.DB, table, column, ddl string) error {
	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notNull, pk int
		var name, ctype string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notNull, &dflt, &pk); err != nil {
			return err
		}
		if name == column {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	_, err = db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + column + ` ` + ddl)
	return err
}

func (s *SQLite) Close() error { return s.db.Close() }

func (s *SQLite) CreateRun(ctx context.Context, r *model.Run) error {
	if r.Kind == "" {
		r.Kind = model.KindRoot
	}
	if len(r.Metadata) == 0 {
		r.Metadata = json.RawMessage(`{}`)
	}
	if r.ResumeMode == "" {
		r.ResumeMode = model.ResumeNone
	}
	if r.Status == "" {
		r.Status = model.StatusRunning
	}
	if r.CreatedAt == 0 {
		r.CreatedAt = model.NowMS()
	}
	if r.IdempotencyKey != "" {
		var one int
		err := s.db.QueryRowContext(ctx, `SELECT 1 FROM runs WHERE idempotency_key=?`, r.IdempotencyKey).Scan(&one)
		if err == nil {
			return ErrIdempotencyConflict
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	input, err := s.cipher.encrypt(r.Input)
	if err != nil {
		return err
	}
	metadata, err := s.cipher.encrypt(string(r.Metadata))
	if err != nil {
		return err
	}
	override, err := s.cipher.encrypt(r.Override)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO runs
		(id,parent_run_id,kind,agent_version,fork_from_step,fork_requested_step,checkpoint_step,
		 agent_name,title,input,status,metadata,override,resume_url,resume_mode,idempotency_key,created_at,finished_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		r.ID, r.ParentRunID, r.Kind, r.AgentVersion, r.ForkFromStep, r.ForkRequestedStep, r.CheckpointStep,
		r.AgentName, r.Title, input, r.Status, metadata, override, r.ResumeURL, r.ResumeMode,
		r.IdempotencyKey, r.CreatedAt, nullI64(r.FinishedAt),
	)
	if err != nil && r.IdempotencyKey != "" {
		var one int
		if lookupErr := s.db.QueryRowContext(ctx, `SELECT 1 FROM runs WHERE idempotency_key=?`, r.IdempotencyKey).Scan(&one); lookupErr == nil {
			return ErrIdempotencyConflict
		}
	}
	return err
}

func (s *SQLite) GetRun(ctx context.Context, id string) (*model.Run, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+runColumns+` FROM runs WHERE id=?`, id)
	return s.scanRun(row)
}

func (s *SQLite) GetRunByIdempotencyKey(ctx context.Context, key string) (*model.Run, error) {
	if key == "" {
		return nil, ErrNotFound
	}
	row := s.db.QueryRowContext(ctx, `SELECT `+runColumns+` FROM runs WHERE idempotency_key=?`, key)
	return s.scanRun(row)
}

func (s *SQLite) ListRuns(ctx context.Context, limit int) ([]*model.Run, error) {
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+runColumns+` FROM runs ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]*model.Run, 0, limit)
	for rows.Next() {
		r, err := s.scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *SQLite) SetRunStatus(ctx context.Context, id, status string, finishedAt *int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE runs SET status=?, finished_at=? WHERE id=?`,
		status, nullI64(finishedAt), id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// TransitionRunStatus 只在当前状态等于 from 时更新，避免平台的失败回写覆盖 Agent 已写入的终态。
func (s *SQLite) TransitionRunStatus(ctx context.Context, id, from, to string, finishedAt *int64) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE runs SET status=?, finished_at=? WHERE id=? AND status=?`,
		to, nullI64(finishedAt), id, from)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func (s *SQLite) AppendEvents(ctx context.Context, runID string, in []model.Event) ([]model.Event, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var status string
	if err := tx.QueryRowContext(ctx, `SELECT status FROM runs WHERE id=?`, runID).Scan(&status); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	finished := status != model.StatusRunning

	var seq int64
	var maxStep int
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(seq),0), COALESCE(MAX(step_id),0) FROM events WHERE run_id=?`, runID,
	).Scan(&seq, &maxStep); err != nil {
		return nil, err
	}

	out := make([]model.Event, 0, len(in))
	for _, e := range in {
		if e.ClientEventID != "" {
			row := tx.QueryRowContext(ctx,
				`SELECT `+eventColumns+` FROM events WHERE run_id=? AND client_event_id=?`,
				runID, e.ClientEventID)
			existing, lookupErr := s.scanEvent(row)
			if lookupErr == nil {
				// 幂等重试：返回已存在的事件，不消耗新的 seq。
				out = append(out, *existing)
				continue
			}
			if !errors.Is(lookupErr, ErrNotFound) {
				return nil, lookupErr
			}
		}
		// 终态 run 只允许“重试已存在的事件”（靠 client_event_id 去重），
		// 不允许插入新事件。这样 finish 事件响应丢失后的重试不会变成 409。
		if finished {
			return nil, ErrRunFinished
		}
		if e.Timestamp == 0 {
			e.Timestamp = model.NowMS()
		}
		if e.Status == "" {
			e.Status = "ok"
		}
		if len(e.Payload) == 0 {
			e.Payload = json.RawMessage(`{}`)
		}
		seq++
		e.RunID = runID
		e.Seq = seq
		if e.StepID == 0 {
			e.StepID = int(seq)
			if e.StepID < maxStep {
				e.StepID = maxStep
			}
		} else if e.StepID < maxStep {
			return nil, ErrStepOutOfOrder
		}
		content, err := s.cipher.encrypt(e.Content)
		if err != nil {
			return nil, err
		}
		payload, err := s.cipher.encrypt(string(e.Payload))
		if err != nil {
			return nil, err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO events
			(run_id,seq,step_id,parent_seq,node_name,event_type,content,payload,status,timestamp,client_event_id)
			VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
			e.RunID, e.Seq, e.StepID, nullI64(e.ParentSeq), e.NodeName,
			e.EventType, content, payload, e.Status, e.Timestamp, e.ClientEventID,
		)
		if err != nil {
			return nil, err
		}
		e.ID, err = res.LastInsertId()
		if err != nil {
			return nil, err
		}
		maxStep = e.StepID
		out = append(out, e)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *SQLite) ListEvents(ctx context.Context, runID string, afterSeq int64) ([]model.Event, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+eventColumns+` FROM events WHERE run_id=? AND seq>? ORDER BY seq`, runID, afterSeq)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]model.Event, 0, 16)
	for rows.Next() {
		e, err := s.scanEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *e)
	}
	return out, rows.Err()
}

func (s *SQLite) HasStep(ctx context.Context, runID string, stepID int) (bool, error) {
	var one int
	err := s.db.QueryRowContext(ctx,
		`SELECT 1 FROM events WHERE run_id=? AND step_id=? LIMIT 1`, runID, stepID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *SQLite) SaveCheckpoint(ctx context.Context, runID string, stepID int, state json.RawMessage, meta model.CheckpointMeta) error {
	if len(state) == 0 {
		return errors.New("empty checkpoint")
	}
	if meta.SideEffects == "" {
		meta.SideEffects = model.SideEffectsNone
	}
	if meta.SchemaVersion == 0 {
		meta.SchemaVersion = model.CheckpointSchemaVersion
	}
	encState, err := s.cipher.encrypt(string(state))
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO checkpoints
		(run_id,step_id,state,created_at,forkable,side_effects,agent_version,schema_version)
		VALUES (?,?,?,?,?,?,?,?)
		ON CONFLICT(run_id,step_id) DO UPDATE SET
			state=excluded.state, created_at=excluded.created_at, forkable=excluded.forkable,
			side_effects=excluded.side_effects, agent_version=excluded.agent_version,
			schema_version=excluded.schema_version`,
		runID, stepID, encState, model.NowMS(), boolInt(meta.Forkable), meta.SideEffects,
		meta.AgentVersion, meta.SchemaVersion,
	)
	return err
}

func (s *SQLite) GetCheckpoint(ctx context.Context, runID string, stepID int) (*model.Checkpoint, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+checkpointColumns+` FROM checkpoints WHERE run_id=? AND step_id=?`, runID, stepID)
	return s.scanCheckpoint(row)
}

func (s *SQLite) GetLatestCheckpoint(ctx context.Context, runID string, maxStep int) (*model.Checkpoint, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+checkpointColumns+` FROM checkpoints
		 WHERE run_id=? AND step_id<=? ORDER BY step_id DESC LIMIT 1`, runID, maxStep)
	return s.scanCheckpoint(row)
}

// ForkRun 在同一个事务里复制前缀事件、选择 checkpoint 并创建子 run。
// 约定：checkpoint step N 表示“第 N 步开始前”的状态，因此恢复时会重做第 N 步，
// 复制到子 run 的前缀事件必须满足 step_id < N（resume）或 step_id < from_step（replay）。
func (s *SQLite) ForkRun(ctx context.Context, parentID string, fromStep int, child *model.Run, allowSideEffects bool) (*model.Checkpoint, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var parentVersion string
	if err := tx.QueryRowContext(ctx, `SELECT agent_version FROM runs WHERE id=?`, parentID).Scan(&parentVersion); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}

	effectiveStep := fromStep
	var restored *model.Checkpoint
	if child.ResumeMode == model.ResumeResume {
		restored, err = s.getLatestCheckpointTx(ctx, tx, parentID, fromStep)
		if errors.Is(err, ErrNotFound) {
			return nil, ErrCheckpointNotFound
		}
		if err != nil {
			return nil, err
		}
		if !restored.Meta.Forkable {
			return nil, ErrCheckpointNotForkable
		}
		if restored.Meta.SideEffects == model.SideEffectsIrreversible && !allowSideEffects {
			return nil, ErrSideEffectsNotAcknowledged
		}
		effectiveStep = restored.StepID
		child.CheckpointStep = restored.StepID
	} else {
		child.CheckpointStep = 0
	}

	child.ParentRunID = parentID
	child.Kind = model.KindFork
	child.ForkFromStep = effectiveStep
	if child.ForkRequestedStep == 0 {
		child.ForkRequestedStep = fromStep
	}
	if child.AgentVersion == "" {
		child.AgentVersion = parentVersion
	}
	if child.Status == "" {
		child.Status = model.StatusRunning
	}
	if child.CreatedAt == 0 {
		child.CreatedAt = model.NowMS()
	}
	if len(child.Metadata) == 0 {
		child.Metadata = json.RawMessage(`{}`)
	}
	if child.IdempotencyKey != "" {
		var one int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM runs WHERE idempotency_key=?`, child.IdempotencyKey).Scan(&one)
		if err == nil {
			return nil, ErrIdempotencyConflict
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}

	input, err := s.cipher.encrypt(child.Input)
	if err != nil {
		return nil, err
	}
	metadata, err := s.cipher.encrypt(string(child.Metadata))
	if err != nil {
		return nil, err
	}
	override, err := s.cipher.encrypt(child.Override)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO runs
		(id,parent_run_id,kind,agent_version,fork_from_step,fork_requested_step,checkpoint_step,
		 agent_name,title,input,status,metadata,override,resume_url,resume_mode,idempotency_key,created_at,finished_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		child.ID, parentID, child.Kind, child.AgentVersion, child.ForkFromStep, child.ForkRequestedStep,
		child.CheckpointStep, child.AgentName, child.Title, input, child.Status, metadata, override,
		child.ResumeURL, child.ResumeMode, child.IdempotencyKey, child.CreatedAt, nil,
	); err != nil {
		if child.IdempotencyKey != "" {
			var one int
			if lookupErr := tx.QueryRowContext(ctx, `SELECT 1 FROM runs WHERE idempotency_key=?`, child.IdempotencyKey).Scan(&one); lookupErr == nil {
				return nil, ErrIdempotencyConflict
			}
		}
		return nil, err
	}

	// 前缀事件在父 run 中 seq 不一定从 1 开始连续；复制时重排 seq，并重映射 parent_seq。
	rows, err := tx.QueryContext(ctx, `SELECT
		seq,step_id,parent_seq,node_name,event_type,content,payload,status,timestamp
		FROM events WHERE run_id=? AND step_id<? ORDER BY seq`, parentID, effectiveStep)
	if err != nil {
		return nil, err
	}
	type prefixRow struct {
		oldSeq    int64
		stepID    int
		parentSeq sql.NullInt64
		nodeName  string
		eventType string
		content   string
		payload   string
		status    string
		timestamp int64
	}
	var prefix []prefixRow
	for rows.Next() {
		var p prefixRow
		if err := rows.Scan(&p.oldSeq, &p.stepID, &p.parentSeq, &p.nodeName, &p.eventType,
			&p.content, &p.payload, &p.status, &p.timestamp); err != nil {
			rows.Close()
			return nil, err
		}
		prefix = append(prefix, p)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	remap := make(map[int64]int64, len(prefix))
	for i, p := range prefix {
		remap[p.oldSeq] = int64(i + 1)
	}
	for i, p := range prefix {
		var parent any
		if p.parentSeq.Valid {
			if newParent, ok := remap[p.parentSeq.Int64]; ok {
				parent = newParent
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO events
			(run_id,seq,step_id,parent_seq,node_name,event_type,content,payload,status,timestamp,client_event_id)
			VALUES (?,?,?,?,?,?,?,?,?,?,'')`,
			child.ID, int64(i+1), p.stepID, parent, p.nodeName, p.eventType,
			p.content, p.payload, p.status, p.timestamp,
		); err != nil {
			return nil, err
		}
	}

	if restored != nil {
		if _, err := tx.ExecContext(ctx, `INSERT INTO checkpoints
			(run_id,step_id,state,created_at,forkable,side_effects,agent_version,schema_version)
			SELECT ?, step_id, state, created_at, forkable, side_effects, agent_version, schema_version
			FROM checkpoints WHERE run_id=? AND step_id=?`,
			child.ID, parentID, restored.StepID,
		); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return restored, nil
}

func (s *SQLite) getLatestCheckpointTx(ctx context.Context, tx *sql.Tx, runID string, maxStep int) (*model.Checkpoint, error) {
	row := tx.QueryRowContext(ctx,
		`SELECT `+checkpointColumns+` FROM checkpoints
		 WHERE run_id=? AND step_id<=? ORDER BY step_id DESC LIMIT 1`, runID, maxStep)
	return s.scanCheckpoint(row)
}

func (s *SQLite) scanRun(scanner rowScanner) (*model.Run, error) {
	var r model.Run
	var metadata, resumeMode string
	var finished sql.NullInt64

	err := scanner.Scan(
		&r.ID, &r.ParentRunID, &r.Kind, &r.AgentVersion, &r.ForkFromStep,
		&r.ForkRequestedStep, &r.CheckpointStep, &r.AgentName, &r.Title, &r.Input,
		&r.Status, &metadata, &r.Override, &r.ResumeURL, &resumeMode,
		&r.IdempotencyKey, &r.CreatedAt, &finished,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if r.Kind == "" {
		r.Kind = model.KindRoot
	}
	input, err := s.cipher.decrypt(r.Input)
	if err != nil {
		return nil, err
	}
	r.Input = input
	metadata, err = s.cipher.decrypt(metadata)
	if err != nil {
		return nil, err
	}
	if metadata == "" {
		metadata = "{}"
	}
	override, err := s.cipher.decrypt(r.Override)
	if err != nil {
		return nil, err
	}
	r.Override = override
	r.Metadata = json.RawMessage(metadata)
	r.ResumeMode = resumeMode
	if finished.Valid {
		v := finished.Int64
		r.FinishedAt = &v
	}
	return &r, nil
}

func (s *SQLite) scanEvent(scanner rowScanner) (*model.Event, error) {
	var e model.Event
	var parent sql.NullInt64
	var payload string

	err := scanner.Scan(
		&e.ID, &e.RunID, &e.Seq, &e.StepID, &parent, &e.NodeName,
		&e.EventType, &e.Content, &payload, &e.Status, &e.Timestamp, &e.ClientEventID,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	content, err := s.cipher.decrypt(e.Content)
	if err != nil {
		return nil, err
	}
	e.Content = content
	payload, err = s.cipher.decrypt(payload)
	if err != nil {
		return nil, err
	}
	if payload == "" {
		payload = "{}"
	}
	if parent.Valid {
		v := parent.Int64
		e.ParentSeq = &v
	}
	e.Payload = json.RawMessage(payload)
	return &e, nil
}

func (s *SQLite) scanCheckpoint(scanner rowScanner) (*model.Checkpoint, error) {
	var cp model.Checkpoint
	var state string
	var forkable int
	err := scanner.Scan(
		&cp.RunID, &cp.StepID, &state, &cp.CreatedAt, &forkable,
		&cp.Meta.SideEffects, &cp.Meta.AgentVersion, &cp.Meta.SchemaVersion,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	cp.Meta.Forkable = forkable != 0
	if cp.Meta.SideEffects == "" {
		cp.Meta.SideEffects = model.SideEffectsNone
	}
	if cp.Meta.SchemaVersion == 0 {
		cp.Meta.SchemaVersion = model.CheckpointSchemaVersion
	}
	state, err = s.cipher.decrypt(state)
	if err != nil {
		return nil, err
	}
	cp.State = json.RawMessage(state)
	return &cp, nil
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func nullI64(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}
