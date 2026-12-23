// White-box tests of diff.go.
//declscope:namespace diff

package staging

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mpyw/suve/internal/domain"
	"github.com/mpyw/suve/internal/maputil"
	"github.com/mpyw/suve/internal/provider"
	"github.com/mpyw/suve/internal/staging"
	"github.com/mpyw/suve/internal/staging/store/testutil"
)

type mockDiffStrategy struct {
	*doublesMockServiceStrategy

	fetchResults    map[string]*staging.FetchResult
	fetchErrors     map[string]error
	fetchTagResults map[string]map[string]string
}

func (m *mockDiffStrategy) FetchCurrent(_ context.Context, name string) (*staging.FetchResult, error) {
	if err, ok := m.fetchErrors[name]; ok {
		return nil, err
	}

	if result, ok := m.fetchResults[name]; ok {
		return result, nil
	}

	return &staging.FetchResult{Value: "aws-value", Identifier: "#1"}, nil
}

func (m *mockDiffStrategy) FetchCurrentTags(_ context.Context, name string) (map[string]string, error) {
	if result, ok := m.fetchTagResults[name]; ok {
		return result, nil
	}

	return nil, nil //nolint:nilnil // mock implementation
}

func newMockDiffStrategy() *mockDiffStrategy {
	return &mockDiffStrategy{
		doublesMockServiceStrategy: doublesNewParamStrategy(),
		fetchResults:               make(map[string]*staging.FetchResult),
		fetchErrors:                make(map[string]error),
		fetchTagResults:            make(map[string]map[string]string),
	}
}

func TestDiffUseCase_Execute_Empty(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	uc := &DiffUseCase{
		Strategy: newMockDiffStrategy(),
		Store:    store,
	}

	output, err := uc.Execute(t.Context(), DiffInput{})
	require.NoError(t, err)
	assert.Equal(t, "parameter", output.ItemName)
	assert.Empty(t, output.Entries)
}

func TestDiffUseCase_Execute_UpdateDiff(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
		Operation: staging.OperationUpdate,
		Value:     new("new-value"),
		StagedAt:  time.Now(),
	}))

	strategy := newMockDiffStrategy()
	strategy.fetchResults["/app/config"] = &staging.FetchResult{
		Value:      "old-value",
		Identifier: "#5",
	}

	uc := &DiffUseCase{
		Strategy: strategy,
		Store:    store,
	}

	output, err := uc.Execute(t.Context(), DiffInput{})
	require.NoError(t, err)
	require.Len(t, output.Entries, 1)

	entry := output.Entries[0]
	assert.Equal(t, "/app/config", entry.Name)
	assert.Equal(t, DiffEntryNormal, entry.Type)
	assert.Equal(t, "old-value", entry.RemoteValue)
	assert.Equal(t, "new-value", entry.StagedValue)
	assert.Equal(t, "#5", entry.RemoteIdentifier)
	assert.False(t, entry.Secret, "a plaintext param staged diff is not secret")
}

// TestDiffUseCase_Execute_SecretFlagFromFetch pins that a staged diff surfaces
// the fetch result's Secret flag, so a SecureString param (secret fetch) is
// masked in the review even on the param service (#677).
func TestDiffUseCase_Execute_SecretFlagFromFetch(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/token"}, staging.Entry{
		Operation: staging.OperationUpdate,
		Value:     new("new-secret"),
		StagedAt:  time.Now(),
	}))

	strategy := newMockDiffStrategy()
	strategy.fetchResults["/app/token"] = &staging.FetchResult{
		Value:      "old-secret",
		Identifier: "#5",
		Secret:     true,
	}

	uc := &DiffUseCase{Strategy: strategy, Store: store}

	output, err := uc.Execute(t.Context(), DiffInput{})
	require.NoError(t, err)
	require.Len(t, output.Entries, 1)
	assert.True(t, output.Entries[0].Secret, "a secret fetch result flags the diff entry secret")
}

func TestDiffUseCase_Execute_CreateDiff(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/new"}, staging.Entry{
		Operation:   staging.OperationCreate,
		Value:       new("new-value"),
		Description: new("new param"),
		StagedAt:    time.Now(),
	}))

	strategy := newMockDiffStrategy()
	strategy.fetchErrors["/app/new"] = errors.New("not found")

	uc := &DiffUseCase{
		Strategy: strategy,
		Store:    store,
	}

	output, err := uc.Execute(t.Context(), DiffInput{})
	require.NoError(t, err)
	require.Len(t, output.Entries, 1)

	entry := output.Entries[0]
	assert.Equal(t, DiffEntryCreate, entry.Type)
	assert.Equal(t, "new-value", entry.StagedValue)
	assert.Equal(t, "new param", *entry.Description)
	assert.False(t, entry.Secret, "a plaintext param create staged diff is not secret")
}

// TestDiffUseCase_Execute_CreateDiff_SecretFromValueType pins that a staged
// SecureString-param CREATE flags the diff entry secret from its staged value
// type — a create has no remote to fetch, so the Secret flag must come from the
// staged ValueType rather than a fetch result (#719).
func TestDiffUseCase_Execute_CreateDiff_SecretFromValueType(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/secret"}, staging.Entry{
		Operation: staging.OperationCreate,
		Value:     new("new-secret"),
		ValueType: domain.ValueTypeSecret,
		StagedAt:  time.Now(),
	}))

	strategy := newMockDiffStrategy()
	strategy.fetchErrors["/app/secret"] = provider.ErrNotFound

	uc := &DiffUseCase{Strategy: strategy, Store: store}

	output, err := uc.Execute(t.Context(), DiffInput{})
	require.NoError(t, err)
	require.Len(t, output.Entries, 1)

	entry := output.Entries[0]
	assert.Equal(t, DiffEntryCreate, entry.Type)
	assert.Equal(t, "new-secret", entry.StagedValue)
	assert.True(t, entry.Secret, "a SecureString param create flags the diff entry secret from its staged value type")
}

func TestDiffUseCase_Execute_DeleteDiff(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/delete"}, staging.Entry{
		Operation: staging.OperationDelete,
		StagedAt:  time.Now(),
	}))

	strategy := newMockDiffStrategy()
	strategy.fetchResults["/app/delete"] = &staging.FetchResult{
		Value:      "existing-value",
		Identifier: "#10",
	}

	uc := &DiffUseCase{
		Strategy: strategy,
		Store:    store,
	}

	output, err := uc.Execute(t.Context(), DiffInput{})
	require.NoError(t, err)
	require.Len(t, output.Entries, 1)

	entry := output.Entries[0]
	assert.Equal(t, DiffEntryNormal, entry.Type)
	assert.Equal(t, staging.OperationDelete, entry.Operation)
	assert.Equal(t, "existing-value", entry.RemoteValue)
	assert.Empty(t, entry.StagedValue) // Delete has no staged value
}

func TestDiffUseCase_Execute_AutoUnstage_Identical(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/same"}, staging.Entry{
		Operation: staging.OperationUpdate,
		Value:     new("same-value"),
		StagedAt:  time.Now(),
	}))

	strategy := newMockDiffStrategy()
	strategy.fetchResults["/app/same"] = &staging.FetchResult{
		Value:      "same-value", // Same as staged
		Identifier: "#1",
	}

	uc := &DiffUseCase{
		Strategy: strategy,
		Store:    store,
	}

	output, err := uc.Execute(t.Context(), DiffInput{})
	require.NoError(t, err)
	require.Len(t, output.Entries, 1)

	entry := output.Entries[0]
	assert.Equal(t, DiffEntryAutoUnstaged, entry.Type)
	assert.Contains(t, entry.Warning, "identical")

	// Verify auto-unstaged
	_, err = store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/same", Namespace: ""})
	assert.ErrorIs(t, err, staging.ErrNotStaged)
}

func TestDiffUseCase_Execute_AutoUnstage_AlreadyDeleted(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/gone"}, staging.Entry{
		Operation: staging.OperationDelete,
		StagedAt:  time.Now(),
	}))

	strategy := newMockDiffStrategy()
	strategy.fetchErrors["/app/gone"] = fmt.Errorf("%w: not found", provider.ErrNotFound)

	uc := &DiffUseCase{
		Strategy: strategy,
		Store:    store,
	}

	output, err := uc.Execute(t.Context(), DiffInput{})
	require.NoError(t, err)
	require.Len(t, output.Entries, 1)

	entry := output.Entries[0]
	assert.Equal(t, DiffEntryAutoUnstaged, entry.Type)
	assert.Contains(t, entry.Warning, "already deleted")
}

// TestDiffUseCase_Execute_DeleteEmptyRemoteNotUnstaged verifies a staged delete
// of a resource whose remote value is the empty string is NOT auto-unstaged by
// the identical-value shortcut (#323).
func TestDiffUseCase_Execute_DeleteEmptyRemoteNotUnstaged(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/empty"}, staging.Entry{
		Operation: staging.OperationDelete,
		StagedAt:  time.Now(),
	}))

	strategy := newMockDiffStrategy()
	// The remote value is the empty string (legal in App Config / Key Vault /
	// Google Cloud); the staged-delete value is also "" — but a delete must not
	// be cancelled just because both are empty.
	strategy.fetchResults["/app/empty"] = &staging.FetchResult{Value: "", Identifier: "#1"}

	uc := &DiffUseCase{Strategy: strategy, Store: store}

	output, err := uc.Execute(t.Context(), DiffInput{})
	require.NoError(t, err)
	require.Len(t, output.Entries, 1)
	assert.NotEqual(t, DiffEntryAutoUnstaged, output.Entries[0].Type)
	assert.Equal(t, staging.OperationDelete, output.Entries[0].Operation)

	// The staged deletion must survive `stage diff`.
	_, err = store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/empty", Namespace: ""})
	require.NoError(t, err)
}

// TestDiffUseCase_Execute_UnstageError verifies the auto-unstage branches surface
// a store write failure instead of reporting the entry as auto-unstaged while it
// is in fact still staged (#447).
func TestDiffUseCase_Execute_UnstageError(t *testing.T) {
	t.Parallel()

	t.Run("identical value", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/same"}, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     new("same-value"),
			StagedAt:  time.Now(),
		}))
		store.UnstageEntryErr = errors.New("keychain locked")

		strategy := newMockDiffStrategy()
		strategy.fetchResults["/app/same"] = &staging.FetchResult{Value: "same-value", Identifier: "#1"}

		uc := &DiffUseCase{Strategy: strategy, Store: store}

		_, err := uc.Execute(t.Context(), DiffInput{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to unstage /app/same")
		assert.Contains(t, err.Error(), "keychain locked")
	})

	t.Run("update no longer exists", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/gone"}, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     new("v"),
			StagedAt:  time.Now(),
		}))
		store.UnstageEntryErr = errors.New("disk full")

		strategy := newMockDiffStrategy()
		strategy.fetchErrors["/app/gone"] = fmt.Errorf("%w: not found", provider.ErrNotFound)

		uc := &DiffUseCase{Strategy: strategy, Store: store}

		_, err := uc.Execute(t.Context(), DiffInput{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to unstage /app/gone")
		assert.Contains(t, err.Error(), "disk full")
	})
}

func TestDiffUseCase_Execute_FilterByName(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/one"}, staging.Entry{
		Operation: staging.OperationUpdate,
		Value:     new("one"),
		StagedAt:  time.Now(),
	}))
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/two"}, staging.Entry{
		Operation: staging.OperationUpdate,
		Value:     new("two"),
		StagedAt:  time.Now(),
	}))

	uc := &DiffUseCase{
		Strategy: newMockDiffStrategy(),
		Store:    store,
	}

	output, err := uc.Execute(t.Context(), DiffInput{Name: "/app/one"})
	require.NoError(t, err)
	require.Len(t, output.Entries, 1)
	assert.Equal(t, "/app/one", output.Entries[0].Name)
}

func TestDiffUseCase_Execute_FilterByName_NotStaged(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	uc := &DiffUseCase{
		Strategy: newMockDiffStrategy(),
		Store:    store,
	}

	output, err := uc.Execute(t.Context(), DiffInput{Name: "/app/not-staged"})
	require.NoError(t, err)
	require.Len(t, output.Entries, 1)
	assert.Equal(t, DiffEntryWarning, output.Entries[0].Type)
	assert.Contains(t, output.Entries[0].Warning, "not staged")
}

func TestDiffUseCase_Execute_AutoUnstage_UpdateNoLongerExists(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	// Stage an update for something that no longer exists
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/gone"}, staging.Entry{
		Operation: staging.OperationUpdate,
		Value:     new("update-value"),
		StagedAt:  time.Now(),
	}))

	strategy := newMockDiffStrategy()
	strategy.fetchErrors["/app/gone"] = fmt.Errorf("%w: not found", provider.ErrNotFound)

	uc := &DiffUseCase{
		Strategy: strategy,
		Store:    store,
	}

	output, err := uc.Execute(t.Context(), DiffInput{})
	require.NoError(t, err)
	require.Len(t, output.Entries, 1)

	entry := output.Entries[0]
	assert.Equal(t, DiffEntryAutoUnstaged, entry.Type)
	assert.Contains(t, entry.Warning, "no longer exists")

	// Verify auto-unstaged
	_, err = store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/gone", Namespace: ""})
	assert.ErrorIs(t, err, staging.ErrNotStaged)
}

// TestDiffUseCase_Execute_KeepStagedOnTransientError verifies a non-not-found
// fetch error does NOT auto-unstage a staged delete/update (#321).
func TestDiffUseCase_Execute_KeepStagedOnTransientError(t *testing.T) {
	t.Parallel()

	for _, op := range []staging.Operation{staging.OperationDelete, staging.OperationUpdate} {
		t.Run(string(op), func(t *testing.T) {
			t.Parallel()

			store := testutil.NewMockStore()

			entry := staging.Entry{Operation: op, StagedAt: time.Now()}
			if op == staging.OperationUpdate {
				entry.Value = new("v")
			}

			require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/x"}, entry))

			strategy := newMockDiffStrategy()
			strategy.fetchErrors["/app/x"] = errors.New("throttled")

			uc := &DiffUseCase{Strategy: strategy, Store: store}

			output, err := uc.Execute(t.Context(), DiffInput{})
			require.NoError(t, err)
			require.Len(t, output.Entries, 1)
			assert.Equal(t, DiffEntryWarning, output.Entries[0].Type)

			// Must remain staged.
			_, err = store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/x", Namespace: ""})
			require.NoError(t, err)
		})
	}
}

func TestDiffUseCase_Execute_ListError(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	store.ListEntriesErr = errors.New("list error")

	uc := &DiffUseCase{
		Strategy: newMockDiffStrategy(),
		Store:    store,
	}

	_, err := uc.Execute(t.Context(), DiffInput{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "list error")
}

func TestDiffUseCase_Execute_GetError(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	// The name-filtered diff lists entries (keyed by the (name, namespace)
	// composite) and filters by the decoded bare name, so a list error surfaces.
	store.ListEntriesErr = errors.New("get error")

	uc := &DiffUseCase{
		Strategy: newMockDiffStrategy(),
		Store:    store,
	}

	_, err := uc.Execute(t.Context(), DiffInput{Name: "/app/config"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "get error")
}

func TestDiffUseCase_Execute_GetTagError(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	// The name-filtered diff also lists tags, so a list-tags error surfaces.
	store.ListTagsErr = errors.New("get tag error")

	uc := &DiffUseCase{
		Strategy: newMockDiffStrategy(),
		Store:    store,
	}

	_, err := uc.Execute(t.Context(), DiffInput{Name: "/app/config"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "get tag error")
}

func TestDiffUseCase_Execute_ListTagsError(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	store.ListTagsErr = errors.New("list tags error")

	uc := &DiffUseCase{
		Strategy: newMockDiffStrategy(),
		Store:    store,
	}

	_, err := uc.Execute(t.Context(), DiffInput{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "list tags error")
}

func TestDiffUseCase_Execute_UnknownOperation(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	// Stage an entry with an unknown operation (edge case)
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/unknown"}, staging.Entry{
		Operation: staging.Operation("unknown"),
		Value:     new("value"),
		StagedAt:  time.Now(),
	}))

	strategy := newMockDiffStrategy()
	strategy.fetchErrors["/app/unknown"] = errors.New("fetch error")

	uc := &DiffUseCase{
		Strategy: strategy,
		Store:    store,
	}

	output, err := uc.Execute(t.Context(), DiffInput{})
	require.NoError(t, err)
	require.Len(t, output.Entries, 1)
	assert.Equal(t, DiffEntryWarning, output.Entries[0].Type)
	assert.Contains(t, output.Entries[0].Warning, "fetch error")
}

func TestDiffUseCase_Execute_FilterByName_EntryExistsTagNil(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	// Stage only an entry, no tag
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/entry-only"}, staging.Entry{
		Operation: staging.OperationUpdate,
		Value:     new("value"),
		StagedAt:  time.Now(),
	}))

	uc := &DiffUseCase{
		Strategy: newMockDiffStrategy(),
		Store:    store,
	}

	output, err := uc.Execute(t.Context(), DiffInput{Name: "/app/entry-only"})
	require.NoError(t, err)
	require.Len(t, output.Entries, 1)
	assert.Equal(t, "/app/entry-only", output.Entries[0].Name)
	assert.Empty(t, output.TagEntries) // No tag entries
}

func TestDiffUseCase_Execute_FilterByName_TagExistsEntryNil(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	// Stage only a tag, no entry
	require.NoError(t, store.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/tag-only"}, staging.TagEntry{
		Add:      map[string]string{"env": "prod"},
		StagedAt: time.Now(),
	}))

	uc := &DiffUseCase{
		Strategy: newMockDiffStrategy(),
		Store:    store,
	}

	output, err := uc.Execute(t.Context(), DiffInput{Name: "/app/tag-only"})
	require.NoError(t, err)
	assert.Empty(t, output.Entries) // No entries
	require.Len(t, output.TagEntries, 1)
	assert.Equal(t, "/app/tag-only", output.TagEntries[0].Name)
	assert.Equal(t, "prod", output.TagEntries[0].Add["env"])
}

func TestDiffUseCase_Execute_WithTagEntriesProcessing(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	removeKeys := map[string]struct{}{"old-key": {}}
	require.NoError(t, store.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.TagEntry{
		Add:      map[string]string{"env": "prod", "team": "backend"},
		Remove:   removeKeys,
		StagedAt: time.Now(),
	}))

	uc := &DiffUseCase{
		Strategy: newMockDiffStrategy(),
		Store:    store,
	}

	output, err := uc.Execute(t.Context(), DiffInput{})
	require.NoError(t, err)
	require.Len(t, output.TagEntries, 1)

	tagEntry := output.TagEntries[0]
	assert.Equal(t, "/app/config", tagEntry.Name)
	assert.Equal(t, "prod", tagEntry.Add["env"])
	assert.Equal(t, "backend", tagEntry.Add["team"])
	_, hasOldKey := tagEntry.Remove["old-key"]
	assert.True(t, hasOldKey)
}

// TestDiffUseCase_Execute_PerNamespaceResolver covers the App Configuration
// diff path (#431): each staged entry is diffed against the strategy resolved
// for its own namespace, and the namespace is carried on the diff result.
func TestDiffUseCase_Execute_PerNamespaceResolver(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "app/k", Namespace: "dev"}, staging.Entry{
		Operation: staging.OperationUpdate, Value: new("dev-staged"), StagedAt: time.Now(),
	}))
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "app/k", Namespace: "prd"}, staging.Entry{
		Operation: staging.OperationUpdate, Value: new("prd-staged"), StagedAt: time.Now(),
	}))

	// A distinct strategy per namespace, each returning a namespace-specific
	// remote value — proving the diff read is scoped to the entry's namespace.
	stratFor := func(namespace string) staging.DiffStrategy {
		s := newMockDiffStrategy()
		s.fetchResults["app/k"] = &staging.FetchResult{Value: namespace + "-remote"}

		return s
	}

	uc := &DiffUseCase{
		Strategy: newMockDiffStrategy(),
		Store:    store,
		StrategyFor: func(namespace string) (staging.DiffStrategy, error) {
			return stratFor(namespace), nil
		},
	}

	output, err := uc.Execute(t.Context(), DiffInput{})
	require.NoError(t, err)
	require.Len(t, output.Entries, 2)

	byNamespace := map[string]DiffEntry{}
	for _, e := range output.Entries {
		byNamespace[e.Namespace] = e
	}

	require.Contains(t, byNamespace, "dev")
	require.Contains(t, byNamespace, "prd")
	assert.Equal(t, "dev-remote", byNamespace["dev"].RemoteValue)
	assert.Equal(t, "prd-remote", byNamespace["prd"].RemoteValue)
	assert.Equal(t, "dev-staged", byNamespace["dev"].StagedValue)
}

// TestDiffUseCase_Execute_AutoUnstage_VanishedRemoteDiscardsTags covers #997: a
// staged Update (or Delete) whose remote no longer exists is auto-unstaged
// together with its staged tag changes, which would otherwise fail the tag
// apply on every later apply. The discarded tags get no diff row. Tags of a
// remote that still exists are untouched.
func TestDiffUseCase_Execute_AutoUnstage_VanishedRemoteDiscardsTags(t *testing.T) {
	t.Parallel()

	for _, op := range []staging.Operation{staging.OperationUpdate, staging.OperationDelete} {
		t.Run(string(op), func(t *testing.T) {
			t.Parallel()

			gone := staging.EntryKey{Name: "/app/gone"}
			kept := staging.EntryKey{Name: "/app/kept"}
			store := testutil.NewMockStore()

			entry := staging.Entry{Operation: op, StagedAt: time.Now()}
			if op == staging.OperationUpdate {
				entry.Value = new("update-value")
			}
			require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, gone, entry))

			for _, key := range []staging.EntryKey{gone, kept} {
				require.NoError(t, store.StageTag(t.Context(), staging.ServiceParam, key, staging.TagEntry{
					Add:      map[string]string{"env": "prod"},
					StagedAt: time.Now(),
				}))
			}

			strategy := newMockDiffStrategy()
			strategy.fetchErrors[gone.Name] = fmt.Errorf("%w: not found", provider.ErrNotFound)

			uc := &DiffUseCase{Strategy: strategy, Store: store}

			output, err := uc.Execute(t.Context(), DiffInput{})
			require.NoError(t, err)
			require.Len(t, output.Entries, 1)
			assert.Equal(t, DiffEntryAutoUnstaged, output.Entries[0].Type)
			assert.Contains(t, output.Entries[0].Warning, "; its staged tag changes were discarded")

			// Only the surviving resource's tags are shown and still staged.
			require.Len(t, output.TagEntries, 1)
			assert.Equal(t, kept.Name, output.TagEntries[0].Name)

			_, err = store.GetTag(t.Context(), staging.ServiceParam, gone)
			require.ErrorIs(t, err, staging.ErrNotStaged)

			_, err = store.GetTag(t.Context(), staging.ServiceParam, kept)
			require.NoError(t, err)
		})
	}
}

// TestDiffUseCase_Execute_AutoUnstage_VanishedRemoteKeepsOtherNamespaceTags:
// discarding the tags of a vanished App Configuration setting leaves the tags
// of the same name staged under another namespace.
func TestDiffUseCase_Execute_AutoUnstage_VanishedRemoteKeepsOtherNamespaceTags(t *testing.T) {
	t.Parallel()

	gone := staging.EntryKey{Name: "app/db", Namespace: "dev"}
	kept := staging.EntryKey{Name: "app/db", Namespace: "prd"}
	store := testutil.NewMockStore()
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, gone, staging.Entry{
		Operation: staging.OperationUpdate, Value: new("v"), StagedAt: time.Now(),
	}))

	for _, key := range []staging.EntryKey{gone, kept} {
		require.NoError(t, store.StageTag(t.Context(), staging.ServiceParam, key, staging.TagEntry{
			Add: map[string]string{"env": key.Namespace}, StagedAt: time.Now(),
		}))
	}

	devStrategy := newMockDiffStrategy()
	devStrategy.fetchErrors[gone.Name] = fmt.Errorf("%w: not found", provider.ErrNotFound)

	uc := &DiffUseCase{
		Strategy: newMockDiffStrategy(),
		Store:    store,
		StrategyFor: func(namespace string) (staging.DiffStrategy, error) {
			if namespace == gone.Namespace {
				return devStrategy, nil
			}

			return newMockDiffStrategy(), nil
		},
	}

	output, err := uc.Execute(t.Context(), DiffInput{})
	require.NoError(t, err)
	require.Len(t, output.TagEntries, 1)
	assert.Equal(t, kept.Namespace, output.TagEntries[0].Namespace)

	_, err = store.GetTag(t.Context(), staging.ServiceParam, gone)
	require.ErrorIs(t, err, staging.ErrNotStaged)

	_, err = store.GetTag(t.Context(), staging.ServiceParam, kept)
	require.NoError(t, err)
}

// TestDiffUseCase_Execute_TagOnlyVanishedRemoteDiscardsTags pins #1055: a key
// with only staged tag changes (no entry) whose remote is not found has its
// tag changes discarded and shows an auto-unstaged row. A remote that exists,
// or a probe that fails for another reason, keeps the tags staged and shown.
func TestDiffUseCase_Execute_TagOnlyVanishedRemoteDiscardsTags(t *testing.T) {
	t.Parallel()

	gone := staging.EntryKey{Name: "/app/gone"}
	kept := staging.EntryKey{Name: "/app/kept"}
	flaky := staging.EntryKey{Name: "/app/flaky"}
	store := testutil.NewMockStore()

	for _, key := range []staging.EntryKey{gone, kept, flaky} {
		require.NoError(t, store.StageTag(t.Context(), staging.ServiceParam, key, staging.TagEntry{
			Add:      map[string]string{"env": "prod"},
			Remove:   maputil.NewSet("old"),
			StagedAt: time.Now(),
		}))
	}

	strategy := newMockDiffStrategy()
	strategy.fetchErrors[gone.Name] = fmt.Errorf("%w: not found", provider.ErrNotFound)
	strategy.fetchErrors[flaky.Name] = errors.New("throttled")

	uc := &DiffUseCase{Strategy: strategy, Store: store}

	output, err := uc.Execute(t.Context(), DiffInput{})
	require.NoError(t, err)

	require.Len(t, output.Entries, 1)
	assert.Equal(t, gone.Name, output.Entries[0].Name)
	assert.Equal(t, DiffEntryAutoUnstaged, output.Entries[0].Type)
	assert.Contains(t, output.Entries[0].Warning, "no longer exists")
	assert.Contains(t, output.Entries[0].Warning, "; its staged tag changes were discarded")

	names := lo.Map(output.TagEntries, func(e DiffTagEntry, _ int) string { return e.Name })
	assert.ElementsMatch(t, []string{kept.Name, flaky.Name}, names)

	_, err = store.GetTag(t.Context(), staging.ServiceParam, gone)
	require.ErrorIs(t, err, staging.ErrNotStaged)

	for _, key := range []staging.EntryKey{kept, flaky} {
		_, err = store.GetTag(t.Context(), staging.ServiceParam, key)
		require.NoError(t, err, key.Name)
	}
}

// TestDiffUseCase_Execute_TagOnlyVanishedRemoteKeepsOtherNamespaceTags: for App
// Configuration the probe runs under the key's own namespace, so a setting gone
// under one namespace leaves the same name's tags under another staged.
func TestDiffUseCase_Execute_TagOnlyVanishedRemoteKeepsOtherNamespaceTags(t *testing.T) {
	t.Parallel()

	gone := staging.EntryKey{Name: "app/db", Namespace: "dev"}
	kept := staging.EntryKey{Name: "app/db", Namespace: "prd"}
	store := testutil.NewMockStore()

	for _, key := range []staging.EntryKey{gone, kept} {
		require.NoError(t, store.StageTag(t.Context(), staging.ServiceParam, key, staging.TagEntry{
			Add: map[string]string{"env": key.Namespace}, StagedAt: time.Now(),
		}))
	}

	devStrategy := newMockDiffStrategy()
	devStrategy.fetchErrors[gone.Name] = fmt.Errorf("%w: not found", provider.ErrNotFound)

	uc := &DiffUseCase{
		Strategy: newMockDiffStrategy(),
		Store:    store,
		StrategyFor: func(namespace string) (staging.DiffStrategy, error) {
			if namespace == gone.Namespace {
				return devStrategy, nil
			}

			return newMockDiffStrategy(), nil
		},
	}

	output, err := uc.Execute(t.Context(), DiffInput{})
	require.NoError(t, err)
	require.Len(t, output.Entries, 1)
	assert.Equal(t, gone.Namespace, output.Entries[0].Namespace)
	require.Len(t, output.TagEntries, 1)
	assert.Equal(t, kept.Namespace, output.TagEntries[0].Namespace)

	_, err = store.GetTag(t.Context(), staging.ServiceParam, gone)
	require.ErrorIs(t, err, staging.ErrNotStaged)

	_, err = store.GetTag(t.Context(), staging.ServiceParam, kept)
	require.NoError(t, err)
}

// TestDiffUseCase_Execute_TagOnlyProbeErrors: a strategy that cannot be
// resolved for a tag-only key, or a failed unstage of a vanished key's tags,
// fails the diff instead of reporting tags as discarded.
func TestDiffUseCase_Execute_TagOnlyProbeErrors(t *testing.T) {
	t.Parallel()

	key := staging.EntryKey{Name: "/app/gone"}

	newStore := func(t *testing.T) *testutil.MockStore {
		t.Helper()

		store := testutil.NewMockStore()
		require.NoError(t, store.StageTag(t.Context(), staging.ServiceParam, key, staging.TagEntry{
			Add: map[string]string{"env": "prod"}, StagedAt: time.Now(),
		}))

		return store
	}

	t.Run("strategy", func(t *testing.T) {
		t.Parallel()

		uc := &DiffUseCase{
			Strategy: newMockDiffStrategy(),
			Store:    newStore(t),
			StrategyFor: func(string) (staging.DiffStrategy, error) {
				return nil, errors.New("no strategy")
			},
		}

		_, err := uc.Execute(t.Context(), DiffInput{})
		require.ErrorContains(t, err, "no strategy")
	})

	t.Run("unstage", func(t *testing.T) {
		t.Parallel()

		store := newStore(t)
		store.UnstageTagErr = errors.New("disk full")

		strategy := newMockDiffStrategy()
		strategy.fetchErrors[key.Name] = fmt.Errorf("%w: not found", provider.ErrNotFound)

		uc := &DiffUseCase{Strategy: strategy, Store: store}

		_, err := uc.Execute(t.Context(), DiffInput{})
		require.ErrorContains(t, err, "failed to unstage tags of /app/gone")
	})
}

func TestDiffUseCase_Execute_ShowsRemovedTagValue(t *testing.T) {
	t.Parallel()

	const name = "/app/config"

	store := testutil.NewMockStore()
	store.AddTag(staging.ServiceParam, staging.EntryKey{Name: name}, staging.TagEntry{Remove: maputil.NewSet("env", "gone")})

	strategy := newMockDiffStrategy()
	strategy.fetchResults[name] = &staging.FetchResult{Value: "v"}
	strategy.fetchTagResults = map[string]map[string]string{name: {"env": "prod"}}

	output, err := (&DiffUseCase{Strategy: strategy, Store: store}).Execute(t.Context(), DiffInput{})
	require.NoError(t, err)
	require.Len(t, output.TagEntries, 1)
	assert.Equal(t, map[string]string{"env": "prod", "gone": ""}, output.TagEntries[0].Remove)
}

func TestDiffUseCase_Execute_RemoteLabel(t *testing.T) {
	t.Parallel()

	const name = "/app/config"

	for label, want := range map[string]string{
		"":    "identical to Parameter Store current",
		"AWS": "identical to AWS current",
	} {
		store := testutil.NewMockStore()
		doublesStageEntry(t, store, staging.ServiceParam, name, "same")

		strategy := newMockDiffStrategy()
		strategy.fetchResults[name] = &staging.FetchResult{Value: "same"}

		output, err := (&DiffUseCase{Strategy: strategy, Store: store, RemoteLabel: label}).Execute(t.Context(), DiffInput{})
		require.NoError(t, err)
		require.Len(t, output.Entries, 1)
		assert.Equal(t, want, output.Entries[0].Warning)
	}
}

// TestDiffUseCase_Execute_TagBaseError checks that a taken-back Create reports it when
// its tags cannot get their base: they would skip the conflict check on apply.
func TestDiffUseCase_Execute_TagBaseError(t *testing.T) {
	t.Parallel()

	key := staging.EntryKey{Name: "/app/config"}
	store := testutil.NewMockStore()
	store.AddEntry(staging.ServiceParam, key, staging.Entry{Operation: staging.OperationCreate, Value: new("same")})
	store.AddTag(staging.ServiceParam, key, staging.TagEntry{Add: map[string]string{"env": "dev"}})
	store.StageTagErr = errors.New("disk full")

	strategy := newMockDiffStrategy()
	strategy.fetchResults[key.Name] = &staging.FetchResult{Value: "same", LastModified: time.Now()}

	_, err := (&DiffUseCase{Strategy: strategy, Store: store}).Execute(t.Context(), DiffInput{})
	require.ErrorIs(t, err, store.StageTagErr)

	// The entry stays, so the next diff gives the tags their base (#1172).
	_, err = store.GetEntry(t.Context(), staging.ServiceParam, key)
	require.NoError(t, err)
}
