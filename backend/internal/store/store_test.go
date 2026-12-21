package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"backend/internal/model"
)

func openTestStore(t *testing.T, key string) *SQLite {
	t.Helper()
	st, err := OpenSQLite(filepath.Join(t.TempDir(), "test.db"), key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func mustCreateRun(t *testing.T, st *SQLite, r *model.Run) {
	t.Helper()
	if err := st.CreateRun(context.Background(), r); err != nil {
		t.Fatal(err)
	}
}

func mustAppend(t *testing.T, st *SQLite, runID string, events ...model.Event) []model.Event {
	t.Helper()
	saved, err := st.AppendEvents(context.Background(), runID, events)
	if err != nil {
		t.Fatal(err)
	}
	return saved
}

func newParent(mode string) *model.Run {
	return &model.Run{
		ID:           "run_parent",
		AgentName:    "test-agent",
		AgentVersion: "v1",
		Title:        "parent",
		Input:        "parent input",
		Status:       model.StatusRunning,
		Metadata:     json.RawMessage(`{"team":"infra"}`),
		ResumeMode:   mode,
		ResumeURL:    "http://example.com/resume",
		CreatedAt:    model.NowMS(),
	}
}

func newResumeChild(id string) *model.Run {
	return &model.Run{
		ID:           id,
		AgentName:    "test-agent",
		AgentVersion: "v1",
		Title:        "child",
		Status:       model.StatusRunning,
		ResumeMode:   model.ResumeResume,
		ResumeURL:    "http://example.com/resume",
		CreatedAt:    model.NowMS(),
	}
}

func TestForkCopiesHistoryBeforeStep(t *testing.T) {
	st := openTestStore(t, "")
	ctx := context.Background()
	parent := newParent(model.ResumeResume)
	mustCreateRun(t, st, parent)
	mustAppend(t, st, parent.ID,
		model.Event{NodeName: "Input", EventType: "start", StepID: 1, Content: "one"},
		model.Event{NodeName: "LLM", EventType: "thought", StepID: 2, Content: "two"},
		model.Event{NodeName: "Tool", EventType: "action", StepID: 3, Content: "three"},
	)
	meta := model.CheckpointMeta{
		Forkable:      true,
		SideEffects:   model.SideEffectsIdempotent,
		AgentVersion:  "v1",
		SchemaVersion: 1,
	}
	if err := st.SaveCheckpoint(ctx, parent.ID, 3, json.RawMessage(`{"next_step":3}`), meta); err != nil {
		t.Fatal(err)
	}

	child := newResumeChild("run_child")
	if _, err := st.ForkRun(ctx, parent.ID, 3, child, false); err != nil {
		t.Fatal(err)
	}

	events, err := st.ListEvents(ctx, child.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("want 2 prefix events (step 1,2), got %d", len(events))
	}
	if events[0].Seq != 1 || events[1].Seq != 2 {
		t.Fatalf("prefix seq should be renumbered from 1, got %d,%d", events[0].Seq, events[1].Seq)
	}

	cp, err := st.GetCheckpoint(ctx, child.ID, 3)
	if err != nil {
		t.Fatal(err)
	}
	if string(cp.State) != `{"next_step":3}` {
		t.Fatalf("checkpoint copied wrong: %s", cp.State)
	}
	if cp.Meta != meta {
		t.Fatalf("checkpoint metadata copied wrong: %+v", cp.Meta)
	}

	gotChild, err := st.GetRun(ctx, child.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotChild.Kind != model.KindFork || gotChild.ParentRunID != parent.ID {
		t.Fatalf("child relation not stored: kind=%q parent=%q", gotChild.Kind, gotChild.ParentRunID)
	}
	if gotChild.ForkFromStep != 3 || gotChild.ForkRequestedStep != 3 || gotChild.CheckpointStep != 3 {
		t.Fatalf("fork point stored wrong: %+v", gotChild)
	}
	if gotChild.AgentVersion != "v1" {
		t.Fatalf("child should inherit agent_version, got %q", gotChild.AgentVersion)
	}
}

func TestForkRejectsMissingCheckpoint(t *testing.T) {
	st := openTestStore(t, "")
	ctx := context.Background()
	parent := newParent(model.ResumeResume)
	mustCreateRun(t, st, parent)
	mustAppend(t, st, parent.ID, model.Event{NodeName: "Input", EventType: "start", StepID: 1, Content: "one"})

	child := newResumeChild("run_child")
	_, err := st.ForkRun(ctx, parent.ID, 1, child, false)
	if !errors.Is(err, ErrCheckpointNotFound) {
		t.Fatalf("want ErrCheckpointNotFound, got %v", err)
	}
	if _, err := st.GetRun(ctx, child.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rejected fork must not create a child, got %v", err)
	}
}

func TestForkHonorsCheckpointMetadata(t *testing.T) {
	st := openTestStore(t, "")
	ctx := context.Background()
	parent := newParent(model.ResumeResume)
	mustCreateRun(t, st, parent)
	mustAppend(t, st, parent.ID,
		model.Event{NodeName: "Input", EventType: "start", StepID: 1, Content: "one"},
		model.Event{NodeName: "LLM", EventType: "thought", StepID: 2, Content: "two"},
		model.Event{NodeName: "Tool", EventType: "action", StepID: 3, Content: "three"},
	)
	if err := st.SaveCheckpoint(ctx, parent.ID, 2, json.RawMessage(`{"at":2}`), model.CheckpointMeta{
		Forkable:    false,
		SideEffects: model.SideEffectsNone,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveCheckpoint(ctx, parent.ID, 3, json.RawMessage(`{"at":3}`), model.CheckpointMeta{
		Forkable:    true,
		SideEffects: model.SideEffectsIrreversible,
	}); err != nil {
		t.Fatal(err)
	}

	// 选择第 3 步时最近 checkpoint 是 2（forkable=false）。
	_, err := st.ForkRun(ctx, parent.ID, 2, newResumeChild("run_not_forkable"), false)
	if !errors.Is(err, ErrCheckpointNotForkable) {
		t.Fatalf("want ErrCheckpointNotForkable, got %v", err)
	}

	// 选择第 4 步会命中第 3 步的 irreversible checkpoint。
	_, err = st.ForkRun(ctx, parent.ID, 3, newResumeChild("run_need_ack"), false)
	if !errors.Is(err, ErrSideEffectsNotAcknowledged) {
		t.Fatalf("want ErrSideEffectsNotAcknowledged, got %v", err)
	}
	child := newResumeChild("run_ack")
	restored, err := st.ForkRun(ctx, parent.ID, 3, child, true)
	if err != nil {
		t.Fatal(err)
	}
	if restored == nil || restored.StepID != 3 || child.ForkFromStep != 3 {
		t.Fatalf("acknowledged irreversible checkpoint should fork from 3: restored=%+v child=%+v", restored, child)
	}
}

func TestForkReplayCopiesPrefixWithoutCheckpoint(t *testing.T) {
	st := openTestStore(t, "")
	ctx := context.Background()
	parent := newParent(model.ResumeReplay)
	mustCreateRun(t, st, parent)
	mustAppend(t, st, parent.ID,
		model.Event{NodeName: "Input", EventType: "start", StepID: 1, Content: "one"},
		model.Event{NodeName: "LLM", EventType: "thought", StepID: 2, Content: "two"},
	)
	child := newResumeChild("run_replay")
	child.ResumeMode = model.ResumeReplay
	restored, err := st.ForkRun(ctx, parent.ID, 2, child, false)
	if err != nil {
		t.Fatal(err)
	}
	if restored != nil {
		t.Fatalf("replay must not restore a checkpoint, got %+v", restored)
	}
	if child.CheckpointStep != 0 || child.ForkFromStep != 2 {
		t.Fatalf("replay fork point wrong: %+v", child)
	}
	events, err := st.ListEvents(ctx, child.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].StepID != 1 {
		t.Fatalf("replay should copy only steps < 2, got %+v", events)
	}
	if _, err := st.GetLatestCheckpoint(ctx, child.ID, 100); !errors.Is(err, ErrNotFound) {
		t.Fatalf("replay child should not have a checkpoint, got %v", err)
	}
}

func TestForkRemapsParentSeq(t *testing.T) {
	st := openTestStore(t, "")
	ctx := context.Background()
	parent := newParent(model.ResumeResume)
	mustCreateRun(t, st, parent)
	parentOne := int64(1)
	parentTwo := int64(2)
	mustAppend(t, st, parent.ID,
		model.Event{NodeName: "A", EventType: "start", StepID: 1, Content: "one"},
		model.Event{NodeName: "B", EventType: "observation", StepID: 1, Content: "two", ParentSeq: &parentOne},
		model.Event{NodeName: "C", EventType: "thought", StepID: 2, Content: "three", ParentSeq: &parentTwo},
	)
	if err := st.SaveCheckpoint(ctx, parent.ID, 3, json.RawMessage(`{}`), model.CheckpointMeta{Forkable: true}); err != nil {
		t.Fatal(err)
	}
	child := newResumeChild("run_child")
	if _, err := st.ForkRun(ctx, parent.ID, 3, child, false); err != nil {
		t.Fatal(err)
	}
	events, err := st.ListEvents(ctx, child.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 {
		t.Fatalf("want 3 prefix events, got %d", len(events))
	}
	if events[0].ParentSeq != nil {
		t.Fatalf("first event should have no parent link, got %v", *events[0].ParentSeq)
	}
	for i := 1; i < len(events); i++ {
		if events[i].ParentSeq == nil || *events[i].ParentSeq != int64(i) {
			t.Fatalf("event %d should point at the previous copied event, got %v", i, events[i].ParentSeq)
		}
	}
}

func TestIdempotentEventsAndStepOrder(t *testing.T) {
	st := openTestStore(t, "")
	ctx := context.Background()
	parent := newParent(model.ResumeNone)
	mustCreateRun(t, st, parent)

	batch := []model.Event{
		{ClientEventID: "c1", NodeName: "Input", EventType: "start", StepID: 1, Content: "first"},
		{ClientEventID: "c2", NodeName: "LLM", EventType: "thought", StepID: 2, Content: "second"},
	}
	first := mustAppend(t, st, parent.ID, batch...)
	if len(first) != 2 || first[0].Seq != 1 || first[1].Seq != 2 {
		t.Fatalf("unexpected first append: %+v", first)
	}

	// 同一批 client_event_id 重试应该返回已有事件，不新增行也不消耗 seq。
	batch[0].Content = "changed-but-ignored"
	second := mustAppend(t, st, parent.ID, batch...)
	if len(second) != 2 || second[0].Seq != 1 || second[0].Content != "first" {
		t.Fatalf("idempotent retry returned wrong events: %+v", second)
	}
	events, err := st.ListEvents(ctx, parent.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("idempotent retry must not append events, got %d", len(events))
	}

	// 新 batch 里 step_id 回退必须整体回滚。
	_, err = st.AppendEvents(ctx, parent.ID, []model.Event{
		{ClientEventID: "c3", NodeName: "X", EventType: "thought", StepID: 1, Content: "out of order"},
	})
	if !errors.Is(err, ErrStepOutOfOrder) {
		t.Fatalf("want ErrStepOutOfOrder, got %v", err)
	}
	events, _ = st.ListEvents(ctx, parent.ID, 0)
	if len(events) != 2 {
		t.Fatalf("rejected batch must not append events, got %d", len(events))
	}

	// 相同 step 允许；step_id=0 自动分配。
	saved := mustAppend(t, st, parent.ID,
		model.Event{ClientEventID: "c4", NodeName: "Tool", EventType: "action", StepID: 2, Content: "same step"},
		model.Event{ClientEventID: "c5", NodeName: "Tool", EventType: "observation", Content: "auto"},
	)
	if saved[0].Seq != 3 || saved[0].StepID != 2 || saved[1].Seq != 4 || saved[1].StepID != 4 {
		t.Fatalf("unexpected seq/step assignment: %+v", saved)
	}
}

func TestEncryptionAtRest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "enc.db")
	st, err := OpenSQLite(path, "passphrase")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	run := newParent(model.ResumeNone)
	run.Input = "TOP_SECRET_INPUT"
	run.Metadata = json.RawMessage(`{"meta":"META_SECRET"}`)
	run.Override = "OVERRIDE_SECRET"
	mustCreateRun(t, st, run)
	mustAppend(t, st, run.ID, model.Event{
		NodeName: "Tool", EventType: "action", StepID: 1,
		Content: "EVENT_SECRET", Payload: json.RawMessage(`{"p":"PAYLOAD_SECRET"}`),
	})
	if err := st.SaveCheckpoint(ctx, run.ID, 1, json.RawMessage(`{"c":"CHECKPOINT_SECRET"}`), model.CheckpointMeta{Forkable: true}); err != nil {
		t.Fatal(err)
	}

	var input, metadata, override string
	if err := st.db.QueryRow(`SELECT input,metadata,override FROM runs WHERE id=?`, run.ID).Scan(&input, &metadata, &override); err != nil {
		t.Fatal(err)
	}
	var content, payload string
	if err := st.db.QueryRow(`SELECT content,payload FROM events WHERE run_id=?`, run.ID).Scan(&content, &payload); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := st.db.QueryRow(`SELECT state FROM checkpoints WHERE run_id=?`, run.ID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string]string{
		"input": input, "metadata": metadata, "override": override,
		"content": content, "payload": payload, "state": state,
	} {
		if !strings.HasPrefix(raw, encryptedPrefix) {
			t.Fatalf("%s should be encrypted at rest, got %q", name, raw)
		}
		for _, secret := range []string{"TOP_SECRET_INPUT", "META_SECRET", "OVERRIDE_SECRET", "EVENT_SECRET", "PAYLOAD_SECRET", "CHECKPOINT_SECRET"} {
			if strings.Contains(raw, secret) {
				t.Fatalf("%s leaks plaintext %q", name, secret)
			}
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	// 没有密钥时不能把密文当明文读出来。
	noKey, err := OpenSQLite(path, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := noKey.GetRun(ctx, run.ID); err == nil || !strings.Contains(err.Error(), "TM_ENCRYPTION_KEY") {
		t.Fatalf("want missing encryption key error, got %v", err)
	}
	_ = noKey.Close()

	// 正确密钥仍能还原所有字段。
	withKey, err := OpenSQLite(path, "passphrase")
	if err != nil {
		t.Fatal(err)
	}
	defer withKey.Close()
	got, err := withKey.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Input != "TOP_SECRET_INPUT" || got.Override != "OVERRIDE_SECRET" || string(got.Metadata) != `{"meta":"META_SECRET"}` {
		t.Fatalf("decrypted run mismatch: %+v", got)
	}
	events, err := withKey.ListEvents(ctx, run.ID, 0)
	if err != nil || len(events) != 1 || events[0].Content != "EVENT_SECRET" || string(events[0].Payload) != `{"p":"PAYLOAD_SECRET"}` {
		t.Fatalf("decrypted events mismatch: %+v err=%v", events, err)
	}
	cp, err := withKey.GetCheckpoint(ctx, run.ID, 1)
	if err != nil || string(cp.State) != `{"c":"CHECKPOINT_SECRET"}` {
		t.Fatalf("decrypted checkpoint mismatch: %+v err=%v", cp, err)
	}
}

func TestIdempotencyKeys(t *testing.T) {
	st := openTestStore(t, "")
	ctx := context.Background()
	first := newParent(model.ResumeNone)
	first.IdempotencyKey = "create-key"
	mustCreateRun(t, st, first)
	second := newParent(model.ResumeNone)
	second.ID = "run_other"
	second.IdempotencyKey = "create-key"
	if err := st.CreateRun(ctx, second); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("want ErrIdempotencyConflict, got %v", err)
	}
	got, err := st.GetRunByIdempotencyKey(ctx, "create-key")
	if err != nil || got.ID != first.ID {
		t.Fatalf("idempotency lookup failed: %+v err=%v", got, err)
	}

	parent := newParent(model.ResumeResume)
	parent.ID = "run_fork_parent"
	mustCreateRun(t, st, parent)
	mustAppend(t, st, parent.ID, model.Event{NodeName: "A", EventType: "start", StepID: 1})
	if err := st.SaveCheckpoint(ctx, parent.ID, 1, json.RawMessage(`{}`), model.CheckpointMeta{Forkable: true}); err != nil {
		t.Fatal(err)
	}
	child := newResumeChild("run_fork_child")
	child.IdempotencyKey = "fork-key"
	if _, err := st.ForkRun(ctx, parent.ID, 1, child, false); err != nil {
		t.Fatal(err)
	}
	dup := newResumeChild("run_fork_child_2")
	dup.IdempotencyKey = "fork-key"
	if _, err := st.ForkRun(ctx, parent.ID, 1, dup, false); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("want ErrIdempotencyConflict for fork, got %v", err)
	}
}

func TestOpenSQLiteMigratesLegacySchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	legacy := []string{
		`CREATE TABLE runs (
			id TEXT PRIMARY KEY, parent_run_id TEXT NOT NULL DEFAULT '', agent_name TEXT NOT NULL,
			title TEXT NOT NULL DEFAULT '', input TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT 'running',
			metadata TEXT NOT NULL DEFAULT '{}', override TEXT NOT NULL DEFAULT '',
			resume_url TEXT NOT NULL DEFAULT '', resume_mode TEXT NOT NULL DEFAULT 'none',
			created_at INTEGER NOT NULL, finished_at INTEGER)`,
		`CREATE TABLE events (
			id INTEGER PRIMARY KEY AUTOINCREMENT, run_id TEXT NOT NULL, seq INTEGER NOT NULL,
			step_id INTEGER NOT NULL, parent_seq INTEGER, node_name TEXT NOT NULL, event_type TEXT NOT NULL,
			content TEXT NOT NULL DEFAULT '', payload TEXT NOT NULL DEFAULT '{}', status TEXT NOT NULL DEFAULT 'ok',
			timestamp INTEGER NOT NULL, UNIQUE (run_id, seq), FOREIGN KEY (run_id) REFERENCES runs(id) ON DELETE CASCADE)`,
		`CREATE TABLE checkpoints (
			run_id TEXT NOT NULL, step_id INTEGER NOT NULL, state TEXT NOT NULL, created_at INTEGER NOT NULL,
			PRIMARY KEY (run_id, step_id), FOREIGN KEY (run_id) REFERENCES runs(id) ON DELETE CASCADE)`,
		`INSERT INTO runs (id,agent_name,title,input,status,metadata,created_at) VALUES ('run_old','old','t','in','completed','{"legacy":true}',1)`,
		`INSERT INTO events (run_id,seq,step_id,node_name,event_type,content,payload,timestamp) VALUES ('run_old',1,1,'A','start','hello','{}',1)`,
		`INSERT INTO checkpoints (run_id,step_id,state,created_at) VALUES ('run_old',1,'{"old":true}',1)`,
	}
	for _, q := range legacy {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("prepare legacy db: %v", err)
		}
	}
	_ = db.Close()

	st, err := OpenSQLite(path, "")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	run, err := st.GetRun(ctx, "run_old")
	if err != nil {
		t.Fatal(err)
	}
	if run.Kind != model.KindRoot || run.AgentVersion != "" || run.CheckpointStep != 0 || run.ForkRequestedStep != 0 {
		t.Fatalf("legacy run got wrong defaults: %+v", run)
	}
	if run.Status != model.StatusCompleted || run.Input != "in" || string(run.Metadata) != `{"legacy":true}` {
		t.Fatalf("legacy run data changed: %+v", run)
	}
	events, err := st.ListEvents(ctx, run.ID, 0)
	if err != nil || len(events) != 1 || events[0].ClientEventID != "" {
		t.Fatalf("legacy events mismatch: %+v err=%v", events, err)
	}
	cp, err := st.GetCheckpoint(ctx, run.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !cp.Meta.Forkable || cp.Meta.SideEffects != model.SideEffectsNone || cp.Meta.SchemaVersion != 1 {
		t.Fatalf("legacy checkpoint got wrong meta defaults: %+v", cp.Meta)
	}
}
