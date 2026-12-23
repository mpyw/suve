package staging

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/mpyw/suve/internal/parallel"
)

// conflictLastModifiedResults maps each probed EntryKey to its fetched last-modified
// time (or the fetch error).
type conflictLastModifiedResults = map[EntryKey]*parallel.Result[time.Time]

// CheckEntryAndTagConflicts checks staged value changes and staged tag changes
// for conflicts and returns the merged set of conflicting EntryKeys.
//
//   - Create: conflicts if the resource now exists (someone else created it).
//   - Update/Delete with BaseModifiedAt: conflicts if the remote's modified time
//     is no longer the base time.
//   - Tag change with BaseModifiedAt: conflicts on the same condition. A tag change
//     without a base time cannot be checked, and a remote that no longer exists is
//     skipped (the tag apply fails on its own).
//
// The check fails closed: when a probe fails for any reason other than
// ResourceNotFoundError (throttling, a network error, a read-denied policy),
// the key cannot be proven conflict-free, so a non-nil error naming every such
// key is returned and the caller must not apply. Many write paths do not
// re-read before writing (a Delete never does), so skipping the key would let
// the apply overwrite or delete a newer remote version unchecked.
//
// Each key is probed through the strategy resolved for its own namespace, so
// two same-named entries in different App Configuration namespaces never
// collapse onto one namespace's remote state; namespace-agnostic providers
// resolve the single strategy under the empty namespace. Each remote's
// last-modified time is fetched at most once, even when a key carries both a
// value change and a tag change.
func CheckEntryAndTagConflicts(
	ctx context.Context,
	resolve ApplyStrategyResolver,
	entries map[EntryKey]Entry,
	tags map[EntryKey]TagEntry,
) (map[EntryKey]struct{}, error) {
	conflicts := make(map[EntryKey]struct{})

	toCheckCreate, toCheckModified := classifyConflictEntries(entries)
	toCheckTags := conflictTagsWithBase(tags)

	if len(toCheckCreate) == 0 && len(toCheckModified) == 0 && len(toCheckTags) == 0 {
		return conflicts, nil
	}

	// Merge the key sets so each remote is fetched exactly once, then share the
	// results across the create, modified and tag comparisons below.
	keys := make(map[EntryKey]struct{}, len(toCheckCreate)+len(toCheckModified)+len(toCheckTags))
	addConflictKeys(keys, toCheckCreate)
	addConflictKeys(keys, toCheckModified)
	addConflictKeys(keys, toCheckTags)

	results := fetchConflictLastModified(ctx, resolve, keys)

	if err := conflictProbeErrors(results); err != nil {
		return nil, err
	}

	// Create: conflict if the resource now exists (someone else created it). Its
	// modified time does not matter: App Configuration staging reports none.
	for key := range toCheckCreate {
		result := results[key]
		if result.Err == nil {
			conflicts[key] = struct{}{}
		}
	}

	// Update/Delete and tag changes: conflict if the remote's modified time
	// is no longer the staged base time.
	markConflictsMovedFromBase(toCheckModified, func(e Entry) time.Time { return *e.BaseModifiedAt }, results, conflicts)
	markConflictsMovedFromBase(toCheckTags, func(t TagEntry) time.Time { return *t.BaseModifiedAt }, results, conflicts)

	return conflicts, nil
}

// conflictProbeErrors joins, in (name, namespace) order, the probe failures that
// leave a key unchecked: every fetch error except ResourceNotFoundError, which
// is a definite answer (the remote does not exist). It returns nil when every
// key was probed.
func conflictProbeErrors(results conflictLastModifiedResults) error {
	var errs []error

	for _, key := range SortedEntryKeys(results) {
		err := results[key].Err
		if err == nil {
			continue
		}

		if notFoundErr := (*ResourceNotFoundError)(nil); errors.As(err, &notFoundErr) {
			continue
		}

		errs = append(errs, fmt.Errorf("cannot check %s for conflicts: %w", key.Label(), err))
	}

	return errors.Join(errs...)
}

// classifyConflictEntries splits entries into those checked for a Create conflict (the
// resource now exists) and those checked for a modified-after-base conflict.
// Entries without a check type (Update/Delete lacking BaseModifiedAt) are dropped.
func classifyConflictEntries(entries map[EntryKey]Entry) (create, modified map[EntryKey]Entry) {
	create = make(map[EntryKey]Entry)
	modified = make(map[EntryKey]Entry)

	for key, entry := range entries {
		switch {
		case entry.Operation == OperationCreate:
			create[key] = entry
		case (entry.Operation == OperationUpdate || entry.Operation == OperationDelete) && entry.BaseModifiedAt != nil:
			modified[key] = entry
		}
	}

	return create, modified
}

// conflictTagsWithBase returns the tag changes that carry a BaseModifiedAt and can
// therefore be conflict-checked; the rest are never conflicts.
func conflictTagsWithBase(tags map[EntryKey]TagEntry) map[EntryKey]TagEntry {
	toCheck := make(map[EntryKey]TagEntry)

	for key, tag := range tags {
		if tag.BaseModifiedAt != nil {
			toCheck[key] = tag
		}
	}

	return toCheck
}

// addConflictKeys copies the keys of src into dst.
func addConflictKeys[V any](dst map[EntryKey]struct{}, src map[EntryKey]V) {
	for key := range src {
		dst[key] = struct{}{}
	}
}

// fetchConflictLastModified fetches each key's remote last-modified time in parallel,
// resolving the strategy for the key's own namespace so a namespaced provider
// probes each entry against the right remote.
func fetchConflictLastModified(ctx context.Context, resolve ApplyStrategyResolver, keys map[EntryKey]struct{}) conflictLastModifiedResults {
	return parallel.ExecuteMap(ctx, keys, func(ctx context.Context, key EntryKey, _ struct{}) (time.Time, error) {
		strategy, err := resolve(key.Namespace)
		if err != nil {
			return time.Time{}, err
		}

		return strategy.FetchLastModified(ctx, key.Name)
	})
}

// markConflictsMovedFromBase adds to conflicts every key whose remote has another
// modified time than its staged base. A not-found fetch is not a conflict: there
// is no newer version to lose. Neither is a zero time, which means that the
// provider reports none. Other fetch errors never reach here (see conflictProbeErrors). base
// extracts each item's staged base time.
//
// An earlier time counts too: Secrets Manager reports the creation date of the
// current version, which moves back when somebody rolls AWSCURRENT back. On
// second-granular providers (e.g. Azure Key Vault) an out-of-band write in the
// same wall-clock second compares as equal and escapes detection. See
// docs/staging-state-transitions.md.
func markConflictsMovedFromBase[V any](
	items map[EntryKey]V,
	base func(V) time.Time,
	results conflictLastModifiedResults,
	conflicts map[EntryKey]struct{},
) {
	for key, item := range items {
		result := results[key]
		if result.Err != nil || result.Value.IsZero() {
			continue
		}

		if !result.Value.Equal(base(item)) {
			conflicts[key] = struct{}{}
		}
	}
}
