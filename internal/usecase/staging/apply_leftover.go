// What an apply leaves staged is part of applying, split out for its length.
//declscope:namespace apply

package staging

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/samber/lo"

	"github.com/mpyw/suve/internal/maputil"
	"github.com/mpyw/suve/internal/parallel"
	"github.com/mpyw/suve/internal/staging"
)

// errApplyTagsHeld reports tags that stay staged because the value change of the
// same resource failed.
var errApplyTagsHeld = errors.New("not applied: the value change of the same resource failed")

// applyTagsAndRebase applies the tags, once the entries are applied. Where a
// resource had a value change in this apply, it gives what is still staged a base
// time that includes this apply's own value write.
//
// Tags wait for the value change of their resource. They would otherwise land on
// a resource that is not the one the user staged, such as one that somebody else
// created, or on a version that the retry then replaces.
//
//declscope:shared // GlobalApplyUseCase applies each service through it
func (u *ApplyUseCase) applyTagsAndRebase(
	ctx context.Context,
	service staging.Service,
	entries map[staging.EntryKey]staging.Entry,
	tags map[staging.EntryKey]staging.TagEntry,
	output *ApplyOutput,
) {
	failedEntries := maputil.NewSet[staging.EntryKey]()

	for _, result := range output.EntryResults {
		if result.Error != nil {
			failedEntries.Add(staging.EntryKey{Name: result.Name, Namespace: result.Namespace})
		}
	}

	if len(tags) > 0 {
		u.applyTags(ctx, service, tags, failedEntries, output)
	}

	u.rebaseLeftovers(ctx, service, entries, failedEntries, output)
}

// rebaseLeftovers moves the base time of the changes this apply left staged past
// its own value write, so that a retry is not refused as a conflict with it. A
// remote that holds the staged value shows that write: a failed update can have
// written the value too, for example when only the description after it failed.
// With any other value somebody else may have written since, and the old base
// keeps the conflict.
func (u *ApplyUseCase) rebaseLeftovers(
	ctx context.Context,
	service staging.Service,
	entries map[staging.EntryKey]staging.Entry,
	failedEntries maputil.Set[staging.EntryKey],
	output *ApplyOutput,
) {
	failedTags := maputil.NewSet[staging.EntryKey]()

	for _, result := range output.TagResults {
		if result.Error != nil {
			failedTags.Add(staging.EntryKey{Name: result.Name, Namespace: result.Namespace})
		}
	}

	leftovers := lo.PickBy(entries, func(key staging.EntryKey, entry staging.Entry) bool {
		return entry.Value != nil && (failedEntries.Contains(key) || failedTags.Contains(key))
	})

	// An unreadable remote gives no base, like one with another value.
	written := lo.MapValues(parallel.ExecuteMap(ctx, leftovers, u.fetchWrittenTime),
		func(r *parallel.Result[*time.Time], _ staging.EntryKey) *time.Time { return r.Value })

	for i, result := range output.EntryResults {
		key := staging.EntryKey{Name: result.Name, Namespace: result.Namespace}
		if base := written[key]; base != nil && failedEntries.Contains(key) && entries[key].Operation == staging.OperationUpdate {
			output.EntryResults[i].Error = errors.Join(result.Error, u.rebaseEntry(ctx, service, key, *base))
		}
	}

	for i, result := range output.TagResults {
		key := staging.EntryKey{Name: result.Name, Namespace: result.Namespace}
		if _, ok := leftovers[key]; !ok || !failedTags.Contains(key) {
			continue
		}

		base := written[key]
		if base == nil && !failedEntries.Contains(key) && entries[key].Operation == staging.OperationCreate {
			// The resource did not exist when the tags were staged, so they have no
			// base. Any write that cannot be told to be this apply's own came later.
			base = lo.ToPtr(time.Unix(0, 0).UTC())
		}

		if base != nil {
			output.TagResults[i].Error = errors.Join(result.Error, u.rebaseTag(ctx, service, key, *base))
		}
	}
}

// fetchWrittenTime returns the remote's modified time when the remote holds the
// value of entry, and nil when it does not or reports no time.
func (u *ApplyUseCase) fetchWrittenTime(ctx context.Context, key staging.EntryKey, entry staging.Entry) (*time.Time, error) {
	strategy, err := u.strategyForNamespace(key.Namespace)
	if err != nil {
		return nil, err
	}

	current, err := strategy.FetchCurrentValue(ctx, key.Name)
	if err != nil {
		return nil, err
	}

	if current.Value != *entry.Value || current.LastModified.IsZero() {
		return nil, nil //nolint:nilnil // no time is a regular answer here
	}

	return &current.LastModified, nil
}

func (u *ApplyUseCase) rebaseEntry(ctx context.Context, service staging.Service, key staging.EntryKey, base time.Time) error {
	entry, err := u.Store.GetEntry(ctx, service, key)
	if err == nil {
		entry.BaseModifiedAt = &base
		err = u.Store.StageEntry(ctx, service, key, *entry)
	}

	return applyRebaseError(err)
}

func (u *ApplyUseCase) rebaseTag(ctx context.Context, service staging.Service, key staging.EntryKey, base time.Time) error {
	tag, err := u.Store.GetTag(ctx, service, key)
	if err == nil {
		tag.BaseModifiedAt = &base
		err = u.Store.StageTag(ctx, service, key, *tag)
	}

	return applyRebaseError(err)
}

// applyRebaseError passes over a change that is no longer staged: another process
// took it back, so there is no base to move.
func applyRebaseError(err error) error {
	if err == nil || errors.Is(err, staging.ErrNotStaged) {
		return nil
	}

	return fmt.Errorf("failed to update the staged change: %w", err)
}
