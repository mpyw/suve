package staging

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/samber/lo"

	"github.com/mpyw/suve/internal/maputil"
	"github.com/mpyw/suve/internal/parallel"
	"github.com/mpyw/suve/internal/provider"
	"github.com/mpyw/suve/internal/staging"
	"github.com/mpyw/suve/internal/staging/store"
)

// ApplyInput holds input for the apply use case.
type ApplyInput struct {
	Name            string // Optional: apply only this item
	IgnoreConflicts bool   // Skip conflict detection
}

// ApplyResultStatus represents the status of an apply operation.
type ApplyResultStatus int

// ApplyResultStatus constants representing the outcome of applying a staged entry.
const (
	ApplyResultCreated ApplyResultStatus = iota
	ApplyResultUpdated
	ApplyResultDeleted
	ApplyResultFailed
)

// ApplyEntryResult represents the result of applying a single entry.
type ApplyEntryResult struct {
	Name string
	// Namespace is the App Configuration namespace the entry was applied under
	// (empty for the null/default namespace and every other provider).
	Namespace string
	Status    ApplyResultStatus
	Error     error
	// UnstageError is set when the cloud apply succeeded but clearing the entry
	// from the staging store afterwards failed. The entry is still staged, so a
	// later apply would re-run it; callers must surface this rather than ignore it.
	UnstageError error
}

// ApplyTagResult represents the result of applying tag changes.
type ApplyTagResult struct {
	Name string
	// Namespace is the App Configuration namespace the tags were applied under
	// (empty for the null/default namespace and every other provider).
	Namespace string
	AddTags   map[string]string   // Tags that were added/updated
	RemoveTag maputil.Set[string] // Tag keys that were removed
	Error     error
	// UnstageError is set when the cloud tag apply succeeded but clearing the
	// staged tag afterwards failed (see ApplyEntryResult.UnstageError).
	UnstageError error
}

// ApplyConflict is a staged item that somebody else changed since it was staged.
type ApplyConflict struct {
	// Key carries the namespace too, so callers can render the namespace badge.
	Key staging.EntryKey
	// Created is true for a staged create of a resource that exists by now.
	Created bool
}

// applyCreatedHint is the way out of a staged create of a resource that exists.
// An edit keeps the staged create, and ignoring conflicts cannot create it twice.
const applyCreatedHint = "it was created after staging. Ignoring conflicts does not help: " +
	"unstage it (in the CLI, reset NAME of its service), then edit it, and stage its tags again"

// Hint tells how to go on when applying again with conflicts ignored does not
// help. It is empty when it does.
func (c ApplyConflict) Hint() string {
	if c.Created {
		return applyCreatedHint
	}

	return ""
}

// ApplyOutput holds the result of the apply use case.
type ApplyOutput struct {
	ServiceName string
	ItemName    string
	// Entry results
	EntryResults   []ApplyEntryResult
	EntrySucceeded int
	EntryFailed    int
	// Tag results
	TagResults   []ApplyTagResult
	TagSucceeded int
	TagFailed    int
	// Conflicts lists every conflict in (name, namespace) order. A non-empty list
	// means nothing was applied.
	Conflicts []ApplyConflict
}

// ApplyUseCase executes apply operations.
type ApplyUseCase struct {
	Strategy staging.ApplyStrategy
	Store    store.ReadWriteOperator
	// StrategyFor, when set, resolves the ApplyStrategy for a given namespace so
	// each staged entry is applied through a provider store scoped to its own
	// namespace (Azure App Configuration, whose settings share one staging store
	// across namespaces). When nil, Strategy applies every entry — the case for
	// namespace-agnostic providers (AWS, Google Cloud, Key Vault).
	StrategyFor func(namespace string) (staging.ApplyStrategy, error)
}

// Execute runs the apply use case.
func (u *ApplyUseCase) Execute(ctx context.Context, input ApplyInput) (*ApplyOutput, error) {
	service := u.Strategy.Service()
	serviceName := u.Strategy.ServiceName()
	itemName := u.Strategy.ItemName()

	output := &ApplyOutput{
		ServiceName: serviceName,
		ItemName:    itemName,
	}

	entries, tags, err := u.staged(ctx, input.Name)
	if err != nil {
		return nil, err
	}

	if input.Name != "" && len(entries) == 0 && len(tags) == 0 {
		return nil, fmt.Errorf("%s %s is not staged", itemName, input.Name)
	}

	if len(entries) == 0 && len(tags) == 0 {
		return output, nil
	}

	// Check for conflicts (see conflicts).
	if !input.IgnoreConflicts {
		conflicts, err := u.conflicts(ctx, entries, tags)
		if err != nil {
			return nil, applyConflictCheckError(err)
		}

		if len(conflicts) > 0 {
			output.Conflicts = conflicts

			return output, fmt.Errorf("apply rejected: %d conflict(s) detected", len(conflicts))
		}
	}

	// Apply entries
	if len(entries) > 0 {
		u.applyEntries(ctx, service, entries, output)
	}

	// Apply tags
	u.applyTagsAndRebase(ctx, service, entries, tags, output)

	// Calculate total failures
	totalFailed := output.EntryFailed + output.TagFailed
	if totalFailed > 0 {
		return output, fmt.Errorf("applied %d entries, %d tags; failed %d entries, %d tags",
			output.EntrySucceeded, output.TagSucceeded, output.EntryFailed, output.TagFailed)
	}

	return output, nil
}

// staged lists this service's staged entries and tags. When name is set, both
// are narrowed to that name: items are keyed by EntryKey (name, namespace), so
// for App Configuration this keeps the named setting under every namespace it
// is staged under.
func (u *ApplyUseCase) staged(
	ctx context.Context, name string,
) (map[staging.EntryKey]staging.Entry, map[staging.EntryKey]staging.TagEntry, error) {
	service := u.Strategy.Service()

	stagedEntries, err := u.Store.ListEntries(ctx, service)
	if err != nil {
		return nil, nil, err
	}

	stagedTags, err := u.Store.ListTags(ctx, service)
	if err != nil {
		return nil, nil, err
	}

	entries := stagedEntries[service]
	tags := stagedTags[service]

	if name == "" {
		return entries, tags, nil
	}

	return lo.PickBy(entries, func(key staging.EntryKey, _ staging.Entry) bool { return key.Name == name }),
		lo.PickBy(tags, func(key staging.EntryKey, _ staging.TagEntry) bool { return key.Name == name }),
		nil
}

// conflicts returns the items whose remote changed after staging, sorted by
// (name, namespace). Both value entries and tag changes carry a BaseModifiedAt;
// a remote modified after that base time is a conflict for either kind. The
// merged check fetches each remote once — even when a key has both a value and
// a tag change — and reports that key once. The full EntryKey is kept so
// callers can render the namespace badge. A probe that fails for a reason
// other than not-found returns an error: the key cannot be proven
// conflict-free, so nothing may be applied.
func (u *ApplyUseCase) conflicts(
	ctx context.Context, entries map[staging.EntryKey]staging.Entry, tags map[staging.EntryKey]staging.TagEntry,
) ([]ApplyConflict, error) {
	conflicts, err := staging.CheckEntryAndTagConflicts(ctx, u.strategyForNamespace, entries, tags)
	if err != nil {
		return nil, err
	}

	return lo.Map(staging.SortedEntryKeys(conflicts), func(key staging.EntryKey, _ int) ApplyConflict {
		return ApplyConflict{Key: key, Created: entries[key].Operation == staging.OperationCreate}
	}), nil
}

// strategyForNamespace returns the apply strategy scoped to the given namespace,
// falling back to the single Strategy when no resolver is configured.
func (u *ApplyUseCase) strategyForNamespace(namespace string) (staging.ApplyStrategy, error) {
	if u.StrategyFor == nil {
		return u.Strategy, nil
	}

	return u.StrategyFor(namespace)
}

// readable reports whether the resource can be edited. A secret without any
// version exists, but an edit does not find it.
func (u *ApplyUseCase) readable(ctx context.Context, key staging.EntryKey) bool {
	strategy, err := u.strategyForNamespace(key.Namespace)
	if err != nil {
		return false
	}

	_, err = strategy.FetchLastModified(ctx, key.Name)

	return err == nil
}

// applyConflictCheckError wraps a failed conflict check into the apply rejection
// returned with a nil output, so every caller surfaces it as a hard error. The
// use case has written nothing when it returns this error.
func applyConflictCheckError(err error) error {
	return fmt.Errorf("apply rejected: conflict check failed (ignore conflicts to skip it): %w", err)
}

func (u *ApplyUseCase) applyEntries(ctx context.Context, service staging.Service, entries map[staging.EntryKey]staging.Entry, output *ApplyOutput) {
	// Execute apply operations in parallel. Entries are keyed by EntryKey; each is
	// applied through the strategy scoped to its own namespace (App Configuration)
	// or the single strategy (other providers).
	results := parallel.ExecuteMap(ctx, entries, func(ctx context.Context, key staging.EntryKey, entry staging.Entry) (staging.Operation, error) {
		strategy, err := u.strategyForNamespace(key.Namespace)
		if err != nil {
			return entry.Operation, err
		}

		return entry.Operation, strategy.Apply(ctx, key.Name, entry)
	})

	// Collect results
	for key, entry := range entries {
		result := results[key]
		resultEntry := ApplyEntryResult{
			Name:      key.Name,
			Namespace: key.Namespace,
		}

		if result.Err != nil {
			resultEntry.Status = ApplyResultFailed
			resultEntry.Error = result.Err
			output.EntryFailed++

			if entry.Operation == staging.OperationCreate && errors.Is(result.Err, provider.ErrAlreadyExists) && u.readable(ctx, key) {
				resultEntry.Error = fmt.Errorf("%w (%s)", result.Err, applyCreatedHint)
			}
		} else {
			switch result.Value {
			case staging.OperationCreate:
				resultEntry.Status = ApplyResultCreated
			case staging.OperationUpdate:
				resultEntry.Status = ApplyResultUpdated
			case staging.OperationDelete:
				resultEntry.Status = ApplyResultDeleted
			}
			// Unstage successful operations. A failure here leaves the entry
			// staged after a successful cloud apply, so record it rather than
			// discarding it — a silent leftover would be re-applied next time.
			if err := u.Store.UnstageEntry(ctx, service, key); err != nil {
				resultEntry.UnstageError = err
			}

			output.EntrySucceeded++
		}

		output.EntryResults = append(output.EntryResults, resultEntry)
	}

	// Results are collected in map iteration order, which is nondeterministic;
	// sort by (Name, Namespace), the order of staging.SortedEntryKeys, so every
	// consumer (the CLI presenters and the GUI) renders the same stable order.
	slices.SortFunc(output.EntryResults, func(a, b ApplyEntryResult) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Namespace, b.Namespace))
	})
}

// applyTags applies the tag changes, except those of failedEntries (see
// applyTagsAndRebase), which it reports as failed.
func (u *ApplyUseCase) applyTags(
	ctx context.Context,
	service staging.Service,
	tags map[staging.EntryKey]staging.TagEntry,
	failedEntries maputil.Set[staging.EntryKey],
	output *ApplyOutput,
) {
	// Execute tag apply operations in parallel, each through the strategy scoped
	// to the tagged item's own namespace.
	results := parallel.ExecuteMap(ctx, tags, func(ctx context.Context, key staging.EntryKey, tagEntry staging.TagEntry) (struct{}, error) {
		if failedEntries.Contains(key) {
			return struct{}{}, errApplyTagsHeld
		}

		strategy, err := u.strategyForNamespace(key.Namespace)
		if err != nil {
			return struct{}{}, err
		}

		return struct{}{}, strategy.ApplyTags(ctx, key.Name, tagEntry)
	})

	// Collect results
	for key, tagEntry := range tags {
		result := results[key]
		resultTag := ApplyTagResult{
			Name:      key.Name,
			Namespace: key.Namespace,
			AddTags:   tagEntry.Add,
			RemoveTag: tagEntry.Remove,
		}

		if result.Err != nil {
			resultTag.Error = result.Err
			output.TagFailed++
		} else {
			// Unstage successful operations (see applyEntries: record rather
			// than discard a post-apply unstage failure).
			if err := u.Store.UnstageTag(ctx, service, key); err != nil {
				resultTag.UnstageError = err
			}

			output.TagSucceeded++
		}

		output.TagResults = append(output.TagResults, resultTag)
	}

	// Sort by (Name, Namespace) for a stable order across consumers (see
	// applyEntries).
	slices.SortFunc(output.TagResults, func(a, b ApplyTagResult) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Namespace, b.Namespace))
	})
}
