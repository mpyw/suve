package staging

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mpyw/suve/internal/staging"
	"github.com/mpyw/suve/internal/staging/store/testutil"
)

// cannedReader is a fake EnvelopeReader returning pre-seeded per-service states.
// A missing service returns an empty state with a nil error (mirroring an absent
// per-service file in the directory case). An optional err forces a read failure.
type importCannedReader struct {
	states map[staging.Service]*staging.State
	err    error
}

func (r *importCannedReader) ReadState(_ context.Context, svc staging.Service) (*staging.State, error) {
	if r.err != nil {
		return nil, r.err
	}

	if s, ok := r.states[svc]; ok {
		return s, nil
	}

	return staging.NewEmptyState(), nil
}

// sourceState builds a single-service state carrying one entry, for seeding a
// cannedReader.
func importSourceState(svc staging.Service, name, value string) *staging.State {
	s := staging.NewEmptyState()
	s.Entries[svc][staging.EntryKey{Name: name}] = staging.Entry{
		Operation: staging.OperationUpdate,
		Value:     new(value),
		StagedAt:  time.Now(),
	}

	return s
}

// reAnchorSourceState builds a ServiceParam state carrying one Update entry and
// one tag change, both anchored to foreignBase (the source scope's timeline), so
// a re-anchor test can assert the base is rewritten.
func importReAnchorSourceState(name string, foreignBase time.Time) *staging.State {
	s := staging.NewEmptyState()
	s.Entries[staging.ServiceParam][staging.EntryKey{Name: name}] = staging.Entry{
		Operation:      staging.OperationUpdate,
		Value:          new("v"),
		StagedAt:       time.Now(),
		BaseModifiedAt: new(foreignBase),
	}
	s.Tags[staging.ServiceParam][staging.EntryKey{Name: name}] = staging.TagEntry{
		Add:            map[string]string{"env": "prod"},
		StagedAt:       time.Now(),
		BaseModifiedAt: new(foreignBase),
	}

	return s
}

func TestImportUseCase_ReAnchor(t *testing.T) {
	t.Parallel()

	foreignBase := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	name := "/app/config"

	t.Run("cross-scope import re-bases BaseModifiedAt onto the target scope", func(t *testing.T) {
		t.Parallel()

		targetBase := time.Date(2024, 6, 1, 12, 0, 0, 0, time.UTC)

		reader := &importCannedReader{states: map[staging.Service]*staging.State{
			staging.ServiceParam: importReAnchorSourceState(name, foreignBase),
		}}
		working := testutil.NewMockStore()

		strategy := doublesNewMockApplyStrategy()
		strategy.lastModified[name] = targetBase

		usecase := &ImportUseCase{
			Source:  reader,
			Working: working,
			ReAnchor: func(_ staging.Service, _ string) (staging.ApplyStrategy, error) {
				return strategy, nil
			},
		}

		output, err := usecase.Execute(t.Context(), ImportInput{ReAnchor: true})
		require.NoError(t, err)
		assert.Empty(t, output.Warnings)

		entry, err := working.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: name})
		require.NoError(t, err)
		require.NotNil(t, entry.BaseModifiedAt)
		assert.Equal(t, targetBase, *entry.BaseModifiedAt)

		tag, err := working.GetTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: name})
		require.NoError(t, err)
		require.NotNil(t, tag.BaseModifiedAt)
		assert.Equal(t, targetBase, *tag.BaseModifiedAt)
	})

	t.Run("missing target resource leaves the item unanchored without a warning", func(t *testing.T) {
		t.Parallel()

		reader := &importCannedReader{states: map[staging.Service]*staging.State{
			staging.ServiceParam: importReAnchorSourceState(name, foreignBase),
		}}
		working := testutil.NewMockStore()

		strategy := doublesNewMockApplyStrategy()
		strategy.fetchModifiedErr = &staging.ResourceNotFoundError{}

		usecase := &ImportUseCase{
			Source:  reader,
			Working: working,
			ReAnchor: func(_ staging.Service, _ string) (staging.ApplyStrategy, error) {
				return strategy, nil
			},
		}

		output, err := usecase.Execute(t.Context(), ImportInput{ReAnchor: true})
		require.NoError(t, err)
		assert.Empty(t, output.Warnings)

		entry, err := working.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: name})
		require.NoError(t, err)
		assert.Nil(t, entry.BaseModifiedAt)
	})

	t.Run("fetch failure warns and leaves the item unanchored", func(t *testing.T) {
		t.Parallel()

		reader := &importCannedReader{states: map[staging.Service]*staging.State{
			staging.ServiceParam: importReAnchorSourceState(name, foreignBase),
		}}
		working := testutil.NewMockStore()

		strategy := doublesNewMockApplyStrategy()
		strategy.fetchModifiedErr = errors.New("network down")

		usecase := &ImportUseCase{
			Source:  reader,
			Working: working,
			ReAnchor: func(_ staging.Service, _ string) (staging.ApplyStrategy, error) {
				return strategy, nil
			},
		}

		output, err := usecase.Execute(t.Context(), ImportInput{ReAnchor: true})
		require.NoError(t, err)
		assert.NotEmpty(t, output.Warnings)

		entry, err := working.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: name})
		require.NoError(t, err)
		assert.Nil(t, entry.BaseModifiedAt)
	})

	t.Run("without ReAnchor input the foreign base is kept", func(t *testing.T) {
		t.Parallel()

		reader := &importCannedReader{states: map[staging.Service]*staging.State{
			staging.ServiceParam: importReAnchorSourceState(name, foreignBase),
		}}
		working := testutil.NewMockStore()

		strategy := doublesNewMockApplyStrategy()
		strategy.lastModified[name] = time.Now()

		usecase := &ImportUseCase{
			Source:  reader,
			Working: working,
			ReAnchor: func(_ staging.Service, _ string) (staging.ApplyStrategy, error) {
				return strategy, nil
			},
		}

		// ReAnchor is false: the resolver must not be consulted and the foreign
		// base survives untouched.
		_, err := usecase.Execute(t.Context(), ImportInput{})
		require.NoError(t, err)

		entry, err := working.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: name})
		require.NoError(t, err)
		require.NotNil(t, entry.BaseModifiedAt)
		assert.Equal(t, foreignBase, *entry.BaseModifiedAt)
	})
}

//nolint:funlen // Many subtests covering merge/overwrite and service/global cases
func TestImportUseCase_Execute(t *testing.T) {
	t.Parallel()

	t.Run("import into empty working - not merged", func(t *testing.T) {
		t.Parallel()

		reader := &importCannedReader{states: map[staging.Service]*staging.State{
			staging.ServiceParam: importSourceState(staging.ServiceParam, "/app/config", "v"),
		}}
		working := testutil.NewMockStore()

		usecase := &ImportUseCase{Source: reader, Working: working}

		output, err := usecase.Execute(t.Context(), ImportInput{})
		require.NoError(t, err)
		assert.Equal(t, 1, output.EntryCount)
		assert.False(t, output.Merged)

		entry, err := working.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"})
		require.NoError(t, err)
		assert.Equal(t, "v", lo.FromPtr(entry.Value))
	})

	t.Run("import merge into non-empty working - merged", func(t *testing.T) {
		t.Parallel()

		reader := &importCannedReader{states: map[staging.Service]*staging.State{
			staging.ServiceParam: importSourceState(staging.ServiceParam, "/app/new", "file"),
		}}
		working := testutil.NewMockStore()
		doublesStageEntry(t, working, staging.ServiceParam, "/app/existing", "work")

		usecase := &ImportUseCase{Source: reader, Working: working}

		output, err := usecase.Execute(t.Context(), ImportInput{Mode: ImportModeMerge})
		require.NoError(t, err)
		assert.True(t, output.Merged)

		_, err = working.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/existing"})
		require.NoError(t, err)
		_, err = working.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/new"})
		require.NoError(t, err)
	})

	t.Run("import overwrite replaces working", func(t *testing.T) {
		t.Parallel()

		reader := &importCannedReader{states: map[staging.Service]*staging.State{
			staging.ServiceParam: importSourceState(staging.ServiceParam, "/app/config", "file"),
		}}
		working := testutil.NewMockStore()
		doublesStageEntry(t, working, staging.ServiceParam, "/app/existing", "work")

		usecase := &ImportUseCase{Source: reader, Working: working}

		output, err := usecase.Execute(t.Context(), ImportInput{Mode: ImportModeOverwrite})
		require.NoError(t, err)
		assert.False(t, output.Merged)

		// Imported entry present, prior working entry gone.
		_, err = working.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"})
		require.NoError(t, err)
		_, err = working.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/existing"})
		require.ErrorIs(t, err, staging.ErrNotStaged)
	})

	t.Run("global overwrite with partial source preserves untouched service", func(t *testing.T) {
		t.Parallel()

		// Source has only param (e.g. a directory where secret.json is absent).
		reader := &importCannedReader{states: map[staging.Service]*staging.State{
			staging.ServiceParam: importSourceState(staging.ServiceParam, "/app/config", "file"),
		}}
		working := testutil.NewMockStore()
		doublesStageEntry(t, working, staging.ServiceParam, "/app/existing", "old-param")
		doublesStageEntry(t, working, staging.ServiceSecret, "my-secret", "keep-me")

		usecase := &ImportUseCase{Source: reader, Working: working}

		_, err := usecase.Execute(t.Context(), ImportInput{Mode: ImportModeOverwrite})
		require.NoError(t, err)

		// Param replaced by source.
		_, err = working.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"})
		require.NoError(t, err)
		_, err = working.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/existing"})
		require.ErrorIs(t, err, staging.ErrNotStaged)

		// Secret was NOT in the source, so it must survive the global overwrite.
		_, err = working.GetEntry(t.Context(), staging.ServiceSecret, staging.EntryKey{Name: "my-secret"})
		require.NoError(t, err)
	})

	t.Run("import merge conflict - source wins", func(t *testing.T) {
		t.Parallel()

		reader := &importCannedReader{states: map[staging.Service]*staging.State{
			staging.ServiceParam: importSourceState(staging.ServiceParam, "/app/config", "file"),
		}}
		working := testutil.NewMockStore()
		doublesStageEntry(t, working, staging.ServiceParam, "/app/config", "work")

		usecase := &ImportUseCase{Source: reader, Working: working}

		_, err := usecase.Execute(t.Context(), ImportInput{Mode: ImportModeMerge})
		require.NoError(t, err)

		entry, err := working.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"})
		require.NoError(t, err)
		assert.Equal(t, "file", lo.FromPtr(entry.Value))
	})

	t.Run("nothing to import when source empty", func(t *testing.T) {
		t.Parallel()

		reader := &importCannedReader{}
		working := testutil.NewMockStore()

		usecase := &ImportUseCase{Source: reader, Working: working}

		_, err := usecase.Execute(t.Context(), ImportInput{})
		require.ErrorIs(t, err, ErrNothingToImport)
	})

	t.Run("nothing to import when filtered service empty", func(t *testing.T) {
		t.Parallel()

		// Source only holds secret, but we ask to import param.
		reader := &importCannedReader{states: map[staging.Service]*staging.State{
			staging.ServiceSecret: importSourceState(staging.ServiceSecret, "my-secret", "s"),
		}}
		working := testutil.NewMockStore()

		usecase := &ImportUseCase{Source: reader, Working: working}

		_, err := usecase.Execute(t.Context(), ImportInput{Service: staging.ServiceParam})
		require.ErrorIs(t, err, ErrNothingToImport)
	})

	t.Run("global import merges both services", func(t *testing.T) {
		t.Parallel()

		reader := &importCannedReader{states: map[staging.Service]*staging.State{
			staging.ServiceParam:  importSourceState(staging.ServiceParam, "/app/config", "p"),
			staging.ServiceSecret: importSourceState(staging.ServiceSecret, "my-secret", "s"),
		}}
		working := testutil.NewMockStore()

		usecase := &ImportUseCase{Source: reader, Working: working}

		output, err := usecase.Execute(t.Context(), ImportInput{})
		require.NoError(t, err)
		assert.Equal(t, 2, output.EntryCount)

		_, err = working.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"})
		require.NoError(t, err)
		_, err = working.GetEntry(t.Context(), staging.ServiceSecret, staging.EntryKey{Name: "my-secret"})
		require.NoError(t, err)
	})

	t.Run("service-specific import preserves other services in working", func(t *testing.T) {
		t.Parallel()

		reader := &importCannedReader{states: map[staging.Service]*staging.State{
			staging.ServiceParam: importSourceState(staging.ServiceParam, "/app/config", "p"),
		}}
		working := testutil.NewMockStore()
		doublesStageEntry(t, working, staging.ServiceSecret, "my-secret", "s")

		usecase := &ImportUseCase{Source: reader, Working: working}

		output, err := usecase.Execute(t.Context(), ImportInput{Service: staging.ServiceParam})
		require.NoError(t, err)
		// Working had no param before, so this service-level import is not "merged".
		assert.False(t, output.Merged)

		_, err = working.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"})
		require.NoError(t, err)
		_, err = working.GetEntry(t.Context(), staging.ServiceSecret, staging.EntryKey{Name: "my-secret"})
		require.NoError(t, err)
	})

	t.Run("service-specific import into non-empty service - merged", func(t *testing.T) {
		t.Parallel()

		reader := &importCannedReader{states: map[staging.Service]*staging.State{
			staging.ServiceParam: importSourceState(staging.ServiceParam, "/app/new", "p"),
		}}
		working := testutil.NewMockStore()
		doublesStageEntry(t, working, staging.ServiceParam, "/app/existing", "old")

		usecase := &ImportUseCase{Source: reader, Working: working}

		output, err := usecase.Execute(t.Context(), ImportInput{Service: staging.ServiceParam})
		require.NoError(t, err)
		assert.True(t, output.Merged)
	})

	t.Run("service-specific overwrite replaces only that service", func(t *testing.T) {
		t.Parallel()

		reader := &importCannedReader{states: map[staging.Service]*staging.State{
			staging.ServiceParam: importSourceState(staging.ServiceParam, "/app/new", "p"),
		}}
		working := testutil.NewMockStore()
		doublesStageEntry(t, working, staging.ServiceParam, "/app/existing", "old")
		doublesStageEntry(t, working, staging.ServiceSecret, "my-secret", "s")

		usecase := &ImportUseCase{Source: reader, Working: working}

		output, err := usecase.Execute(t.Context(), ImportInput{
			Service: staging.ServiceParam,
			Mode:    ImportModeOverwrite,
		})
		require.NoError(t, err)
		assert.False(t, output.Merged)

		// Old param gone, new param present, secret preserved.
		_, err = working.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/existing"})
		require.ErrorIs(t, err, staging.ErrNotStaged)
		_, err = working.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/new"})
		require.NoError(t, err)
		_, err = working.GetEntry(t.Context(), staging.ServiceSecret, staging.EntryKey{Name: "my-secret"})
		require.NoError(t, err)
	})
}

func TestImportUseCase_Execute_Errors(t *testing.T) {
	t.Parallel()

	t.Run("error on source read", func(t *testing.T) {
		t.Parallel()

		reader := &importCannedReader{err: errors.New("corrupt file")}
		working := testutil.NewMockStore()

		usecase := &ImportUseCase{Source: reader, Working: working}

		_, err := usecase.Execute(t.Context(), ImportInput{Service: staging.ServiceParam})

		var importErr *ImportError
		require.ErrorAs(t, err, &importErr)
		assert.Equal(t, importOpLoad, importErr.Op)
	})

	t.Run("error on global source read", func(t *testing.T) {
		t.Parallel()

		reader := &importCannedReader{err: errors.New("corrupt file")}
		working := testutil.NewMockStore()

		usecase := &ImportUseCase{Source: reader, Working: working}

		// Global import reads each service; the loop must propagate the read error.
		_, err := usecase.Execute(t.Context(), ImportInput{})

		var importErr *ImportError
		require.ErrorAs(t, err, &importErr)
		assert.Equal(t, importOpLoad, importErr.Op)
	})

	t.Run("error on working read", func(t *testing.T) {
		t.Parallel()

		reader := &importCannedReader{states: map[staging.Service]*staging.State{
			staging.ServiceParam: importSourceState(staging.ServiceParam, "/app/config", "v"),
		}}
		working := testutil.NewMockStore()
		working.DrainErr = errors.New("read error")

		usecase := &ImportUseCase{Source: reader, Working: working}

		_, err := usecase.Execute(t.Context(), ImportInput{})

		var importErr *ImportError
		require.ErrorAs(t, err, &importErr)
		assert.Equal(t, importOpReadWorking, importErr.Op)

		// Working must not have been written.
		_, err = working.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"})
		assert.ErrorIs(t, err, staging.ErrNotStaged)
	})

	t.Run("error on working write", func(t *testing.T) {
		t.Parallel()

		reader := &importCannedReader{states: map[staging.Service]*staging.State{
			staging.ServiceParam: importSourceState(staging.ServiceParam, "/app/config", "v"),
		}}
		working := testutil.NewMockStore()
		working.WriteStateErr = errors.New("write error")

		usecase := &ImportUseCase{Source: reader, Working: working}

		_, err := usecase.Execute(t.Context(), ImportInput{})

		var importErr *ImportError
		require.ErrorAs(t, err, &importErr)
		assert.Equal(t, importOpWrite, importErr.Op)
	})
}

// TestImportUseCase_Execute_RejectsUnstageableEntries guards #1152: apply would
// skip an update without a value and report a success.
func TestImportUseCase_Execute_RejectsUnstageableEntries(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		entry staging.Entry
		want  string
	}{
		"update without a value": {staging.Entry{Operation: staging.OperationUpdate}, "param /app/x: update without a value"},
		"create without a value": {staging.Entry{Operation: staging.OperationCreate}, "param /app/x: create without a value"},
		"unknown operation":      {staging.Entry{Operation: "rename", Value: new("v")}, `param /app/x: unknown operation "rename"`},
		"empty value":            {staging.Entry{Operation: staging.OperationUpdate, Value: new("")}, ""},
		"delete":                 {staging.Entry{Operation: staging.OperationDelete}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			state := staging.NewEmptyState()
			state.Entries[staging.ServiceParam][staging.EntryKey{Name: "/app/x"}] = tt.entry

			working := testutil.NewMockStore()
			uc := &ImportUseCase{
				Source:  &importCannedReader{states: map[staging.Service]*staging.State{staging.ServiceParam: state}},
				Working: working,
			}

			_, err := uc.Execute(t.Context(), ImportInput{})

			kept, listErr := working.ListEntries(t.Context(), staging.ServiceParam)
			require.NoError(t, listErr)

			if tt.want == "" {
				require.NoError(t, err)
				assert.Len(t, kept[staging.ServiceParam], 1)

				return
			}

			require.ErrorContains(t, err, tt.want)
			assert.Empty(t, kept[staging.ServiceParam])
		})
	}
}

func TestImportError(t *testing.T) {
	t.Parallel()

	t.Run("error message - load", func(t *testing.T) {
		t.Parallel()

		err := &ImportError{Op: importOpLoad, Err: errors.New("boom")}
		assert.Contains(t, err.Error(), "failed to read export file")
		assert.Contains(t, err.Error(), "boom")
	})

	t.Run("error message - write", func(t *testing.T) {
		t.Parallel()

		err := &ImportError{Op: importOpWrite, Err: errors.New("boom")}
		assert.Contains(t, err.Error(), "failed to write the working staging area")
	})

	t.Run("error message - read-working", func(t *testing.T) {
		t.Parallel()

		err := &ImportError{Op: importOpReadWorking, Err: errors.New("boom")}
		assert.Contains(t, err.Error(), "failed to read the working staging area")
	})

	t.Run("error message - unknown op", func(t *testing.T) {
		t.Parallel()

		inner := errors.New("something went wrong")
		err := &ImportError{Op: ImportOp("unknown"), Err: inner}
		assert.Equal(t, "something went wrong", err.Error())
	})

	t.Run("unwrap", func(t *testing.T) {
		t.Parallel()

		inner := errors.New("inner")
		err := &ImportError{Op: importOpLoad, Err: inner}
		assert.ErrorIs(t, err, inner)
	})
}

// TestImportUseCase_Execute_MergeDropsDeleteTags covers #1000: merging an
// envelope whose Delete lands on a working entry with staged tags must not
// leave a Delete that still carries tag changes (the reducer forbids that
// state, and apply would fail the tag apply on the deleted resource). The
// dropped tags are reported as a warning; tags of other keys are kept.
func TestImportUseCase_Execute_MergeDropsDeleteTags(t *testing.T) {
	t.Parallel()

	deleted := staging.EntryKey{Name: "/app/a"}
	other := staging.EntryKey{Name: "/app/b"}

	source := staging.NewEmptyState()
	source.Entries[staging.ServiceParam][deleted] = staging.Entry{Operation: staging.OperationDelete, StagedAt: time.Now()}
	reader := &importCannedReader{states: map[staging.Service]*staging.State{staging.ServiceParam: source}}

	working := testutil.NewMockStore()
	doublesStageEntry(t, working, staging.ServiceParam, deleted.Name, "work")

	for _, key := range []staging.EntryKey{deleted, other} {
		require.NoError(t, working.StageTag(t.Context(), staging.ServiceParam, key, staging.TagEntry{
			Add: map[string]string{"env": "prod"}, StagedAt: time.Now(),
		}))
	}

	usecase := &ImportUseCase{Source: reader, Working: working}

	output, err := usecase.Execute(t.Context(), ImportInput{Mode: ImportModeMerge})
	require.NoError(t, err)
	assert.Equal(t, []string{"dropped the staged tag changes of /app/a: it is staged for deletion"}, output.Warnings)
	assert.Equal(t, 1, output.TagCount)

	entry, err := working.GetEntry(t.Context(), staging.ServiceParam, deleted)
	require.NoError(t, err)
	assert.Equal(t, staging.OperationDelete, entry.Operation)

	_, err = working.GetTag(t.Context(), staging.ServiceParam, deleted)
	require.ErrorIs(t, err, staging.ErrNotStaged)

	_, err = working.GetTag(t.Context(), staging.ServiceParam, other)
	require.NoError(t, err)
}

// TestImportUseCase_Execute_MergeDropsTagsOverWorkingDelete is the reverse
// case: imported tags for a key the working area stages for deletion.
func TestImportUseCase_Execute_MergeDropsTagsOverWorkingDelete(t *testing.T) {
	t.Parallel()

	key := staging.EntryKey{Name: "my-secret"}

	source := staging.NewEmptyState()
	source.Tags[staging.ServiceSecret][key] = staging.TagEntry{Add: map[string]string{"env": "prod"}, StagedAt: time.Now()}
	reader := &importCannedReader{states: map[staging.Service]*staging.State{staging.ServiceSecret: source}}

	working := testutil.NewMockStore()
	require.NoError(t, working.StageEntry(t.Context(), staging.ServiceSecret, key, staging.Entry{
		Operation: staging.OperationDelete, StagedAt: time.Now(),
	}))

	usecase := &ImportUseCase{Source: reader, Working: working}

	output, err := usecase.Execute(t.Context(), ImportInput{Mode: ImportModeMerge})
	require.NoError(t, err)
	assert.Equal(t, []string{"dropped the staged tag changes of my-secret: it is staged for deletion"}, output.Warnings)

	_, err = working.GetTag(t.Context(), staging.ServiceSecret, key)
	require.ErrorIs(t, err, staging.ErrNotStaged)
}

// TestImportUseCase_ReAnchor_Several checks that a change without a base does not
// end the walk. Maps have no order, so each side has several items.
func TestImportUseCase_ReAnchor_Several(t *testing.T) {
	t.Parallel()

	foreign, target := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2024, 6, 1, 12, 0, 0, 0, time.UTC)
	source := staging.NewEmptyState()
	strategy := doublesNewMockApplyStrategy()

	for i := range 8 {
		based, unbased := fmt.Sprint("/app/based", i), fmt.Sprint("/app/unbased", i)
		strategy.lastModified[based], strategy.lastModified[unbased] = target, target

		source.Entries[staging.ServiceParam][staging.EntryKey{Name: based}] = staging.Entry{
			Operation: staging.OperationUpdate, Value: new("v"), BaseModifiedAt: new(foreign),
		}
		source.Entries[staging.ServiceParam][staging.EntryKey{Name: unbased}] = staging.Entry{
			Operation: staging.OperationCreate, Value: new("v"),
		}
		source.Tags[staging.ServiceParam][staging.EntryKey{Name: based}] = staging.TagEntry{
			Add: map[string]string{"env": "prod"}, BaseModifiedAt: new(foreign),
		}
		source.Tags[staging.ServiceParam][staging.EntryKey{Name: unbased}] = staging.TagEntry{Add: map[string]string{"env": "prod"}}
	}

	working := testutil.NewMockStore()
	usecase := &ImportUseCase{
		Source:   &importCannedReader{states: map[staging.Service]*staging.State{staging.ServiceParam: source}},
		Working:  working,
		ReAnchor: func(staging.Service, string) (staging.ApplyStrategy, error) { return strategy, nil },
	}

	_, err := usecase.Execute(t.Context(), ImportInput{Service: staging.ServiceParam, ReAnchor: true})
	require.NoError(t, err)

	entries, err := working.ListEntries(t.Context(), staging.ServiceParam)
	require.NoError(t, err)
	require.Len(t, entries[staging.ServiceParam], 16)

	for key, entry := range entries[staging.ServiceParam] {
		if entry.Operation == staging.OperationCreate {
			assert.Nil(t, entry.BaseModifiedAt, key.Name)
		} else {
			assert.Equal(t, &target, entry.BaseModifiedAt, key.Name)
		}
	}

	tags, err := working.ListTags(t.Context(), staging.ServiceParam)
	require.NoError(t, err)
	require.Len(t, tags[staging.ServiceParam], 16)

	for key, tag := range tags[staging.ServiceParam] {
		if strings.HasPrefix(key.Name, "/app/based") {
			assert.Equal(t, &target, tag.BaseModifiedAt, key.Name)
		} else {
			assert.Nil(t, tag.BaseModifiedAt, key.Name)
		}
	}
}

// TestImportUseCase_Execute_MergeDropsDeleteTags_AmongOthers checks that the names
// before a staged Delete do not end the search for it.
func TestImportUseCase_Execute_MergeDropsDeleteTags_AmongOthers(t *testing.T) {
	t.Parallel()

	source := staging.NewEmptyState()
	entries, tags := source.Entries[staging.ServiceParam], source.Tags[staging.ServiceParam]
	entries[staging.EntryKey{Name: "/app/a"}] = staging.Entry{Operation: staging.OperationUpdate, Value: new("v")}
	entries[staging.EntryKey{Name: "/app/b"}] = staging.Entry{Operation: staging.OperationDelete}
	entries[staging.EntryKey{Name: "/app/c"}] = staging.Entry{Operation: staging.OperationDelete}
	tags[staging.EntryKey{Name: "/app/c"}] = staging.TagEntry{Add: map[string]string{"env": "prod"}}

	usecase := &ImportUseCase{
		Source:  &importCannedReader{states: map[staging.Service]*staging.State{staging.ServiceParam: source}},
		Working: testutil.NewMockStore(),
	}

	output, err := usecase.Execute(t.Context(), ImportInput{Service: staging.ServiceParam, Mode: ImportModeMerge})
	require.NoError(t, err)
	assert.Equal(t, []string{"dropped the staged tag changes of /app/c: it is staged for deletion"}, output.Warnings)
	assert.Zero(t, output.TagCount)
}
