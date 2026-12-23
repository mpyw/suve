package transition

import (
	"context"
	"errors"
	"time"

	"github.com/samber/lo"

	"github.com/mpyw/suve/internal/domain"
	"github.com/mpyw/suve/internal/staging"
	"github.com/mpyw/suve/internal/staging/store"
)

// Executor executes state transitions and persists results to the store.
type Executor struct {
	Store store.ReadWriteOperator
}

// NewExecutor creates a new Executor.
func NewExecutor(store store.ReadWriteOperator) *Executor {
	return &Executor{Store: store}
}

// EntryExecutorOptions holds optional metadata for entry execution.
type EntryExecutorOptions struct {
	BaseModifiedAt *time.Time       // Base modification time for conflict detection
	Description    *string          // Optional description for the staged entry
	ValueType      domain.ValueType // Provider-neutral value type (e.g. an AWS Parameter Store type); empty means unset
}

// ExecuteEntry executes an entry action and persists the result.
func (e *Executor) ExecuteEntry(
	ctx context.Context,
	service staging.Service,
	key staging.EntryKey,
	state EntryState,
	action EntryAction,
	opts *EntryExecutorOptions,
) (EntryTransitionResult, error) {
	result := ReduceEntry(state, action)
	if result.Error != nil {
		return result, result.Error
	}

	// Persist the new state
	if err := e.persistEntryState(ctx, service, key, state, result, opts); err != nil {
		return result, err
	}

	return result, nil
}

// ExecuteTag executes a tag action and persists the result.
func (e *Executor) ExecuteTag(
	ctx context.Context,
	service staging.Service,
	key staging.EntryKey,
	entryState EntryState,
	stagedTags StagedTags,
	action TagAction,
	baseModifiedAt *time.Time,
) (TagTransitionResult, error) {
	result := reduceTagAction(entryState, stagedTags, action)
	if result.Error != nil {
		return result, result.Error
	}

	// Persist the new staged tags
	if err := e.persistTagState(ctx, service, key, result.NewStagedTags, baseModifiedAt); err != nil {
		return result, err
	}

	return result, nil
}

// persistEntryState saves the entry state to the store. Dropping the staged tag
// changes with it is one write: a delete never stays staged beside tag changes.
func (e *Executor) persistEntryState(
	ctx context.Context,
	service staging.Service,
	key staging.EntryKey,
	oldState EntryState,
	result EntryTransitionResult,
	opts *EntryExecutorOptions,
) error {
	entry := executorEntry(result.NewState.StagedState, lo.FromPtr(opts))

	switch {
	case result.DiscardTags:
		return e.Store.ReplaceItem(ctx, service, key, entry)
	case entry != nil:
		return e.Store.StageEntry(ctx, service, key, *entry)
	}

	if _, notStaged := oldState.StagedState.(EntryStagedStateNotStaged); notStaged {
		return nil
	}

	return e.Store.UnstageEntry(ctx, service, key)
}

// executorEntry builds the entry to store for state, nil when nothing is staged.
func executorEntry(state EntryStagedState, opts EntryExecutorOptions) *staging.Entry {
	switch s := state.(type) {
	case EntryStagedStateCreate:
		return &staging.Entry{
			Operation:   staging.OperationCreate,
			Value:       new(s.DraftValue),
			StagedAt:    time.Now(),
			ValueType:   opts.ValueType,
			Description: opts.Description,
		}
	case EntryStagedStateUpdate:
		return &staging.Entry{
			Operation:      staging.OperationUpdate,
			Value:          new(s.DraftValue),
			StagedAt:       time.Now(),
			BaseModifiedAt: opts.BaseModifiedAt,
			ValueType:      opts.ValueType,
			Description:    opts.Description,
		}
	case EntryStagedStateDelete:
		return &staging.Entry{
			Operation:      staging.OperationDelete,
			StagedAt:       time.Now(),
			BaseModifiedAt: opts.BaseModifiedAt,
		}
	default:
		return nil
	}
}

// persistTagState saves the tag state to the store.
func (e *Executor) persistTagState(
	ctx context.Context,
	service staging.Service,
	key staging.EntryKey,
	stagedTags StagedTags,
	baseModifiedAt *time.Time,
) error {
	// If no tags to stage, unstage
	if stagedTags.IsEmpty() {
		err := e.Store.UnstageTag(ctx, service, key)
		if errors.Is(err, staging.ErrNotStaged) {
			return nil // Already not staged, that's fine
		}

		return err
	}

	// Stage the tags
	return e.Store.StageTag(ctx, service, key, staging.TagEntry{
		Add:            stagedTags.ToSet,
		Remove:         stagedTags.ToUnset,
		StagedAt:       time.Now(),
		BaseModifiedAt: baseModifiedAt,
	})
}
