package staging_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mpyw/suve/internal/staging"
)

type mockConflictStrategy struct {
	fetchLastModifiedFunc func(ctx context.Context, name string) (time.Time, error)
}

func (m *mockConflictStrategy) FetchLastModified(ctx context.Context, name string) (time.Time, error) {
	if m.fetchLastModifiedFunc != nil {
		return m.fetchLastModifiedFunc(ctx, name)
	}

	return time.Time{}, nil
}

func (m *mockConflictStrategy) FetchCurrentValue(ctx context.Context, name string) (*staging.EditFetchResult, error) {
	modified, err := m.FetchLastModified(ctx, name)

	return &staging.EditFetchResult{LastModified: modified}, err
}

func (m *mockConflictStrategy) Service() staging.Service {
	return staging.ServiceParam
}

func (m *mockConflictStrategy) ServiceName() string {
	return "Test"
}

func (m *mockConflictStrategy) ItemName() string {
	return "item"
}

func (m *mockConflictStrategy) HasDeleteOptions() bool {
	return false
}

func (m *mockConflictStrategy) Apply(_ context.Context, _ string, _ staging.Entry) error {
	return nil
}

func (m *mockConflictStrategy) ApplyTags(_ context.Context, _ string, _ staging.TagEntry) error {
	return nil
}

// resolverForConflictCheck wraps a single strategy as a namespace-agnostic
// resolver, matching the behavior of a provider without a namespace axis
// (AWS/GCloud/Key Vault): every namespace resolves to the same strategy.
func resolverForConflictCheck(s staging.ApplyStrategy) staging.ApplyStrategyResolver {
	return func(string) (staging.ApplyStrategy, error) {
		return s, nil
	}
}

func TestCheckEntryAndTagConflicts_Entries(t *testing.T) {
	t.Parallel()

	baseTime := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	laterTime := time.Date(2024, 1, 1, 13, 0, 0, 0, time.UTC)

	t.Run("empty entries returns empty conflicts", func(t *testing.T) {
		t.Parallel()

		strategy := &mockConflictStrategy{}
		conflicts, err := staging.CheckEntryAndTagConflicts(t.Context(), resolverForConflictCheck(strategy), map[staging.EntryKey]staging.Entry{}, nil)
		require.NoError(t, err)
		assert.Empty(t, conflicts)
	})

	t.Run("entries without create or base time return empty", func(t *testing.T) {
		t.Parallel()

		strategy := &mockConflictStrategy{}
		entries := map[staging.EntryKey]staging.Entry{
			{Name: "item1"}: {Operation: staging.OperationUpdate},
			{Name: "item2"}: {Operation: staging.OperationDelete},
		}
		conflicts, err := staging.CheckEntryAndTagConflicts(t.Context(), resolverForConflictCheck(strategy), entries, nil)
		require.NoError(t, err)
		assert.Empty(t, conflicts)
	})

	t.Run("create conflict - resource now exists", func(t *testing.T) {
		t.Parallel()

		strategy := &mockConflictStrategy{
			fetchLastModifiedFunc: func(_ context.Context, _ string) (time.Time, error) {
				return baseTime, nil // Resource exists (non-zero time)
			},
		}
		entries := map[staging.EntryKey]staging.Entry{
			{Name: "new-item"}: {Operation: staging.OperationCreate, Value: new("value")},
		}
		conflicts, err := staging.CheckEntryAndTagConflicts(t.Context(), resolverForConflictCheck(strategy), entries, nil)
		require.NoError(t, err)
		assert.Contains(t, conflicts, staging.EntryKey{Name: "new-item"})
	})

	t.Run("create no conflict - resource does not exist", func(t *testing.T) {
		t.Parallel()

		strategy := &mockConflictStrategy{
			fetchLastModifiedFunc: func(_ context.Context, _ string) (time.Time, error) {
				return time.Time{}, &staging.ResourceNotFoundError{Err: errors.New("gone")}
			},
		}

		entries := map[staging.EntryKey]staging.Entry{
			{Name: "new-item"}: {Operation: staging.OperationCreate, Value: new("value")},
		}
		conflicts, err := staging.CheckEntryAndTagConflicts(t.Context(), resolverForConflictCheck(strategy), entries, nil)
		require.NoError(t, err)
		assert.Empty(t, conflicts)
	})

	t.Run("create conflict - resource now exists without a modified time (App Configuration)", func(t *testing.T) {
		t.Parallel()

		strategy := &mockConflictStrategy{
			fetchLastModifiedFunc: func(context.Context, string) (time.Time, error) { return time.Time{}, nil },
		}
		entries := map[staging.EntryKey]staging.Entry{
			{Name: "new-item"}: {Operation: staging.OperationCreate, Value: new("value")},
		}
		conflicts, err := staging.CheckEntryAndTagConflicts(t.Context(), resolverForConflictCheck(strategy), entries, nil)
		require.NoError(t, err)
		assert.Contains(t, conflicts, staging.EntryKey{Name: "new-item"})
	})

	t.Run("update, delete and tag conflict - remote went back to an older version", func(t *testing.T) {
		t.Parallel()

		strategy := &mockConflictStrategy{
			fetchLastModifiedFunc: func(context.Context, string) (time.Time, error) { return baseTime, nil },
		}
		conflicts, err := staging.CheckEntryAndTagConflicts(t.Context(), resolverForConflictCheck(strategy),
			map[staging.EntryKey]staging.Entry{
				{Name: "update"}: {Operation: staging.OperationUpdate, Value: new("value"), BaseModifiedAt: &laterTime},
				{Name: "delete"}: {Operation: staging.OperationDelete, BaseModifiedAt: &laterTime},
			},
			map[staging.EntryKey]staging.TagEntry{
				{Name: "tag"}: {Add: map[string]string{"env": "prod"}, BaseModifiedAt: &laterTime},
			})
		require.NoError(t, err)
		assert.Len(t, conflicts, 3)
	})

	t.Run("update conflict - AWS modified after base", func(t *testing.T) {
		t.Parallel()

		strategy := &mockConflictStrategy{
			fetchLastModifiedFunc: func(_ context.Context, _ string) (time.Time, error) {
				return laterTime, nil
			},
		}
		entries := map[staging.EntryKey]staging.Entry{
			{Name: "existing-item"}: {
				Operation:      staging.OperationUpdate,
				Value:          new("value"),
				BaseModifiedAt: &baseTime,
			},
		}
		conflicts, err := staging.CheckEntryAndTagConflicts(t.Context(), resolverForConflictCheck(strategy), entries, nil)
		require.NoError(t, err)
		assert.Contains(t, conflicts, staging.EntryKey{Name: "existing-item"})
	})

	t.Run("update no conflict - AWS not modified after base", func(t *testing.T) {
		t.Parallel()

		strategy := &mockConflictStrategy{
			fetchLastModifiedFunc: func(_ context.Context, _ string) (time.Time, error) {
				return baseTime, nil // Same time as base
			},
		}
		entries := map[staging.EntryKey]staging.Entry{
			{Name: "existing-item"}: {
				Operation:      staging.OperationUpdate,
				Value:          new("value"),
				BaseModifiedAt: &baseTime,
			},
		}
		conflicts, err := staging.CheckEntryAndTagConflicts(t.Context(), resolverForConflictCheck(strategy), entries, nil)
		require.NoError(t, err)
		assert.Empty(t, conflicts)
	})

	t.Run("delete conflict - resource was modified after base", func(t *testing.T) {
		t.Parallel()

		strategy := &mockConflictStrategy{
			fetchLastModifiedFunc: func(_ context.Context, _ string) (time.Time, error) {
				return laterTime, nil
			},
		}
		entries := map[staging.EntryKey]staging.Entry{
			{Name: "delete-item"}: {
				Operation:      staging.OperationDelete,
				BaseModifiedAt: &baseTime,
			},
		}
		conflicts, err := staging.CheckEntryAndTagConflicts(t.Context(), resolverForConflictCheck(strategy), entries, nil)
		require.NoError(t, err)
		assert.Contains(t, conflicts, staging.EntryKey{Name: "delete-item"})
	})

	t.Run("delete no conflict - resource already deleted", func(t *testing.T) {
		t.Parallel()

		strategy := &mockConflictStrategy{
			fetchLastModifiedFunc: func(_ context.Context, _ string) (time.Time, error) {
				return time.Time{}, nil // Resource doesn't exist
			},
		}
		entries := map[staging.EntryKey]staging.Entry{
			{Name: "delete-item"}: {
				Operation:      staging.OperationDelete,
				BaseModifiedAt: &baseTime,
			},
		}
		conflicts, err := staging.CheckEntryAndTagConflicts(t.Context(), resolverForConflictCheck(strategy), entries, nil)
		require.NoError(t, err)
		assert.Empty(t, conflicts)
	})

	t.Run("mixed entries - multiple conflicts", func(t *testing.T) {
		t.Parallel()

		strategy := &mockConflictStrategy{
			fetchLastModifiedFunc: func(_ context.Context, name string) (time.Time, error) {
				switch name {
				case "create-item":
					return baseTime, nil // Exists - conflict for create
				case "update-item":
					return laterTime, nil // Modified after base - conflict
				case "delete-item":
					return time.Time{}, nil // Doesn't exist - no conflict
				case "update-no-conflict":
					return baseTime, nil // Same as base - no conflict
				default:
					return time.Time{}, nil
				}
			},
		}
		entries := map[staging.EntryKey]staging.Entry{
			{Name: "create-item"}:        {Operation: staging.OperationCreate, Value: new("v")},
			{Name: "update-item"}:        {Operation: staging.OperationUpdate, Value: new("v"), BaseModifiedAt: &baseTime},
			{Name: "delete-item"}:        {Operation: staging.OperationDelete, BaseModifiedAt: &baseTime},
			{Name: "update-no-conflict"}: {Operation: staging.OperationUpdate, Value: new("v"), BaseModifiedAt: &baseTime},
		}
		conflicts, err := staging.CheckEntryAndTagConflicts(t.Context(), resolverForConflictCheck(strategy), entries, nil)
		require.NoError(t, err)
		assert.Len(t, conflicts, 2)
		assert.Contains(t, conflicts, staging.EntryKey{Name: "create-item"})
		assert.Contains(t, conflicts, staging.EntryKey{Name: "update-item"})
	})
}

// TestCheckEntryAndTagConflicts_ProbeErrors covers #989: a probe that fails for
// any reason other than not-found fails the check closed and names the key,
// while a not-found probe is a definite answer and is not a conflict.
func TestCheckEntryAndTagConflicts_ProbeErrors(t *testing.T) {
	t.Parallel()

	baseTime := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	laterTime := time.Date(2024, 1, 1, 13, 0, 0, 0, time.UTC)

	t.Run("create fetch error - check fails", func(t *testing.T) {
		t.Parallel()

		probeErr := errors.New("access denied")
		strategy := &mockConflictStrategy{
			fetchLastModifiedFunc: func(_ context.Context, _ string) (time.Time, error) {
				return time.Time{}, probeErr
			},
		}
		entries := map[staging.EntryKey]staging.Entry{
			{Name: "new-item"}: {Operation: staging.OperationCreate, Value: new("value")},
		}
		conflicts, err := staging.CheckEntryAndTagConflicts(t.Context(), resolverForConflictCheck(strategy), entries, nil)
		require.ErrorIs(t, err, probeErr)
		require.ErrorContains(t, err, "cannot check new-item for conflicts: access denied")
		assert.Nil(t, conflicts)
	})
	t.Run("create not found - no conflict", func(t *testing.T) {
		t.Parallel()

		strategy := &mockConflictStrategy{
			fetchLastModifiedFunc: func(_ context.Context, _ string) (time.Time, error) {
				return time.Time{}, &staging.ResourceNotFoundError{Err: errors.New("not found")}
			},
		}
		entries := map[staging.EntryKey]staging.Entry{
			{Name: "new-item"}: {Operation: staging.OperationCreate, Value: new("value")},
		}
		conflicts, err := staging.CheckEntryAndTagConflicts(t.Context(), resolverForConflictCheck(strategy), entries, nil)
		require.NoError(t, err)
		assert.Empty(t, conflicts)
	})
	t.Run("update fetch error - check fails", func(t *testing.T) {
		t.Parallel()

		strategy := &mockConflictStrategy{
			fetchLastModifiedFunc: func(_ context.Context, _ string) (time.Time, error) {
				return time.Time{}, errors.New("ThrottlingException: rate exceeded")
			},
		}
		entries := map[staging.EntryKey]staging.Entry{
			{Name: "existing-item"}: {
				Operation:      staging.OperationUpdate,
				Value:          new("value"),
				BaseModifiedAt: &baseTime,
			},
		}
		conflicts, err := staging.CheckEntryAndTagConflicts(t.Context(), resolverForConflictCheck(strategy), entries, nil)
		require.ErrorContains(t, err, "cannot check existing-item for conflicts: ThrottlingException: rate exceeded")
		assert.Nil(t, conflicts)
	})
	t.Run("delete fetch error - check fails", func(t *testing.T) {
		t.Parallel()

		strategy := &mockConflictStrategy{
			fetchLastModifiedFunc: func(_ context.Context, name string) (time.Time, error) {
				if name == "delete-item" {
					return time.Time{}, errors.New("access denied")
				}

				return laterTime, nil
			},
		}
		entries := map[staging.EntryKey]staging.Entry{
			{Name: "delete-item"}: {Operation: staging.OperationDelete, BaseModifiedAt: &baseTime},
			{Name: "update-item"}: {Operation: staging.OperationUpdate, Value: new("v"), BaseModifiedAt: &baseTime},
		}
		conflicts, err := staging.CheckEntryAndTagConflicts(t.Context(), resolverForConflictCheck(strategy), entries, nil)
		require.EqualError(t, err, "cannot check delete-item for conflicts: access denied")
		assert.Nil(t, conflicts)
	})
	t.Run("delete not found - no conflict", func(t *testing.T) {
		t.Parallel()

		strategy := &mockConflictStrategy{
			fetchLastModifiedFunc: func(_ context.Context, _ string) (time.Time, error) {
				return time.Time{}, &staging.ResourceNotFoundError{}
			},
		}
		entries := map[staging.EntryKey]staging.Entry{
			{Name: "delete-item"}: {Operation: staging.OperationDelete, BaseModifiedAt: &baseTime},
		}
		conflicts, err := staging.CheckEntryAndTagConflicts(t.Context(), resolverForConflictCheck(strategy), entries, nil)
		require.NoError(t, err)
		assert.Empty(t, conflicts)
	})
}

func TestCheckEntryAndTagConflicts_Tags(t *testing.T) {
	t.Parallel()

	baseTime := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	laterTime := time.Date(2024, 1, 1, 13, 0, 0, 0, time.UTC)

	t.Run("empty tags returns empty conflicts", func(t *testing.T) {
		t.Parallel()

		strategy := &mockConflictStrategy{}
		conflicts, err := staging.CheckEntryAndTagConflicts(t.Context(), resolverForConflictCheck(strategy), nil, map[staging.EntryKey]staging.TagEntry{})
		require.NoError(t, err)
		assert.Empty(t, conflicts)
	})

	t.Run("tag without base time is never a conflict", func(t *testing.T) {
		t.Parallel()

		strategy := &mockConflictStrategy{
			fetchLastModifiedFunc: func(_ context.Context, _ string) (time.Time, error) {
				return laterTime, nil // modified, but no base to compare against
			},
		}
		tags := map[staging.EntryKey]staging.TagEntry{
			{Name: "item1"}: {Add: map[string]string{"env": "prod"}},
		}
		conflicts, err := staging.CheckEntryAndTagConflicts(t.Context(), resolverForConflictCheck(strategy), nil, tags)
		require.NoError(t, err)
		assert.Empty(t, conflicts)
	})

	t.Run("conflict - remote modified after base", func(t *testing.T) {
		t.Parallel()

		strategy := &mockConflictStrategy{
			fetchLastModifiedFunc: func(_ context.Context, _ string) (time.Time, error) {
				return laterTime, nil
			},
		}
		tags := map[staging.EntryKey]staging.TagEntry{
			{Name: "existing-item"}: {
				Add:            map[string]string{"env": "prod"},
				BaseModifiedAt: &baseTime,
			},
		}
		conflicts, err := staging.CheckEntryAndTagConflicts(t.Context(), resolverForConflictCheck(strategy), nil, tags)
		require.NoError(t, err)
		assert.Contains(t, conflicts, staging.EntryKey{Name: "existing-item"})
	})

	t.Run("no conflict - remote unchanged since base", func(t *testing.T) {
		t.Parallel()

		strategy := &mockConflictStrategy{
			fetchLastModifiedFunc: func(_ context.Context, _ string) (time.Time, error) {
				return baseTime, nil // same time as base
			},
		}
		tags := map[staging.EntryKey]staging.TagEntry{
			{Name: "existing-item"}: {
				Add:            map[string]string{"env": "prod"},
				BaseModifiedAt: &baseTime,
			},
		}
		conflicts, err := staging.CheckEntryAndTagConflicts(t.Context(), resolverForConflictCheck(strategy), nil, tags)
		require.NoError(t, err)
		assert.Empty(t, conflicts)
	})

	t.Run("no conflict - remote no longer exists", func(t *testing.T) {
		t.Parallel()

		strategy := &mockConflictStrategy{
			fetchLastModifiedFunc: func(_ context.Context, _ string) (time.Time, error) {
				return time.Time{}, &staging.ResourceNotFoundError{Err: errors.New("gone")}
			},
		}
		tags := map[staging.EntryKey]staging.TagEntry{
			{Name: "existing-item"}: {
				Add:            map[string]string{"env": "prod"},
				BaseModifiedAt: &baseTime,
			},
		}
		conflicts, err := staging.CheckEntryAndTagConflicts(t.Context(), resolverForConflictCheck(strategy), nil, tags)
		require.NoError(t, err)
		assert.Empty(t, conflicts)
	})

	t.Run("fetch error - check fails", func(t *testing.T) {
		t.Parallel()

		strategy := &mockConflictStrategy{
			fetchLastModifiedFunc: func(_ context.Context, _ string) (time.Time, error) {
				return time.Time{}, errors.New("access denied")
			},
		}
		tags := map[staging.EntryKey]staging.TagEntry{
			{Name: "existing-item"}: {
				Add:            map[string]string{"env": "prod"},
				BaseModifiedAt: &baseTime,
			},
		}
		conflicts, err := staging.CheckEntryAndTagConflicts(t.Context(), resolverForConflictCheck(strategy), nil, tags)
		require.ErrorContains(t, err, "cannot check existing-item for conflicts: access denied")
		assert.Nil(t, conflicts)
	})

	t.Run("per-namespace - each probed against its own remote", func(t *testing.T) {
		t.Parallel()

		remoteByNamespace := map[string]time.Time{
			"":    baseTime,  // unchanged since base -> no conflict
			"dev": laterTime, // modified after base -> conflict
		}

		resolve := func(namespace string) (staging.ApplyStrategy, error) {
			return &mockConflictStrategy{
				fetchLastModifiedFunc: func(_ context.Context, _ string) (time.Time, error) {
					return remoteByNamespace[namespace], nil
				},
			}, nil
		}

		tags := map[staging.EntryKey]staging.TagEntry{
			{Name: "k", Namespace: ""}:    {Add: map[string]string{"a": "1"}, BaseModifiedAt: &baseTime},
			{Name: "k", Namespace: "dev"}: {Add: map[string]string{"a": "1"}, BaseModifiedAt: &baseTime},
		}

		conflicts, err := staging.CheckEntryAndTagConflicts(t.Context(), resolve, nil, tags)
		require.NoError(t, err)
		assert.Len(t, conflicts, 1)
		assert.Contains(t, conflicts, staging.EntryKey{Name: "k", Namespace: "dev"})
		assert.NotContains(t, conflicts, staging.EntryKey{Name: "k", Namespace: ""})
	})
}

// TestCheckEntryAndTagConflicts_SingleFetch is a regression for #555: when a key
// carries both a staged value change and a staged tag change, the remote's
// last-modified time must be fetched only once and shared between the two
// comparisons, not fetched separately for each.
func TestCheckEntryAndTagConflicts_SingleFetch(t *testing.T) {
	t.Parallel()

	baseTime := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	laterTime := time.Date(2024, 1, 1, 13, 0, 0, 0, time.UTC)

	var (
		mu     sync.Mutex
		counts = map[string]int{}
	)

	strategy := &mockConflictStrategy{
		fetchLastModifiedFunc: func(_ context.Context, name string) (time.Time, error) {
			mu.Lock()
			counts[name]++
			mu.Unlock()

			return laterTime, nil // modified after base -> conflict
		},
	}

	entries := map[staging.EntryKey]staging.Entry{
		{Name: "item"}: {Operation: staging.OperationUpdate, Value: new("v"), BaseModifiedAt: &baseTime},
	}
	tags := map[staging.EntryKey]staging.TagEntry{
		{Name: "item"}: {Add: map[string]string{"env": "prod"}, BaseModifiedAt: &baseTime},
	}

	conflicts, err := staging.CheckEntryAndTagConflicts(t.Context(), resolverForConflictCheck(strategy), entries, tags)
	require.NoError(t, err)

	// The key is reported once despite conflicting on both its value and its tags.
	assert.Len(t, conflicts, 1)
	assert.Contains(t, conflicts, staging.EntryKey{Name: "item"})

	// The shared remote was fetched exactly once, not once per check.
	mu.Lock()
	defer mu.Unlock()

	assert.Equal(t, 1, counts["item"])
}

// TestCheckConflicts_ResolverError verifies that a per-namespace resolver which
// fails to resolve a strategy is treated like a fetch error: the check fails
// closed and names every unchecked key in (name, namespace) order.
func TestCheckEntryAndTagConflicts_ResolverError(t *testing.T) {
	t.Parallel()

	baseTime := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)

	resolve := func(string) (staging.ApplyStrategy, error) {
		return nil, errors.New("cannot resolve strategy")
	}
	entries := map[staging.EntryKey]staging.Entry{
		{Name: "create-item"}: {Operation: staging.OperationCreate, Value: new("value")},
		{Name: "update-item"}: {
			Operation:      staging.OperationUpdate,
			Value:          new("value"),
			BaseModifiedAt: &baseTime,
		},
	}

	conflicts, err := staging.CheckEntryAndTagConflicts(t.Context(), resolve, entries, nil)
	require.EqualError(t, err, "cannot check create-item for conflicts: cannot resolve strategy\n"+
		"cannot check update-item for conflicts: cannot resolve strategy")
	assert.Nil(t, conflicts)
}

// TestCheckConflicts_PerNamespace is a regression for #441: two same-named
// entries under different namespaces must each be probed against their OWN
// namespace's remote state, and the reported conflict must carry the namespace.
// With the namespace dropped, a single bare-name probe would compare both
// entries against one namespace's time and falsely flag or clear the other.
func TestCheckEntryAndTagConflicts_PerNamespace(t *testing.T) {
	t.Parallel()

	baseTime := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	laterTime := time.Date(2024, 1, 1, 13, 0, 0, 0, time.UTC)

	// The "dev" namespace was modified after base (conflict); the default
	// namespace was not (no conflict). Same name "k" in both.
	remoteByNamespace := map[string]time.Time{
		"":    baseTime,  // unchanged since base -> no conflict
		"dev": laterTime, // modified after base -> conflict
	}

	var mu sync.Mutex

	probed := map[string]string{} // namespace -> name probed against its strategy

	resolve := func(namespace string) (staging.ApplyStrategy, error) {
		return &mockConflictStrategy{
			fetchLastModifiedFunc: func(_ context.Context, name string) (time.Time, error) {
				mu.Lock()
				probed[namespace] = name
				mu.Unlock()

				return remoteByNamespace[namespace], nil
			},
		}, nil
	}

	entries := map[staging.EntryKey]staging.Entry{
		{Name: "k", Namespace: ""}: {
			Operation:      staging.OperationUpdate,
			Value:          new("v"),
			BaseModifiedAt: &baseTime,
		},
		{Name: "k", Namespace: "dev"}: {
			Operation:      staging.OperationUpdate,
			Value:          new("v"),
			BaseModifiedAt: &baseTime,
		},
	}

	conflicts, err := staging.CheckEntryAndTagConflicts(t.Context(), resolve, entries, nil)
	require.NoError(t, err)

	// Only the "dev" entry conflicts, and the report carries its namespace.
	assert.Len(t, conflicts, 1)
	assert.Contains(t, conflicts, staging.EntryKey{Name: "k", Namespace: "dev"})
	assert.NotContains(t, conflicts, staging.EntryKey{Name: "k", Namespace: ""})

	// Each namespace's strategy was probed with the entry's own name — proving
	// the namespace is threaded through to the probe, not dropped.
	mu.Lock()
	defer mu.Unlock()

	assert.Equal(t, map[string]string{"": "k", "dev": "k"}, probed)
}

// TestCheckEntryAndTagConflicts_AmongOthers checks that an item without an answer to
// report does not hide the items after it: a hidden one would be overwritten.
func TestCheckEntryAndTagConflicts_AmongOthers(t *testing.T) {
	t.Parallel()

	base := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	errProbe := errors.New("throttled")
	strategy := &mockConflictStrategy{fetchLastModifiedFunc: func(_ context.Context, name string) (time.Time, error) {
		switch name[0] {
		case 'a': // written since
			return base.Add(time.Hour), nil
		case 'b': // gone
			return time.Time{}, &staging.ResourceNotFoundError{Err: errors.New("not found")}
		case 'c': // no time reported
			return time.Time{}, nil
		default:
			return time.Time{}, errProbe
		}
	}}
	resolve := resolverForConflictCheck(strategy)
	update := staging.Entry{Operation: staging.OperationUpdate, BaseModifiedAt: &base}

	t.Run("a failed probe after other answers", func(t *testing.T) {
		t.Parallel()

		_, err := staging.CheckEntryAndTagConflicts(t.Context(), resolve, map[staging.EntryKey]staging.Entry{
			{Name: "a"}: update, {Name: "b"}: update, {Name: "d"}: update,
		}, nil)
		require.ErrorIs(t, err, errProbe)
	})

	t.Run("conflicts between items that have none", func(t *testing.T) {
		t.Parallel()

		// Maps have no order, so each side has several items.
		entries := map[staging.EntryKey]staging.Entry{}
		for i := range 8 {
			for _, name := range []string{"a", "b", "c"} {
				entries[staging.EntryKey{Name: fmt.Sprint(name, i)}] = update
			}
		}

		conflicts, err := staging.CheckEntryAndTagConflicts(t.Context(), resolve, entries, nil)
		require.NoError(t, err)
		assert.Len(t, conflicts, 8)

		for key := range conflicts {
			assert.Equal(t, byte('a'), key.Name[0])
		}
	})

	t.Run("an update without a base beside one with a base", func(t *testing.T) {
		t.Parallel()

		conflicts, err := staging.CheckEntryAndTagConflicts(t.Context(), resolve, map[staging.EntryKey]staging.Entry{
			{Name: "a1"}: update, {Name: "a2"}: {Operation: staging.OperationUpdate},
		}, nil)
		require.NoError(t, err)
		assert.Equal(t, map[staging.EntryKey]struct{}{{Name: "a1"}: {}}, conflicts)
	})
}
