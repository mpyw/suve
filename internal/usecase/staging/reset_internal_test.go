// White-box tests of reset.go.
//declscope:namespace reset

package staging

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mpyw/suve/internal/staging"
	"github.com/mpyw/suve/internal/staging/store/testutil"
)

const resetTestCurrentValue = "current-value"

type mockResetStrategy struct {
	*doublesMockParser

	fetchValue        string
	versionLabel      string
	fetchErr          error
	currentValue      string
	currentModified   time.Time
	fetchCurrentError error
}

func (m *mockResetStrategy) FetchVersion(_ context.Context, _ string) (string, string, error) {
	if m.fetchErr != nil {
		return "", "", m.fetchErr
	}

	return m.fetchValue, m.versionLabel, nil
}

func (m *mockResetStrategy) FetchCurrentValue(_ context.Context, _ string) (*staging.EditFetchResult, error) {
	if m.fetchCurrentError != nil {
		return nil, m.fetchCurrentError
	}

	return &staging.EditFetchResult{Value: m.currentValue, LastModified: m.currentModified}, nil
}

func newMockResetStrategy() *mockResetStrategy {
	return &mockResetStrategy{
		doublesMockParser: doublesNewMockParser(),
		fetchValue:        "version-value",
		versionLabel:      "#3",
		currentValue:      resetTestCurrentValue,
	}
}

func TestResetUseCase_Execute_Unstage(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
		Operation: staging.OperationUpdate,
		Value:     new("value"),
		StagedAt:  time.Now(),
	}))

	uc := &ResetUseCase{
		Parser: doublesNewMockParser(),
		Store:  store,
	}

	output, err := uc.Execute(t.Context(), ResetInput{
		Spec: "/app/config",
	})
	require.NoError(t, err)
	assert.Equal(t, ResetResultUnstaged, output.Type)
	assert.Equal(t, "/app/config", output.Name)

	// Verify unstaged
	_, err = store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config", Namespace: ""})
	assert.ErrorIs(t, err, staging.ErrNotStaged)
}

func TestResetUseCase_Execute_NotStaged(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	uc := &ResetUseCase{
		Parser: doublesNewMockParser(),
		Store:  store,
	}

	output, err := uc.Execute(t.Context(), ResetInput{
		Spec: "/app/not-staged",
	})
	require.NoError(t, err)
	assert.Equal(t, ResetResultNotStaged, output.Type)
}

// TestResetUseCase_Execute_UnstageTagOnly guards #522: named reset of an item
// whose value is not staged but which carries a staged tag-only change must
// cancel that tag change and report it, not misreport "not staged" while the
// TagEntry silently survives to apply.
func TestResetUseCase_Execute_UnstageTagOnly(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	key := staging.EntryKey{Name: "/app/config"}
	// Only a tag change is staged; the entry value itself stays NotStaged.
	require.NoError(t, store.StageTag(t.Context(), staging.ServiceParam, key, staging.TagEntry{
		Add:      map[string]string{"env": "prod"},
		StagedAt: time.Now(),
	}))

	uc := &ResetUseCase{
		Parser: doublesNewMockParser(),
		Store:  store,
	}

	output, err := uc.Execute(t.Context(), ResetInput{
		Spec: "/app/config",
	})
	require.NoError(t, err)
	assert.Equal(t, ResetResultUnstagedTag, output.Type)
	assert.Equal(t, "/app/config", output.Name)

	// The staged tag change must be gone.
	_, err = store.GetTag(t.Context(), staging.ServiceParam, key)
	assert.ErrorIs(t, err, staging.ErrNotStaged)
}

// An entry with an operation that suve does not know can always be dropped.
func TestResetUseCase_Execute_UnstageUnknownOperation(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	key := staging.EntryKey{Name: "/app/config"}
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, key, staging.Entry{Operation: "replace"}))

	uc := &ResetUseCase{Parser: doublesNewMockParser(), Store: store}

	output, err := uc.Execute(t.Context(), ResetInput{Spec: "/app/config"})
	require.NoError(t, err)
	assert.Equal(t, ResetResultUnstaged, output.Type)

	_, err = store.GetEntry(t.Context(), staging.ServiceParam, key)
	require.ErrorIs(t, err, staging.ErrNotStaged)
}

// TestResetUseCase_Execute_UnstageUpdate_DiscardsTags guards #1148: the reset said
// "Unstaged" and kept the tag change, which the next apply wrote.
func TestResetUseCase_Execute_UnstageUpdate_DiscardsTags(t *testing.T) {
	t.Parallel()

	for _, operation := range []staging.Operation{staging.OperationUpdate, staging.OperationDelete} {
		t.Run(string(operation), func(t *testing.T) {
			t.Parallel()

			store := testutil.NewMockStore()
			key := staging.EntryKey{Name: "/app/config"}
			entry := staging.Entry{Operation: operation, StagedAt: time.Now()}

			if operation == staging.OperationUpdate {
				entry.Value = new("value")
			}

			require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, key, entry))
			require.NoError(t, store.StageTag(t.Context(), staging.ServiceParam, key, staging.TagEntry{
				Add:      map[string]string{"env": "prod"},
				StagedAt: time.Now(),
			}))

			uc := &ResetUseCase{Parser: doublesNewMockParser(), Store: store}

			output, err := uc.Execute(t.Context(), ResetInput{Spec: "/app/config"})
			require.NoError(t, err)
			assert.Equal(t, ResetResultUnstaged, output.Type)

			_, err = store.GetEntry(t.Context(), staging.ServiceParam, key)
			require.ErrorIs(t, err, staging.ErrNotStaged)
			_, err = store.GetTag(t.Context(), staging.ServiceParam, key)
			require.ErrorIs(t, err, staging.ErrNotStaged)
		})
	}
}

func TestResetUseCase_Execute_UnstageCreate_DiscardsTags(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	// A CREATE was staged for a not-yet-existing resource, then tagged.
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/new"}, staging.Entry{
		Operation: staging.OperationCreate,
		Value:     new("value"),
		StagedAt:  time.Now(),
	}))
	require.NoError(t, store.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/new"}, staging.TagEntry{
		Add:      map[string]string{"env": "prod"},
		StagedAt: time.Now(),
	}))

	uc := &ResetUseCase{
		Parser: doublesNewMockParser(),
		Store:  store,
	}

	// Resetting the CREATE must discard the orphan tags too - the resource never
	// existed, so a tag-only change would wedge apply (#470).
	output, err := uc.Execute(t.Context(), ResetInput{
		Spec: "/app/new",
	})
	require.NoError(t, err)
	assert.Equal(t, ResetResultUnstaged, output.Type)

	// Both entry and tags must be gone.
	_, err = store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/new", Namespace: ""})
	require.ErrorIs(t, err, staging.ErrNotStaged)
	_, err = store.GetTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/new", Namespace: ""})
	assert.ErrorIs(t, err, staging.ErrNotStaged)
}

func TestResetUseCase_Execute_UnstageAll(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/one"}, staging.Entry{
		Operation: staging.OperationUpdate,
		Value:     new("one"),
		StagedAt:  time.Now(),
	}))
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/two"}, staging.Entry{
		Operation: staging.OperationCreate,
		Value:     new("two"),
		StagedAt:  time.Now(),
	}))

	uc := &ResetUseCase{
		Parser: doublesNewMockParser(),
		Store:  store,
	}

	output, err := uc.Execute(t.Context(), ResetInput{
		All: true,
	})
	require.NoError(t, err)
	assert.Equal(t, ResetResultUnstagedAll, output.Type)
	assert.Equal(t, 2, output.Count)

	// Verify all unstaged
	entries, err := store.ListEntries(t.Context(), staging.ServiceParam)
	require.NoError(t, err)
	assert.Empty(t, entries[staging.ServiceParam])
}

func TestResetUseCase_Execute_UnstageAll_Empty(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	uc := &ResetUseCase{
		Parser: doublesNewMockParser(),
		Store:  store,
	}

	output, err := uc.Execute(t.Context(), ResetInput{
		All: true,
	})
	require.NoError(t, err)
	assert.Equal(t, ResetResultNothingStaged, output.Type)
}

func TestResetUseCase_Execute_Restore(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	parser := &resetMockParserWithVersion{
		doublesMockParser: doublesNewMockParser(),
		hasVersion:        true,
	}

	uc := &ResetUseCase{
		Parser:  parser,
		Fetcher: newMockResetStrategy(),
		Store:   store,
	}

	output, err := uc.Execute(t.Context(), ResetInput{
		Spec: "/app/config#3",
	})
	require.NoError(t, err)
	assert.Equal(t, ResetResultRestored, output.Type)
	assert.Equal(t, "#3", output.VersionLabel)

	// Verify staged
	entry, err := store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config#3", Namespace: ""})
	require.NoError(t, err)
	assert.Equal(t, staging.OperationUpdate, entry.Operation)
	assert.Equal(t, "version-value", lo.FromPtr(entry.Value))
}

func TestResetUseCase_Execute_Restore_NoFetcher(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	parser := &resetMockParserWithVersion{
		doublesMockParser: doublesNewMockParser(),
		hasVersion:        true,
	}

	uc := &ResetUseCase{
		Parser: parser,
		Store:  store,
		// No Fetcher
	}

	_, err := uc.Execute(t.Context(), ResetInput{
		Spec: "/app/config#3",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reset strategy required")
}

func TestResetUseCase_Execute_Restore_FetchError(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	parser := &resetMockParserWithVersion{
		doublesMockParser: doublesNewMockParser(),
		hasVersion:        true,
	}
	fetcher := newMockResetStrategy()
	fetcher.fetchErr = errors.New("version not found")

	uc := &ResetUseCase{
		Parser:  parser,
		Fetcher: fetcher,
		Store:   store,
	}

	_, err := uc.Execute(t.Context(), ResetInput{
		Spec: "/app/config#999",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "version not found")
}

type resetMockParserWithVersion struct {
	*doublesMockParser

	hasVersion bool
}

func (m *resetMockParserWithVersion) ParseSpec(input string) (string, bool, error) {
	return input, m.hasVersion, nil
}

func TestResetUseCase_Execute_ParseError(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	parser := &resetMockParserWithParseSpecErr{
		doublesMockParser: doublesNewMockParser(),
		parseErr:          errors.New("parse error"),
	}

	uc := &ResetUseCase{
		Parser: parser,
		Store:  store,
	}

	_, err := uc.Execute(t.Context(), ResetInput{
		Spec: "invalid",
	})
	assert.Error(t, err)
}

type resetMockParserWithParseSpecErr struct {
	*doublesMockParser

	parseErr error
}

func (m *resetMockParserWithParseSpecErr) ParseSpec(_ string) (string, bool, error) {
	return "", false, m.parseErr
}

func TestResetUseCase_Execute_ListError(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	store.ListEntriesErr = errors.New("list error")

	uc := &ResetUseCase{
		Parser: doublesNewMockParser(),
		Store:  store,
	}

	_, err := uc.Execute(t.Context(), ResetInput{All: true})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "list error")
}

func TestResetUseCase_Execute_UnstageAllError(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	store.AddEntry(staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
		Operation: staging.OperationUpdate,
	})

	store.UnstageAllErr = errors.New("unstage all error")

	uc := &ResetUseCase{
		Parser: doublesNewMockParser(),
		Store:  store,
	}

	_, err := uc.Execute(t.Context(), ResetInput{All: true})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unstage all error")
}

func TestResetUseCase_Execute_UnstageTagError(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	store.AddTag(staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.TagEntry{Add: map[string]string{"env": "prod"}})
	store.UnstageTagErr = errors.New("unstage tag error")

	uc := &ResetUseCase{
		Parser: doublesNewMockParser(),
		Store:  store,
	}

	_, err := uc.Execute(t.Context(), ResetInput{Spec: "/app/config"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unstage tag error")
}

func TestResetUseCase_Execute_UnstageError(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	store.AddEntry(staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
		Operation: staging.OperationUpdate,
	})

	store.UnstageEntryErr = errors.New("unstage error")

	uc := &ResetUseCase{
		Parser: doublesNewMockParser(),
		Store:  store,
	}

	_, err := uc.Execute(t.Context(), ResetInput{Spec: "/app/config"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unstage error")
}

func TestResetUseCase_Execute_RestoreStageError(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	store.StageEntryErr = errors.New("stage error")

	parser := &resetMockParserWithVersion{
		doublesMockParser: doublesNewMockParser(),
		hasVersion:        true,
	}

	uc := &ResetUseCase{
		Parser:  parser,
		Fetcher: newMockResetStrategy(),
		Store:   store,
	}

	_, err := uc.Execute(t.Context(), ResetInput{Spec: "/app/config#3"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "stage error")
}

func TestResetUseCase_Execute_RestoreSkipped_SameAsAWS(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	parser := &resetMockParserWithVersion{
		doublesMockParser: doublesNewMockParser(),
		hasVersion:        true,
	}

	// Fetcher returns value that matches current AWS
	fetcher := newMockResetStrategy()
	fetcher.fetchValue = resetTestCurrentValue
	fetcher.currentValue = resetTestCurrentValue // Same as fetched version
	fetcher.versionLabel = "#3"

	uc := &ResetUseCase{
		Parser:  parser,
		Fetcher: fetcher,
		Store:   store,
	}

	output, err := uc.Execute(t.Context(), ResetInput{
		Spec: "/app/config#3",
	})
	require.NoError(t, err)
	assert.Equal(t, ResetResultSkipped, output.Type)
	assert.Equal(t, "#3", output.VersionLabel)

	// Verify nothing was staged (auto-skipped)
	_, err = store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config#3", Namespace: ""})
	assert.ErrorIs(t, err, staging.ErrNotStaged)
}

func TestResetUseCase_Execute_RestoreNotSkipped_DifferentFromAWS(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	parser := &resetMockParserWithVersion{
		doublesMockParser: doublesNewMockParser(),
		hasVersion:        true,
	}

	// Fetcher returns value different from current AWS
	fetcher := newMockResetStrategy()
	fetcher.fetchValue = "old-version-value"
	fetcher.currentValue = resetTestCurrentValue // Different from fetched version
	fetcher.versionLabel = "#3"

	uc := &ResetUseCase{
		Parser:  parser,
		Fetcher: fetcher,
		Store:   store,
	}

	output, err := uc.Execute(t.Context(), ResetInput{
		Spec: "/app/config#3",
	})
	require.NoError(t, err)
	assert.Equal(t, ResetResultRestored, output.Type)
	assert.Equal(t, "#3", output.VersionLabel)

	// Verify entry was staged
	entry, err := store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config#3", Namespace: ""})
	require.NoError(t, err)
	assert.Equal(t, "old-version-value", lo.FromPtr(entry.Value))
}

func TestResetUseCase_Execute_RestoreFetchCurrentError(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	parser := &resetMockParserWithVersion{
		doublesMockParser: doublesNewMockParser(),
		hasVersion:        true,
	}

	fetcher := newMockResetStrategy()
	fetcher.fetchCurrentError = errors.New("aws error")

	uc := &ResetUseCase{
		Parser:  parser,
		Fetcher: fetcher,
		Store:   store,
	}

	_, err := uc.Execute(t.Context(), ResetInput{
		Spec: "/app/config#3",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "aws error")
}

func TestResetUseCase_Execute_UnstageAll_WithTags(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
		Operation: staging.OperationUpdate,
		Value:     new("value"),
		StagedAt:  time.Now(),
	}))
	require.NoError(t, store.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.TagEntry{
		Add:      map[string]string{"env": "prod"},
		StagedAt: time.Now(),
	}))

	uc := &ResetUseCase{
		Parser: doublesNewMockParser(),
		Store:  store,
	}

	output, err := uc.Execute(t.Context(), ResetInput{
		All: true,
	})
	require.NoError(t, err)
	assert.Equal(t, ResetResultUnstagedAll, output.Type)
	assert.Equal(t, 2, output.Count) // 1 entry + 1 tag

	// Verify all unstaged
	entries, err := store.ListEntries(t.Context(), staging.ServiceParam)
	require.NoError(t, err)
	assert.Empty(t, entries[staging.ServiceParam])

	tags, err := store.ListTags(t.Context(), staging.ServiceParam)
	require.NoError(t, err)
	assert.Empty(t, tags[staging.ServiceParam])
}

// stubApplyStrategy is a minimal ApplyStrategy that reports a fixed
// last-modified time, used to drive CheckEntryAndTagConflicts in the restore regression.
type resetStubApplyStrategy struct {
	lastModified time.Time
}

func (s *resetStubApplyStrategy) Service() staging.Service { return staging.ServiceParam }
func (s *resetStubApplyStrategy) ServiceName() string      { return "Test" }
func (s *resetStubApplyStrategy) ItemName() string         { return "item" }
func (s *resetStubApplyStrategy) HasDeleteOptions() bool   { return false }
func (s *resetStubApplyStrategy) Apply(context.Context, string, staging.Entry) error {
	return nil
}
func (s *resetStubApplyStrategy) ApplyTags(context.Context, string, staging.TagEntry) error {
	return nil
}
func (s *resetStubApplyStrategy) FetchLastModified(context.Context, string) (time.Time, error) {
	return s.lastModified, nil
}
func (s *resetStubApplyStrategy) FetchCurrentValue(context.Context, string) (*staging.EditFetchResult, error) {
	return &staging.EditFetchResult{LastModified: s.lastModified}, nil
}

// TestResetUseCase_Execute_Restore_AnchorsConflictBase guards against the
// silent lost-update regression (#546): restore must stage the Update with a
// non-nil BaseModifiedAt so a subsequent apply still detects out-of-band
// changes instead of overwriting them.
func TestResetUseCase_Execute_Restore_AnchorsConflictBase(t *testing.T) {
	t.Parallel()

	base := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)

	store := testutil.NewMockStore()
	parser := &resetMockParserWithVersion{
		doublesMockParser: doublesNewMockParser(),
		hasVersion:        true,
	}

	fetcher := newMockResetStrategy()
	fetcher.fetchValue = "old-version-value"
	fetcher.currentValue = resetTestCurrentValue // Different from fetched version -> staged
	fetcher.currentModified = base

	uc := &ResetUseCase{
		Parser:  parser,
		Fetcher: fetcher,
		Store:   store,
	}

	output, err := uc.Execute(t.Context(), ResetInput{Spec: "/app/config#3"})
	require.NoError(t, err)
	require.Equal(t, ResetResultRestored, output.Type)

	key := staging.EntryKey{Name: "/app/config#3"}
	entry, err := store.GetEntry(t.Context(), staging.ServiceParam, key)
	require.NoError(t, err)

	// The restored Update must carry the AWS base time for conflict detection.
	require.NotNil(t, entry.BaseModifiedAt)
	assert.Equal(t, base, *entry.BaseModifiedAt)

	// A far-future remote modification must now be flagged as a conflict.
	strategy := &resetStubApplyStrategy{lastModified: base.Add(24 * time.Hour)}
	conflicts, err := staging.CheckEntryAndTagConflicts(
		t.Context(),
		func(string) (staging.ApplyStrategy, error) { return strategy, nil },
		map[staging.EntryKey]staging.Entry{key: *entry},
		nil,
	)
	require.NoError(t, err)
	assert.Contains(t, conflicts, key)
}

// TestResetUseCase_Execute_Restore_PreservesExistingBase verifies restore keeps
// a conflict base established by a prior edit rather than dropping it (#546).
func TestResetUseCase_Execute_Restore_PreservesExistingBase(t *testing.T) {
	t.Parallel()

	priorBase := time.Date(2023, 6, 1, 0, 0, 0, 0, time.UTC)

	store := testutil.NewMockStore()
	key := staging.EntryKey{Name: "/app/config#3"}
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, key, staging.Entry{
		Operation:      staging.OperationUpdate,
		Value:          new("prior-edit"),
		StagedAt:       time.Now(),
		BaseModifiedAt: new(priorBase),
	}))

	parser := &resetMockParserWithVersion{
		doublesMockParser: doublesNewMockParser(),
		hasVersion:        true,
	}

	fetcher := newMockResetStrategy()
	fetcher.fetchValue = "old-version-value"
	fetcher.currentValue = resetTestCurrentValue
	fetcher.currentModified = time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)

	uc := &ResetUseCase{
		Parser:  parser,
		Fetcher: fetcher,
		Store:   store,
	}

	_, err := uc.Execute(t.Context(), ResetInput{Spec: "/app/config#3"})
	require.NoError(t, err)

	entry, err := store.GetEntry(t.Context(), staging.ServiceParam, key)
	require.NoError(t, err)
	require.NotNil(t, entry.BaseModifiedAt)
	// The prior edit's base survives the restore (not overwritten by AWS time).
	assert.Equal(t, priorBase, *entry.BaseModifiedAt)
}

func TestResetUseCase_Execute_ListTagsError(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	store.ListTagsErr = errors.New("list tags error")

	uc := &ResetUseCase{
		Parser: doublesNewMockParser(),
		Store:  store,
	}

	_, err := uc.Execute(t.Context(), ResetInput{All: true})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "list tags error")
}
