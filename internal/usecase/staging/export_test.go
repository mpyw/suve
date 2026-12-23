package staging

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mpyw/suve/internal/staging"
	"github.com/mpyw/suve/internal/staging/store/testutil"
)

// recordingWriter is a fake EnvelopeWriter that records the states it is asked
// to write, keyed by service. An optional err forces a write failure.
type exportRecordingWriter struct {
	written map[staging.Service]*staging.State
	err     error
}

func (w *exportRecordingWriter) WriteEnvelope(_ context.Context, svc staging.Service, state *staging.State) error {
	if w.err != nil {
		return w.err
	}

	if w.written == nil {
		w.written = make(map[staging.Service]*staging.State)
	}

	w.written[svc] = state

	return nil
}

// concurrentStager is an EnvelopeWriter that, on its first write, stages an
// extra entry into the working store — standing in for another process staging
// during the slow envelope encryption/write window (the export TOCTOU).
type exportConcurrentStager struct {
	working *testutil.MockStore
	svc     staging.Service
	key     staging.EntryKey
	staged  bool
}

func (w *exportConcurrentStager) WriteEnvelope(ctx context.Context, _ staging.Service, _ *staging.State) error {
	if w.staged {
		return nil
	}

	w.staged = true

	return w.working.StageEntry(ctx, w.svc, w.key, staging.Entry{
		Operation: staging.OperationUpdate,
		Value:     new("concurrent"),
		StagedAt:  time.Now(),
	})
}

func TestExportUseCase_Execute(t *testing.T) {
	t.Parallel()

	t.Run("concurrent stage during envelope write survives the clear", func(t *testing.T) {
		t.Parallel()

		working := testutil.NewMockStore()
		doublesStageEntry(t, working, staging.ServiceParam, "/exported", "v")

		// The concurrent entry is staged mid-export, inside WriteEnvelope.
		writer := &exportConcurrentStager{
			working: working,
			svc:     staging.ServiceParam,
			key:     staging.EntryKey{Name: "/late"},
		}
		usecase := &ExportUseCase{Working: working, Target: writer}

		_, err := usecase.Execute(t.Context(), ExportInput{Service: staging.ServiceParam})
		require.NoError(t, err)

		// The exported key is cleared (per-key unstage)...
		_, err = working.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/exported"})
		require.ErrorIs(t, err, staging.ErrNotStaged)

		// ...but the entry staged concurrently during the envelope write survives.
		// The former whole-state clear would have wiped it.
		_, err = working.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/late"})
		require.NoError(t, err)
	})

	t.Run("nothing to export when working is empty", func(t *testing.T) {
		t.Parallel()

		working := testutil.NewMockStore()
		writer := &exportRecordingWriter{}

		usecase := &ExportUseCase{Working: working, Target: writer}

		_, err := usecase.Execute(t.Context(), ExportInput{})
		require.ErrorIs(t, err, ErrNothingToExport)
		assert.Empty(t, writer.written)
	})

	t.Run("nothing to export when filtered service is empty", func(t *testing.T) {
		t.Parallel()

		working := testutil.NewMockStore()
		doublesStageEntry(t, working, staging.ServiceSecret, "my-secret", "v")

		writer := &exportRecordingWriter{}
		usecase := &ExportUseCase{Working: working, Target: writer}

		_, err := usecase.Execute(t.Context(), ExportInput{Service: staging.ServiceParam})
		require.ErrorIs(t, err, ErrNothingToExport)
		assert.Empty(t, writer.written)
	})

	t.Run("global export writes each non-empty service and clears working", func(t *testing.T) {
		t.Parallel()

		working := testutil.NewMockStore()
		doublesStageEntry(t, working, staging.ServiceParam, "/app/config", "p")
		doublesStageEntry(t, working, staging.ServiceSecret, "my-secret", "s")

		writer := &exportRecordingWriter{}
		usecase := &ExportUseCase{Working: working, Target: writer}

		output, err := usecase.Execute(t.Context(), ExportInput{})
		require.NoError(t, err)
		assert.Equal(t, 2, output.EntryCount)
		assert.Equal(t, 0, output.TagCount)

		// Both services written, each scoped to its own service only.
		require.Contains(t, writer.written, staging.ServiceParam)
		require.Contains(t, writer.written, staging.ServiceSecret)
		assert.Equal(t, 1, writer.written[staging.ServiceParam].EntryCount())
		assert.Empty(t, writer.written[staging.ServiceParam].Entries[staging.ServiceSecret])

		// The secret envelope carries only the secret entry, never the param one.
		assert.Equal(t, 1, writer.written[staging.ServiceSecret].EntryCount())
		assert.Len(t, writer.written[staging.ServiceSecret].Entries[staging.ServiceSecret], 1)
		assert.Empty(t, writer.written[staging.ServiceSecret].Entries[staging.ServiceParam])

		// Working cleared.
		_, err = working.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"})
		require.ErrorIs(t, err, staging.ErrNotStaged)
		_, err = working.GetEntry(t.Context(), staging.ServiceSecret, staging.EntryKey{Name: "my-secret"})
		assert.ErrorIs(t, err, staging.ErrNotStaged)
	})

	t.Run("global export skips empty service", func(t *testing.T) {
		t.Parallel()

		working := testutil.NewMockStore()
		doublesStageEntry(t, working, staging.ServiceParam, "/app/config", "p")

		writer := &exportRecordingWriter{}
		usecase := &ExportUseCase{Working: working, Target: writer}

		_, err := usecase.Execute(t.Context(), ExportInput{})
		require.NoError(t, err)

		assert.Contains(t, writer.written, staging.ServiceParam)
		assert.NotContains(t, writer.written, staging.ServiceSecret)
	})

	t.Run("keep preserves the working area", func(t *testing.T) {
		t.Parallel()

		working := testutil.NewMockStore()
		doublesStageEntry(t, working, staging.ServiceParam, "/app/config", "p")

		writer := &exportRecordingWriter{}
		usecase := &ExportUseCase{Working: working, Target: writer}

		_, err := usecase.Execute(t.Context(), ExportInput{Keep: true})
		require.NoError(t, err)

		// Working still holds the entry.
		_, err = working.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"})
		require.NoError(t, err)
	})

	t.Run("service filter clears only that service", func(t *testing.T) {
		t.Parallel()

		working := testutil.NewMockStore()
		doublesStageEntry(t, working, staging.ServiceParam, "/app/config", "p")
		doublesStageEntry(t, working, staging.ServiceSecret, "my-secret", "s")

		writer := &exportRecordingWriter{}
		usecase := &ExportUseCase{Working: working, Target: writer}

		output, err := usecase.Execute(t.Context(), ExportInput{Service: staging.ServiceParam})
		require.NoError(t, err)
		assert.Equal(t, 1, output.EntryCount)

		assert.Contains(t, writer.written, staging.ServiceParam)
		assert.NotContains(t, writer.written, staging.ServiceSecret)

		// Param cleared, secret preserved.
		_, err = working.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"})
		require.ErrorIs(t, err, staging.ErrNotStaged)
		_, err = working.GetEntry(t.Context(), staging.ServiceSecret, staging.EntryKey{Name: "my-secret"})
		require.NoError(t, err)
	})

	t.Run("counts entries and tags", func(t *testing.T) {
		t.Parallel()

		working := testutil.NewMockStore()
		doublesStageEntry(t, working, staging.ServiceParam, "/app/config", "p")

		require.NoError(t, working.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.TagEntry{
			Add:      map[string]string{"env": "prod"},
			StagedAt: time.Now(),
		}))

		writer := &exportRecordingWriter{}
		usecase := &ExportUseCase{Working: working, Target: writer}

		output, err := usecase.Execute(t.Context(), ExportInput{Keep: true})
		require.NoError(t, err)
		assert.Equal(t, 1, output.EntryCount)
		assert.Equal(t, 1, output.TagCount)
	})
}

func TestExportUseCase_Execute_Errors(t *testing.T) {
	t.Parallel()

	t.Run("error on working load", func(t *testing.T) {
		t.Parallel()

		working := testutil.NewMockStore()
		working.DrainErr = errors.New("read error")

		usecase := &ExportUseCase{Working: working, Target: &exportRecordingWriter{}}

		_, err := usecase.Execute(t.Context(), ExportInput{})

		var exportErr *ExportError
		require.ErrorAs(t, err, &exportErr)
		assert.Equal(t, exportOpLoad, exportErr.Op)
	})

	t.Run("error on target write", func(t *testing.T) {
		t.Parallel()

		working := testutil.NewMockStore()
		doublesStageEntry(t, working, staging.ServiceParam, "/app/config", "p")

		writer := &exportRecordingWriter{err: errors.New("write error")}
		usecase := &ExportUseCase{Working: working, Target: writer}

		_, err := usecase.Execute(t.Context(), ExportInput{})

		var exportErr *ExportError
		require.ErrorAs(t, err, &exportErr)
		assert.Equal(t, exportOpWrite, exportErr.Op)

		// Working must not have been cleared: the export failed.
		_, err = working.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"})
		require.NoError(t, err)
	})

	t.Run("clear error is non-fatal and output is returned", func(t *testing.T) {
		t.Parallel()

		working := testutil.NewMockStore()
		doublesStageEntry(t, working, staging.ServiceParam, "/app/config", "p")

		writer := &exportRecordingWriter{}
		usecase := &ExportUseCase{Working: working, Target: writer}

		// The export write succeeds; only the working-area clear fails. Clearing
		// now unstages each exported key individually, so inject the failure there.
		working.UnstageEntryErr = errors.New("clear error")

		output, err := usecase.Execute(t.Context(), ExportInput{})
		require.NotNil(t, output)
		assert.Equal(t, 1, output.EntryCount)

		var exportErr *ExportError
		require.ErrorAs(t, err, &exportErr)
		assert.Equal(t, exportOpClear, exportErr.Op)
		assert.True(t, exportErr.NonFatal)

		// The state was still exported.
		assert.Contains(t, writer.written, staging.ServiceParam)
	})
}

func TestExportError(t *testing.T) {
	t.Parallel()

	t.Run("error message - load", func(t *testing.T) {
		t.Parallel()

		err := &ExportError{Op: exportOpLoad, Err: errors.New("boom")}
		assert.Contains(t, err.Error(), "failed to read the working staging area")
		assert.Contains(t, err.Error(), "boom")
	})

	t.Run("error message - write", func(t *testing.T) {
		t.Parallel()

		err := &ExportError{Op: exportOpWrite, Err: errors.New("boom")}
		assert.Contains(t, err.Error(), "failed to write export file")
	})

	t.Run("error message - clear", func(t *testing.T) {
		t.Parallel()

		err := &ExportError{Op: exportOpClear, Err: errors.New("boom")}
		assert.Contains(t, err.Error(), "failed to clear the working staging area")
	})

	t.Run("error message - unknown op", func(t *testing.T) {
		t.Parallel()

		inner := errors.New("something went wrong")
		err := &ExportError{Op: ExportOp("unknown"), Err: inner}
		assert.Equal(t, "something went wrong", err.Error())
	})

	t.Run("unwrap", func(t *testing.T) {
		t.Parallel()

		inner := errors.New("inner")
		err := &ExportError{Op: exportOpLoad, Err: inner}
		assert.ErrorIs(t, err, inner)
	})
}

// TestExportUseCase_Execute_EveryService checks the totals over two services, and
// that an empty first service does not hide the second.
func TestExportUseCase_Execute_EveryService(t *testing.T) {
	t.Parallel()

	key := staging.EntryKey{Name: "item"}

	for name, tt := range map[string]struct {
		services []staging.Service
		want     int
	}{
		"both services":     {services: []staging.Service{staging.ServiceParam, staging.ServiceSecret}, want: 2},
		"empty first":       {services: []staging.Service{staging.ServiceSecret}, want: 1},
		"empty last":        {services: []staging.Service{staging.ServiceParam}, want: 1},
		"nothing in either": {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			working := testutil.NewMockStore()

			for _, svc := range tt.services {
				doublesStageEntry(t, working, svc, key.Name, "v")
				working.AddTag(svc, key, staging.TagEntry{Add: map[string]string{"env": "dev"}})
			}

			writer := &exportRecordingWriter{}

			output, err := (&ExportUseCase{Working: working, Target: writer}).Execute(t.Context(), ExportInput{})
			if tt.want == 0 {
				require.ErrorIs(t, err, ErrNothingToExport)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, output.EntryCount)
			assert.Equal(t, tt.want, output.TagCount)
			assert.Len(t, writer.written, tt.want)
		})
	}
}

// TestExportUseCase_Execute_TagClearError checks that an exported tag change which
// stays in the working area is reported, and that one already gone is not.
func TestExportUseCase_Execute_TagClearError(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		err      error
		reported bool
	}{
		"failure":      {err: errors.New("disk full"), reported: true},
		"already gone": {err: staging.ErrNotStaged},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			working := testutil.NewMockStore()
			working.AddTag(staging.ServiceParam, staging.EntryKey{Name: "item"}, staging.TagEntry{Add: map[string]string{"env": "dev"}})
			working.UnstageTagErr = tt.err

			_, err := (&ExportUseCase{Working: working, Target: &exportRecordingWriter{}}).Execute(t.Context(), ExportInput{})
			if !tt.reported {
				require.NoError(t, err)

				return
			}

			var exportErr *ExportError
			require.ErrorAs(t, err, &exportErr)
			assert.True(t, exportErr.NonFatal)
			require.ErrorIs(t, err, tt.err)
		})
	}
}
