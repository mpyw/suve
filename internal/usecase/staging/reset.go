package staging

import (
	"context"
	"errors"

	"github.com/mpyw/suve/internal/domain"
	"github.com/mpyw/suve/internal/staging"
	"github.com/mpyw/suve/internal/staging/store"
	"github.com/mpyw/suve/internal/staging/transition"
)

// ResetInput holds input for the reset use case.
type ResetInput struct {
	Spec string // Name with optional version spec
	All  bool   // Reset all staged items for this service
	// Namespace is the Azure App Configuration namespace of the entry to reset;
	// empty is the null/default namespace and the only value for every other
	// provider. Ignored when All is set (UnstageAll clears every namespace).
	Namespace string
}

// ResetResultType represents the type of reset result.
type ResetResultType int

// ResetResultType constants representing the outcome of a reset operation.
const (
	ResetResultUnstaged ResetResultType = iota
	ResetResultUnstagedAll
	ResetResultRestored
	ResetResultNotStaged
	ResetResultNothingStaged
	ResetResultSkipped     // Restore was skipped because value matches the current remote value
	ResetResultUnstagedTag // Only staged tag changes were unstaged (entry itself not staged)
)

// ResetOutput holds the result of the reset use case.
type ResetOutput struct {
	Type         ResetResultType
	Name         string
	VersionLabel string
	Count        int // Number of items unstaged (for UnstagedAll)
	ServiceName  string
	ItemName     string
}

// ResetUseCase executes reset operations.
type ResetUseCase struct {
	Parser  staging.Parser
	Fetcher staging.ResetStrategy
	Store   store.ReadWriteOperator
}

// Execute runs the reset use case.
func (u *ResetUseCase) Execute(ctx context.Context, input ResetInput) (*ResetOutput, error) {
	serviceName := u.Parser.ServiceName()
	itemName := u.Parser.ItemName()

	if input.All {
		return u.unstageAll(ctx, serviceName, itemName)
	}

	name, hasVersion, err := u.Parser.ParseSpec(input.Spec)
	if err != nil {
		return nil, err
	}

	if hasVersion {
		return u.restore(ctx, input.Spec, name, input.Namespace)
	}

	return u.unstage(ctx, name, input.Namespace, serviceName, itemName)
}

func (u *ResetUseCase) unstageAll(ctx context.Context, serviceName, itemName string) (*ResetOutput, error) {
	service := u.Parser.Service()

	staged, err := u.Store.ListEntries(ctx, service)
	if err != nil {
		return nil, err
	}

	stagedTags, err := u.Store.ListTags(ctx, service)
	if err != nil {
		return nil, err
	}

	serviceStaged := staged[service]
	serviceStagedTags := stagedTags[service]
	totalCount := len(serviceStaged) + len(serviceStagedTags)

	if err := u.Store.UnstageAll(ctx, service); err != nil {
		return nil, err
	}

	if totalCount == 0 {
		return &ResetOutput{
			Type:        ResetResultNothingStaged,
			ServiceName: serviceName,
		}, nil
	}

	return &ResetOutput{
		Type:        ResetResultUnstagedAll,
		Count:       totalCount,
		ServiceName: serviceName,
		ItemName:    itemName,
	}, nil
}

func (u *ResetUseCase) unstage(ctx context.Context, name, namespace, _, _ string) (*ResetOutput, error) {
	service := u.Parser.Service()
	key := staging.EntryKey{Name: name, Namespace: namespace}

	// Load current state (nil CurrentValue since we don't care about remote state for reset)
	entryState, err := transition.LoadEntryState(ctx, u.Store, service, key, nil)
	if err != nil {
		return nil, err
	}

	// Check if already not staged
	if _, isNotStaged := entryState.StagedState.(transition.EntryStagedStateNotStaged); isNotStaged {
		// The entry value is not staged, but a tag-only change may still be
		// staged. Named reset must cancel it too; otherwise the CLI misreports
		// "not staged" while the TagEntry survives and is applied on the next
		// apply.
		tagEntry, err := u.Store.GetTag(ctx, service, key)
		if err != nil && !errors.Is(err, staging.ErrNotStaged) {
			return nil, err
		}

		if tagEntry == nil {
			return &ResetOutput{
				Type: ResetResultNotStaged,
				Name: name,
			}, nil
		}

		if err := u.Store.UnstageTag(ctx, service, key); err != nil {
			return nil, err
		}

		return &ResetOutput{
			Type: ResetResultUnstagedTag,
			Name: name,
		}, nil
	}

	// Execute the reset transition
	executor := transition.NewExecutor(u.Store)
	if _, err := executor.ExecuteEntry(ctx, service, key, entryState, transition.EntryActionReset{}, nil); err != nil {
		return nil, err
	}

	return &ResetOutput{
		Type: ResetResultUnstaged,
		Name: name,
	}, nil
}

func (u *ResetUseCase) restore(ctx context.Context, spec, name, namespace string) (*ResetOutput, error) {
	service := u.Parser.Service()
	key := staging.EntryKey{Name: name, Namespace: namespace}

	if u.Fetcher == nil {
		return nil, errors.New("reset strategy required for restore operation")
	}

	value, versionLabel, err := u.Fetcher.FetchVersion(ctx, spec)
	if err != nil {
		return nil, err
	}

	// Fetch the current remote value for auto-skip detection
	fetchResult, err := u.Fetcher.FetchCurrentValue(ctx, name)
	if err != nil {
		return nil, err
	}
	// Always use the value pointer - empty string is a valid remote value
	currentValue := &fetchResult.Value

	// Load current state with the remote value for auto-skip, keeping any existing
	// staged base so conflict detection is preserved across the restore.
	entryState, existingBaseModifiedAt, err := transition.LoadEntryStateWithMetadata(ctx, u.Store, service, key, currentValue)
	if err != nil {
		return nil, err
	}

	// Check if value matches the current remote value (would be auto-skipped)
	_, wasNotStaged := entryState.StagedState.(transition.EntryStagedStateNotStaged)

	// Anchor the conflict base: reuse an existing staged base when present,
	// otherwise fall back to the current remote last-modified time (zero-time → nil),
	// mirroring the edit use case.
	baseModifiedAt := existingBaseModifiedAt
	if baseModifiedAt == nil && !fetchResult.LastModified.IsZero() {
		lastModified := fetchResult.LastModified
		baseModifiedAt = &lastModified
	}

	// Keep a staged secret type, so that restoring a value never downgrades a staged
	// SecureString. Any other staged type is dropped: the restored value may be an
	// old secret, and apply then keeps the type the resource has. A staged
	// description is dropped on purpose (#990).
	var valueType domain.ValueType

	staged, err := u.Store.GetEntry(ctx, service, key)
	if err != nil && !errors.Is(err, staging.ErrNotStaged) {
		return nil, err
	}

	if staged != nil && staged.ValueType == domain.ValueTypeSecret {
		valueType = staged.ValueType
	}

	opts := &transition.EntryExecutorOptions{
		BaseModifiedAt: baseModifiedAt,
		ValueType:      valueType,
	}

	// Execute the edit transition with the restored value
	executor := transition.NewExecutor(u.Store)

	result, err := executor.ExecuteEntry(ctx, service, key, entryState, transition.EntryActionEdit{Value: value}, opts)
	if err != nil {
		return nil, err
	}

	// Check if auto-skipped (was NotStaged and still NotStaged)
	_, isNotStaged := result.NewState.StagedState.(transition.EntryStagedStateNotStaged)
	if wasNotStaged && isNotStaged {
		return &ResetOutput{
			Type:         ResetResultSkipped,
			Name:         name,
			VersionLabel: versionLabel,
		}, nil
	}

	return &ResetOutput{
		Type:         ResetResultRestored,
		Name:         name,
		VersionLabel: versionLabel,
	}, nil
}
