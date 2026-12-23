package staging

import (
	"context"
	"errors"
	"time"
	"unicode/utf8"

	"github.com/samber/lo"

	"github.com/mpyw/suve/internal/domain"
	"github.com/mpyw/suve/internal/staging"
	"github.com/mpyw/suve/internal/staging/store"
	"github.com/mpyw/suve/internal/staging/transition"
)

// EditInput holds input for the edit use case. Key identifies the item by name
// and (Azure App Configuration) namespace; the namespace is empty for the
// null/default namespace and every other provider.
type EditInput struct {
	Key         staging.EntryKey
	Value       string
	Description string
	// ValueType is the provider-neutral value type for the staged update. It is
	// only meaningful on the AWS SSM Parameter Store axis (String / SecureString /
	// StringList); other providers leave it empty. An empty value preserves the
	// existing (staged or cloud) type, so callers that do not set it keep the
	// prior type-preserving behavior.
	ValueType domain.ValueType
	// BaseModifiedAt is the modified time of the remote value the user was shown
	// before editing, so that a write made in between is a conflict. Nil when
	// nothing was shown: the base is then the remote at the time of this call.
	BaseModifiedAt *time.Time
}

// EditOutput holds the result of the edit use case.
type EditOutput struct {
	Name     string
	Skipped  bool // True if the edit was skipped because it changes nothing in the remote
	Unstaged bool // True if the entry was auto-unstaged
}

// EditUseCase executes edit operations.
type EditUseCase struct {
	Strategy staging.EditStrategy
	Store    store.ReadWriteOperator
}

// Execute runs the edit use case.
func (u *EditUseCase) Execute(ctx context.Context, input EditInput) (*EditOutput, error) {
	service := u.Strategy.Service()

	// Reject non-UTF-8 values at ingestion (argv, $EDITOR, provider prefill)
	if !utf8.ValidString(input.Value) {
		return nil, ErrValueNotUTF8
	}

	// Parse and validate name up front (like add/tag); rejects version
	// specifiers so they surface a clear error instead of a misleading
	// "resource not found".
	name, err := u.Strategy.ParseName(input.Key.Name)
	if err != nil {
		return nil, err
	}

	// Check staged state first to avoid unnecessary remote fetch
	var stagedEntry *staging.Entry

	key := staging.EntryKey{Name: name, Namespace: input.Key.Namespace}

	entry, err := u.Store.GetEntry(ctx, service, key)
	if err != nil && !errors.Is(err, staging.ErrNotStaged) {
		return nil, err
	}

	stagedEntry = entry

	// Determine if we need to fetch from the remote store
	var currentValue *string

	var currentMetadata staging.Metadata

	var remoteBaseModifiedAt *time.Time

	if stagedEntry != nil && stagedEntry.Operation == staging.OperationCreate {
		// Staged as Create → resource does not exist remotely, skip fetch
		currentValue = nil
		remoteBaseModifiedAt = nil
	} else {
		// Not staged or staged as Update/Delete → fetch from the remote store
		var err error

		currentValue, currentMetadata, remoteBaseModifiedAt, err = u.fetchCurrentState(ctx, key.Name)
		if err != nil {
			return nil, err
		}
	}

	// Build entry state from already-fetched data (avoid redundant GetEntry call)
	entryState, existingBaseModifiedAt := u.buildEntryState(stagedEntry, currentValue)

	// What the user was shown counts, also when this second read reports no time.
	if input.BaseModifiedAt != nil {
		remoteBaseModifiedAt = input.BaseModifiedAt
	}

	// Use existing BaseModifiedAt if available, otherwise use the remote one
	baseModifiedAt := existingBaseModifiedAt
	if baseModifiedAt == nil {
		baseModifiedAt = remoteBaseModifiedAt
	}

	// Resolve the staged value type. When the caller specifies none, preserve a
	// previously staged type so a follow-up edit never silently downgrades it;
	// aws_param then falls back to the existing cloud type when this stays empty.
	valueType := input.ValueType
	if valueType == "" && stagedEntry != nil {
		valueType = stagedEntry.ValueType
	}

	// Likewise keep a previously staged description when the caller gives none
	// (an edit without --description, or a form where it was not touched), so a pending
	// description change is never silently dropped.
	description := lo.EmptyableToPtr(input.Description)
	if description == nil && stagedEntry != nil {
		description = stagedEntry.Description
	}

	// Build options with metadata
	opts := &transition.EntryExecutorOptions{
		BaseModifiedAt: baseModifiedAt,
		ValueType:      valueType,
		Description:    description,
	}

	// Execute the transition
	executor := transition.NewExecutor(u.Store)
	_, wasNotStaged := entryState.StagedState.(transition.EntryStagedStateNotStaged)

	action := transition.EntryActionEdit{
		Value:           input.Value,
		MetadataChanged: len(staging.Entry{ValueType: valueType, Description: description}.MetadataChanges(currentMetadata)) > 0,
	}

	result, err := executor.ExecuteEntry(ctx, service, key, entryState, action, opts)
	if err != nil {
		return nil, err
	}

	// Check if skipped or unstaged
	output := &EditOutput{Name: key.Name}
	_, isNotStaged := result.NewState.StagedState.(transition.EntryStagedStateNotStaged)

	if wasNotStaged && isNotStaged {
		output.Skipped = true
	} else if !wasNotStaged && isNotStaged {
		output.Unstaged = true
	}

	return output, nil
}

// buildEntryState constructs EntryState from already-fetched staged entry and remote value.
func (u *EditUseCase) buildEntryState(stagedEntry *staging.Entry, currentRemoteValue *string) (transition.EntryState, *time.Time) {
	state := transition.EntryState{
		CurrentValue: currentRemoteValue,
		StagedState:  transition.EntryStagedStateNotStaged{},
	}

	var baseModifiedAt *time.Time

	if stagedEntry != nil {
		baseModifiedAt = stagedEntry.BaseModifiedAt

		switch stagedEntry.Operation {
		case staging.OperationCreate:
			state.StagedState = transition.EntryStagedStateCreate{
				DraftValue: lo.FromPtr(stagedEntry.Value),
			}
		case staging.OperationUpdate:
			state.StagedState = transition.EntryStagedStateUpdate{
				DraftValue: lo.FromPtr(stagedEntry.Value),
			}
		case staging.OperationDelete:
			state.StagedState = transition.EntryStagedStateDelete{}
		}
	}

	return state, baseModifiedAt
}

// fetchCurrentState fetches the current remote value, metadata and last modified time.
func (u *EditUseCase) fetchCurrentState(ctx context.Context, name string) (*string, staging.Metadata, *time.Time, error) {
	result, err := u.Strategy.FetchCurrentValue(ctx, name)
	if err != nil {
		return nil, staging.Metadata{}, nil, err
	}

	// Always use the value pointer - empty string is a valid remote value
	currentValue := &result.Value

	var baseModifiedAt *time.Time
	if !result.LastModified.IsZero() {
		baseModifiedAt = &result.LastModified
	}

	return currentValue, result.Metadata, baseModifiedAt, nil
}
