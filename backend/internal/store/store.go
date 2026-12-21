package store

import (
	"context"
	"encoding/json"

	"backend/internal/model"
)

type Store interface {
	CreateRun(ctx context.Context, run *model.Run) error
	GetRun(ctx context.Context, id string) (*model.Run, error)
	GetRunByIdempotencyKey(ctx context.Context, key string) (*model.Run, error)
	ListRuns(ctx context.Context, limit int) ([]*model.Run, error)
	SetRunStatus(ctx context.Context, id, status string, finishedAt *int64) error
	TransitionRunStatus(ctx context.Context, id, from, to string, finishedAt *int64) (bool, error)

	AppendEvents(ctx context.Context, runID string, events []model.Event) ([]model.Event, error)
	ListEvents(ctx context.Context, runID string, afterSeq int64) ([]model.Event, error)
	HasStep(ctx context.Context, runID string, stepID int) (bool, error)

	SaveCheckpoint(ctx context.Context, runID string, stepID int, state json.RawMessage, meta model.CheckpointMeta) error
	GetCheckpoint(ctx context.Context, runID string, stepID int) (*model.Checkpoint, error)
	GetLatestCheckpoint(ctx context.Context, runID string, maxStep int) (*model.Checkpoint, error)

	ForkRun(ctx context.Context, parentID string, fromStep int, child *model.Run, allowSideEffects bool) (*model.Checkpoint, error)

	Close() error
}
