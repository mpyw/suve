// White-box tests of cli.go.
//declscope:namespace cli

package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mpyw/suve/internal/cli/confirm"
	"github.com/mpyw/suve/internal/cli/editor"
	"github.com/mpyw/suve/internal/domain"
	"github.com/mpyw/suve/internal/provider"
	"github.com/mpyw/suve/internal/provider/providermock"
	"github.com/mpyw/suve/internal/staging"
	"github.com/mpyw/suve/internal/staging/store/testutil"
	stagingusecase "github.com/mpyw/suve/internal/usecase/staging"
)

// =============================================================================
// Mock Implementations
// =============================================================================

// fullMockStrategy implements all staging interfaces for testing.
//
//declscope:shared // package-wide mock shared with the per-command test files (tag_test.go, ...)
type cliFullMockStrategy struct {
	service         staging.Service
	fetchCurrentErr error
	fetchCurrentVal string
	//declscope:private
	hasDeleteOptions bool
	//declscope:private
	parseNameErr error
	//declscope:private
	parseSpecVersion bool
	//declscope:private
	parseSpecErr error
	//declscope:private
	fetchVersionErr error
	//declscope:private
	fetchVersionVal string
	//declscope:private
	fetchVersionLbl string
	//declscope:private
	applyErr error
	//declscope:private
	applyTagsErr error
	//declscope:private
	fetchLastModifiedVal time.Time
	//declscope:private
	fetchLastModifiedErr error
}

func (m *cliFullMockStrategy) Service() staging.Service { return m.service }
func (m *cliFullMockStrategy) ServiceName() string      { return string(m.service) }
func (m *cliFullMockStrategy) ItemName() string         { return "item" }
func (m *cliFullMockStrategy) HasDeleteOptions() bool   { return m.hasDeleteOptions }
func (m *cliFullMockStrategy) ParseName(input string) (string, error) {
	if m.parseNameErr != nil {
		return "", m.parseNameErr
	}

	return input, nil
}
func (m *cliFullMockStrategy) ParseSpec(input string) (string, bool, error) {
	if m.parseSpecErr != nil {
		return "", false, m.parseSpecErr
	}

	return input, m.parseSpecVersion, nil
}
func (m *cliFullMockStrategy) FetchCurrent(_ context.Context, _ string) (*staging.FetchResult, error) {
	if m.fetchCurrentErr != nil {
		return nil, m.fetchCurrentErr
	}

	return &staging.FetchResult{
		Value:      m.fetchCurrentVal,
		Identifier: "#1",
	}, nil
}
func (m *cliFullMockStrategy) FetchCurrentValue(_ context.Context, _ string) (*staging.EditFetchResult, error) {
	if m.fetchCurrentErr != nil {
		return nil, m.fetchCurrentErr
	}

	return &staging.EditFetchResult{
		Value:        m.fetchCurrentVal,
		LastModified: m.fetchLastModifiedVal,
	}, nil
}
func (m *cliFullMockStrategy) FetchVersion(_ context.Context, _ string) (string, string, error) {
	if m.fetchVersionErr != nil {
		return "", "", m.fetchVersionErr
	}

	return m.fetchVersionVal, m.fetchVersionLbl, nil
}
func (m *cliFullMockStrategy) Apply(_ context.Context, _ string, _ staging.Entry) error {
	return m.applyErr
}
func (m *cliFullMockStrategy) ApplyTags(_ context.Context, _ string, _ staging.TagEntry) error {
	return m.applyTagsErr
}
func (m *cliFullMockStrategy) FetchLastModified(_ context.Context, _ string) (time.Time, error) {
	if m.fetchLastModifiedErr != nil {
		return time.Time{}, m.fetchLastModifiedErr
	}

	// A zero value stands for a resource that does not exist.
	if m.fetchLastModifiedVal.IsZero() {
		return time.Time{}, &staging.ResourceNotFoundError{Err: errors.New("not found")}
	}

	return m.fetchLastModifiedVal, nil
}
func (m *cliFullMockStrategy) FetchCurrentTags(_ context.Context, _ string) (map[string]string, error) {
	return nil, nil //nolint:nilnil // mock implementation
}

// =============================================================================
// statusRunner Tests
// =============================================================================

func TestStatusRunner_Run(t *testing.T) {
	t.Parallel()

	t.Run("show single - staged item", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     new("staged-value"),
			StagedAt:  time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &statusRunner{
			useCase: &stagingusecase.StatusUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), statusOptions{name: "/app/config"})
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "/app/config")
		assert.Contains(t, stdout.String(), "M") // Modified
	})

	t.Run("show single - not staged", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()

		var stdout, stderr bytes.Buffer

		r := &statusRunner{
			useCase: &stagingusecase.StatusUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), statusOptions{name: "/app/config"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not staged")
	})

	t.Run("show single - with verbose", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     new("staged-value"),
			StagedAt:  time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &statusRunner{
			useCase: &stagingusecase.StatusUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), statusOptions{name: "/app/config", verbose: true})
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "staged-value")
	})

	t.Run("show all - no items staged", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()

		var stdout, stderr bytes.Buffer

		r := &statusRunner{
			useCase: &stagingusecase.StatusUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), statusOptions{})
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "No")
	})

	t.Run("show all - multiple items", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config1"}, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     new("value1"),
			StagedAt:  time.Now(),
		})

		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config2"}, staging.Entry{
			Operation: staging.OperationCreate,
			Value:     new("value2"),
			StagedAt:  time.Now(),
		})

		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config3"}, staging.Entry{
			Operation: staging.OperationDelete,
			StagedAt:  time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &statusRunner{
			useCase: &stagingusecase.StatusUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), statusOptions{})
		require.NoError(t, err)

		output := stdout.String()
		assert.Contains(t, output, "Staged")
		assert.Contains(t, output, "(3)")
		assert.Contains(t, output, "/app/config1")
		assert.Contains(t, output, "/app/config2")
		assert.Contains(t, output, "/app/config3")
	})

	t.Run("show all - Secrets Manager service with delete options", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceSecret, staging.EntryKey{Name: "my-secret"}, staging.Entry{
			Operation:     staging.OperationDelete,
			StagedAt:      time.Now(),
			DeleteOptions: &staging.DeleteOptions{Force: true},
		})

		var stdout, stderr bytes.Buffer

		r := &statusRunner{
			useCase: &stagingusecase.StatusUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceSecret, hasDeleteOptions: true},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), statusOptions{verbose: true})
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "my-secret")
	})
}

// =============================================================================
// diffRunner Tests
// =============================================================================

//nolint:funlen // Table-driven test with many cases
func TestDiffRunner_Run(t *testing.T) {
	t.Parallel()

	t.Run("diff single item", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     new("new-value"),
			StagedAt:  time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &diffRunner{
			useCase: &stagingusecase.DiffUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchCurrentVal: "old-value"},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), diffOptions{name: "/app/config"})
		require.NoError(t, err)

		output := stdout.String()
		assert.Contains(t, output, "-old-value")
		assert.Contains(t, output, "+new-value")
	})

	t.Run("diff all items", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config1"}, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     new("new1"),
			StagedAt:  time.Now(),
		})

		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config2"}, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     new("new2"),
			StagedAt:  time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &diffRunner{
			useCase: &stagingusecase.DiffUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchCurrentVal: "old"},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), diffOptions{})
		require.NoError(t, err)

		output := stdout.String()
		assert.Contains(t, output, "/app/config1")
		assert.Contains(t, output, "/app/config2")
	})

	t.Run("diff item not staged", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()

		var stdout, stderr bytes.Buffer

		r := &diffRunner{
			useCase: &stagingusecase.DiffUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), diffOptions{name: "/app/config"})
		require.NoError(t, err)
		assert.Contains(t, stderr.String(), "not staged")
	})

	t.Run("diff no items staged", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()

		var stdout, stderr bytes.Buffer

		r := &diffRunner{
			useCase: &stagingusecase.DiffUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), diffOptions{})
		require.NoError(t, err)
		assert.Contains(t, stderr.String(), "no")
	})

	t.Run("diff with JSON format", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     new(`{"b":2,"a":1}`),
			StagedAt:  time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &diffRunner{
			useCase: &stagingusecase.DiffUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchCurrentVal: `{"a":1}`},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), diffOptions{name: "/app/config", parseJSON: true})
		require.NoError(t, err)

		output := stdout.String()
		// JSON should be formatted with sorted keys
		assert.Contains(t, output, `"a"`)
	})

	t.Run("diff with JSON format - non-JSON value", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     new("not-json"),
			StagedAt:  time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &diffRunner{
			useCase: &stagingusecase.DiffUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchCurrentVal: `{"valid": "json"}`},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), diffOptions{name: "/app/config", parseJSON: true})
		require.NoError(t, err)
		assert.Contains(t, stderr.String(), "--parse-json has no effect")
	})

	t.Run("diff identical values - auto unstage", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     new("same-value"),
			StagedAt:  time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &diffRunner{
			useCase: &stagingusecase.DiffUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchCurrentVal: "same-value"},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), diffOptions{name: "/app/config"})
		require.NoError(t, err)
		assert.Contains(t, stderr.String(), "unstaged")
		assert.Contains(t, stderr.String(), "identical")

		// Verify unstaged
		_, err = store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config", Namespace: ""})
		assert.ErrorIs(t, err, staging.ErrNotStaged)
	})

	t.Run("diff delete operation", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
			Operation: staging.OperationDelete,
			StagedAt:  time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &diffRunner{
			useCase: &stagingusecase.DiffUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchCurrentVal: "current-value"},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), diffOptions{name: "/app/config"})
		require.NoError(t, err)

		output := stdout.String()
		assert.Contains(t, output, "-current-value")
		assert.Contains(t, output, "staged for deletion")
	})

	t.Run("diff update - auto unstage when item deleted from AWS", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     new("new-value"),
			StagedAt:  time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &diffRunner{
			useCase: &stagingusecase.DiffUseCase{
				// FetchCurrent returns a not-found because the item was deleted from AWS
				Strategy: &cliFullMockStrategy{
					service:         staging.ServiceParam,
					fetchCurrentErr: fmt.Errorf("%w: parameter not found", provider.ErrNotFound),
				},
				Store: store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), diffOptions{name: "/app/config"})
		require.NoError(t, err)
		assert.Contains(t, stderr.String(), "unstaged")
		assert.Contains(t, stderr.String(), "no longer exists")

		// Verify unstaged
		_, err = store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config", Namespace: ""})
		assert.ErrorIs(t, err, staging.ErrNotStaged)
	})

	t.Run("diff create - show diff from empty when item not in AWS", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/new-param"}, staging.Entry{
			Operation: staging.OperationCreate,
			Value:     new("brand-new-value"),
			StagedAt:  time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &diffRunner{
			useCase: &stagingusecase.DiffUseCase{
				// FetchCurrent returns error because item doesn't exist yet
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchCurrentErr: errors.New("parameter not found")},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), diffOptions{name: "/app/new-param"})
		require.NoError(t, err)

		output := stdout.String()
		assert.Contains(t, output, "+brand-new-value")
		// The remote label is the strategy's ServiceName (here the mock's
		// "param"), not a hard-coded "AWS" — this runner serves every provider.
		assert.Contains(t, output, "not in param")
		assert.Contains(t, output, "staged for creation")

		// Verify still staged (not auto-unstaged)
		entry, err := store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/new-param", Namespace: ""})
		require.NoError(t, err)
		assert.Equal(t, staging.OperationCreate, entry.Operation)
	})

	t.Run("diff create with JSON format - item not in AWS", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/new-json"}, staging.Entry{
			Operation: staging.OperationCreate,
			Value:     new(`{"b":2,"a":1}`),
			StagedAt:  time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &diffRunner{
			useCase: &stagingusecase.DiffUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchCurrentErr: errors.New("parameter not found")},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), diffOptions{name: "/app/new-json", parseJSON: true})
		require.NoError(t, err)

		output := stdout.String()
		// JSON should be formatted
		assert.Contains(t, output, `"a"`)
		assert.Contains(t, output, `"b"`)
	})

	t.Run("diff create - auto unstage when item exists in AWS with same value", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/param"}, staging.Entry{
			Operation: staging.OperationCreate,
			Value:     new("same-value"),
			StagedAt:  time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &diffRunner{
			useCase: &stagingusecase.DiffUseCase{
				// Item already exists in AWS with same value
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchCurrentVal: "same-value"},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), diffOptions{name: "/app/param"})
		require.NoError(t, err)
		assert.Contains(t, stderr.String(), "unstaged")
		assert.Contains(t, stderr.String(), "identical")

		// Verify unstaged
		_, err = store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/param", Namespace: ""})
		assert.ErrorIs(t, err, staging.ErrNotStaged)
	})

	t.Run("diff create - show diff when item exists in AWS with different value", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/param"}, staging.Entry{
			Operation: staging.OperationCreate,
			Value:     new("new-value"),
			StagedAt:  time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &diffRunner{
			useCase: &stagingusecase.DiffUseCase{
				// Item already exists in AWS with different value
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchCurrentVal: "old-value"},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), diffOptions{name: "/app/param"})
		require.NoError(t, err)

		output := stdout.String()
		assert.Contains(t, output, "-old-value")
		assert.Contains(t, output, "+new-value")
	})

	t.Run("diff delete - auto unstage when already deleted in AWS", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
			Operation: staging.OperationDelete,
			StagedAt:  time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &diffRunner{
			useCase: &stagingusecase.DiffUseCase{
				// FetchCurrent returns a not-found because the item no longer exists in AWS
				Strategy: &cliFullMockStrategy{
					service:         staging.ServiceParam,
					fetchCurrentErr: fmt.Errorf("%w: parameter not found", provider.ErrNotFound),
				},
				Store: store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), diffOptions{name: "/app/config"})
		require.NoError(t, err)
		assert.Contains(t, stderr.String(), "unstaged")
		assert.Contains(t, stderr.String(), "already deleted")

		// Verify unstaged
		_, err = store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config", Namespace: ""})
		assert.ErrorIs(t, err, staging.ErrNotStaged)
	})
}

// =============================================================================
// editRunner Tests
// =============================================================================

// TestEditRunner_RoundTripLossless exercises the real editor.Open (not a mock)
// so the round-trip-lossless normalization is covered end to end: a baseline
// value that already ends in a newline, opened and saved untouched, must be
// reported as "No changes made." and leave nothing staged.
func TestEditRunner_RoundTripLossless(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Skipping on Windows - requires Unix shell")
	}

	// 'true' is a no-op editor: it saves the tmpfile untouched.
	t.Setenv("EDITOR", "true")
	t.Setenv("VISUAL", "")

	store := testutil.NewMockStore()

	var stdout, stderr bytes.Buffer

	r := &editRunner{
		useCase: &stagingusecase.EditUseCase{
			Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchCurrentVal: "line1\nline2\n"},
			Store:    store,
		},
		stdout:     &stdout,
		stderr:     &stderr,
		openEditor: editor.Open,
	}

	err := r.run(t.Context(), editOptions{name: "/app/config"})
	require.NoError(t, err)
	assert.Contains(t, stdout.String(), "No changes made")

	_, err = store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config", Namespace: ""})
	require.ErrorIs(t, err, staging.ErrNotStaged, "a lossless no-op edit must not stage anything")

	// A new description is a change (#1151).
	require.NoError(t, r.run(t.Context(), editOptions{name: "/app/config", description: "new"}))

	entry, err := store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"})
	require.NoError(t, err)
	assert.Equal(t, "new", lo.FromPtr(entry.Description))
}

func TestEditRunner_Run(t *testing.T) {
	t.Parallel()

	t.Run("edit existing - fetch from AWS", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()

		var stdout, stderr bytes.Buffer

		r := &editRunner{
			useCase: &stagingusecase.EditUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchCurrentVal: "aws-value"},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
			openEditor: func(_ context.Context, current string) (string, error) {
				assert.Equal(t, "aws-value", current)

				return "edited-value", nil
			},
		}

		err := r.run(t.Context(), editOptions{name: "/app/config"})
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "Staged")

		entry, err := store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config", Namespace: ""})
		require.NoError(t, err)
		assert.Equal(t, staging.OperationUpdate, entry.Operation)
		assert.Equal(t, "edited-value", lo.FromPtr(entry.Value))
	})

	t.Run("edit existing - use staged value", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     new("staged-value"),
			StagedAt:  time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &editRunner{
			useCase: &stagingusecase.EditUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchCurrentVal: "aws-value"},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
			openEditor: func(_ context.Context, current string) (string, error) {
				assert.Equal(t, "staged-value", current) // Should use staged, not AWS

				return "new-value", nil
			},
		}

		err := r.run(t.Context(), editOptions{name: "/app/config"})
		require.NoError(t, err)

		entry, err := store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config", Namespace: ""})
		require.NoError(t, err)
		assert.Equal(t, "new-value", lo.FromPtr(entry.Value))
	})

	t.Run("edit existing - use staged create value", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
			Operation: staging.OperationCreate,
			Value:     new("create-value"),
			StagedAt:  time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &editRunner{
			useCase: &stagingusecase.EditUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
			openEditor: func(_ context.Context, current string) (string, error) {
				assert.Equal(t, "create-value", current)

				return "edited-create-value", nil
			},
		}

		err := r.run(t.Context(), editOptions{name: "/app/config"})
		require.NoError(t, err)
	})

	t.Run("edit - no changes", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()

		var stdout, stderr bytes.Buffer

		r := &editRunner{
			useCase: &stagingusecase.EditUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchCurrentVal: "same-value"},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
			openEditor: func(_ context.Context, current string) (string, error) {
				return current, nil // Return unchanged
			},
		}

		err := r.run(t.Context(), editOptions{name: "/app/config"})
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "No changes made")
	})

	t.Run("edit - editor error", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()

		var stdout, stderr bytes.Buffer

		r := &editRunner{
			useCase: &stagingusecase.EditUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchCurrentVal: "value"},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
			openEditor: func(_ context.Context, _ string) (string, error) {
				return "", errors.New("editor crashed")
			},
		}

		err := r.run(t.Context(), editOptions{name: "/app/config"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to edit")
	})

	t.Run("edit - fetch error", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()

		var stdout, stderr bytes.Buffer

		r := &editRunner{
			useCase: &stagingusecase.EditUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchCurrentErr: errors.New("not found")},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
			openEditor: func(_ context.Context, _ string) (string, error) {
				return "value", nil
			},
		}

		err := r.run(t.Context(), editOptions{name: "/app/config"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not found")
	})
}

// =============================================================================
// PushRunner Tests
// =============================================================================

//nolint:funlen // Table-driven test with many cases
func TestApplyRunner_Run(t *testing.T) {
	t.Parallel()

	t.Run("apply all - success", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config1"}, staging.Entry{
			Operation: staging.OperationCreate,
			Value:     new("value1"),
			StagedAt:  time.Now(),
		})

		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config2"}, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     new("value2"),
			StagedAt:  time.Now(),
		})

		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config3"}, staging.Entry{
			Operation: staging.OperationDelete,
			StagedAt:  time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &applyRunner{
			useCase: &stagingusecase.ApplyUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), applyOptions{})
		require.NoError(t, err)

		output := stdout.String()
		assert.Contains(t, output, "Created")
		assert.Contains(t, output, "Updated")
		assert.Contains(t, output, "Deleted")

		// Verify all unstaged
		_, err = store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config1", Namespace: ""})
		require.ErrorIs(t, err, staging.ErrNotStaged)
		_, err = store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config2", Namespace: ""})
		require.ErrorIs(t, err, staging.ErrNotStaged)
		_, err = store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config3", Namespace: ""})
		require.ErrorIs(t, err, staging.ErrNotStaged)
	})

	t.Run("apply single - success", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config1"}, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     new("value1"),
			StagedAt:  time.Now(),
		})

		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config2"}, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     new("value2"),
			StagedAt:  time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &applyRunner{
			useCase: &stagingusecase.ApplyUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), applyOptions{name: "/app/config1"})
		require.NoError(t, err)

		// Only config1 should be unstaged
		_, err = store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config1", Namespace: ""})
		require.ErrorIs(t, err, staging.ErrNotStaged)
		_, err = store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config2", Namespace: ""})
		require.NoError(t, err) // Still staged
	})

	t.Run("apply single - not staged", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		// Stage a different item so we can test "specific item not staged"
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/other"}, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     new("value"),
			StagedAt:  time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &applyRunner{
			useCase: &stagingusecase.ApplyUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), applyOptions{name: "/app/config"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not staged")
	})

	t.Run("apply - nothing staged", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()

		var stdout, stderr bytes.Buffer

		r := &applyRunner{
			useCase: &stagingusecase.ApplyUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), applyOptions{})
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "No")
	})

	t.Run("apply - with failures", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     new("value"),
			StagedAt:  time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &applyRunner{
			useCase: &stagingusecase.ApplyUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam, applyErr: errors.New("apply failed")},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), applyOptions{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed 1")
		assert.Contains(t, stderr.String(), "apply failed")
	})

	t.Run("conflict - create operation (resource already exists)", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/new-config"}, staging.Entry{
			Operation: staging.OperationCreate,
			Value:     new("new-value"),
			StagedAt:  time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &applyRunner{
			useCase: &stagingusecase.ApplyUseCase{
				// FetchLastModified returns non-zero time = resource exists now
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchLastModifiedVal: time.Now()},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), applyOptions{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "conflict")
		assert.Contains(t, stderr.String(), "conflict detected")
	})

	t.Run("conflict - update operation (resource modified after staging)", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		baseTime := time.Now().Add(-time.Hour)
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
			Operation:      staging.OperationUpdate,
			Value:          new("updated-value"),
			StagedAt:       time.Now(),
			BaseModifiedAt: &baseTime,
		})

		var stdout, stderr bytes.Buffer

		r := &applyRunner{
			useCase: &stagingusecase.ApplyUseCase{
				// FetchLastModified returns time AFTER BaseModifiedAt = conflict
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchLastModifiedVal: time.Now()},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), applyOptions{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "conflict")
		assert.Contains(t, stderr.String(), "conflict detected")
	})

	t.Run("conflict - delete operation (resource modified after staging)", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		baseTime := time.Now().Add(-time.Hour)
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
			Operation:      staging.OperationDelete,
			StagedAt:       time.Now(),
			BaseModifiedAt: &baseTime,
		})

		var stdout, stderr bytes.Buffer

		r := &applyRunner{
			useCase: &stagingusecase.ApplyUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchLastModifiedVal: time.Now()},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), applyOptions{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "conflict")
	})

	t.Run("no conflict - update with same time", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		baseTime := time.Now()
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
			Operation:      staging.OperationUpdate,
			Value:          new("updated-value"),
			StagedAt:       time.Now(),
			BaseModifiedAt: &baseTime,
		})

		var stdout, stderr bytes.Buffer

		r := &applyRunner{
			useCase: &stagingusecase.ApplyUseCase{
				// FetchLastModified returns same time as BaseModifiedAt = no conflict
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchLastModifiedVal: baseTime},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), applyOptions{})
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "Updated")
	})

	t.Run("conflict ignored with --ignore-conflicts", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		baseTime := time.Now().Add(-time.Hour)
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
			Operation:      staging.OperationUpdate,
			Value:          new("updated-value"),
			StagedAt:       time.Now(),
			BaseModifiedAt: &baseTime,
		})

		var stdout, stderr bytes.Buffer

		r := &applyRunner{
			useCase: &stagingusecase.ApplyUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchLastModifiedVal: time.Now()},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		// With IgnoreConflicts, apply should proceed despite conflict
		err := r.run(t.Context(), applyOptions{ignoreConflicts: true})
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "Updated")
	})

	t.Run("no conflict - create when resource doesn't exist", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/new-config"}, staging.Entry{
			Operation: staging.OperationCreate,
			Value:     new("new-value"),
			StagedAt:  time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &applyRunner{
			useCase: &stagingusecase.ApplyUseCase{
				// FetchLastModified returns zero time = resource doesn't exist = no conflict
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchLastModifiedVal: time.Time{}},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), applyOptions{})
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "Created")
	})
}

// =============================================================================
// resetRunner Tests
// =============================================================================

//nolint:funlen // Table-driven test with many cases
func TestResetRunner_Run(t *testing.T) {
	t.Parallel()

	t.Run("unstage all - success", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config1"}, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     new("value1"),
			StagedAt:  time.Now(),
		})

		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config2"}, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     new("value2"),
			StagedAt:  time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &resetRunner{
			useCase: &stagingusecase.ResetUseCase{
				Parser: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:  store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), resetOptions{all: true})
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "Unstaged all")
		assert.Contains(t, stdout.String(), "(2)")

		// Verify all unstaged
		_, err = store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config1", Namespace: ""})
		assert.ErrorIs(t, err, staging.ErrNotStaged)
	})

	t.Run("unstage all - nothing staged", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()

		var stdout, stderr bytes.Buffer

		r := &resetRunner{
			useCase: &stagingusecase.ResetUseCase{
				Parser: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:  store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), resetOptions{all: true})
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "No")
	})

	t.Run("unstage single - success", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     new("value"),
			StagedAt:  time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &resetRunner{
			useCase: &stagingusecase.ResetUseCase{
				Parser: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:  store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), resetOptions{spec: "/app/config"})
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "Unstaged")

		_, err = store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config", Namespace: ""})
		assert.ErrorIs(t, err, staging.ErrNotStaged)
	})

	t.Run("unstage single - not staged", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()

		var stdout, stderr bytes.Buffer

		r := &resetRunner{
			useCase: &stagingusecase.ResetUseCase{
				Parser: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:  store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), resetOptions{spec: "/app/config"})
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "not staged")
	})

	t.Run("restore version - success", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()

		var stdout, stderr bytes.Buffer

		fetcher := &cliFullMockStrategy{
			service:          staging.ServiceParam,
			parseSpecVersion: true,
			fetchVersionVal:  "old-value",
			fetchVersionLbl:  "#1",
		}
		r := &resetRunner{
			useCase: &stagingusecase.ResetUseCase{
				Parser:  fetcher,
				Fetcher: fetcher,
				Store:   store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), resetOptions{spec: "/app/config#1"})
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "Restored")
		assert.Contains(t, stdout.String(), "#1")

		entry, err := store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config#1", Namespace: ""})
		require.NoError(t, err)
		assert.Equal(t, "old-value", lo.FromPtr(entry.Value))
	})

	t.Run("restore version - no fetcher", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()

		var stdout, stderr bytes.Buffer

		r := &resetRunner{
			useCase: &stagingusecase.ResetUseCase{
				Parser:  &cliFullMockStrategy{service: staging.ServiceParam, parseSpecVersion: true},
				Fetcher: nil, // No fetcher
				Store:   store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), resetOptions{spec: "/app/config#1"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "reset strategy required")
	})

	t.Run("restore version - fetch error", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()

		var stdout, stderr bytes.Buffer

		fetcher := &cliFullMockStrategy{
			service:          staging.ServiceParam,
			parseSpecVersion: true,
			fetchVersionErr:  errors.New("version not found"),
		}
		r := &resetRunner{
			useCase: &stagingusecase.ResetUseCase{
				Parser:  fetcher,
				Fetcher: fetcher,
				Store:   store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), resetOptions{spec: "/app/config#999"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "version not found")
	})

	t.Run("parse spec error", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()

		var stdout, stderr bytes.Buffer

		r := &resetRunner{
			useCase: &stagingusecase.ResetUseCase{
				Parser: &cliFullMockStrategy{
					service:      staging.ServiceParam,
					parseSpecErr: errors.New("invalid spec"),
				},
				Store: store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), resetOptions{spec: "invalid"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid spec")
	})
}

// =============================================================================
// Edge Cases
// =============================================================================

func TestRunners_SecretService(t *testing.T) {
	t.Parallel()

	t.Run("status runner with Secrets Manager", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceSecret, staging.EntryKey{Name: "my-secret"}, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     new("secret-value"),
			StagedAt:  time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &statusRunner{
			useCase: &stagingusecase.StatusUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceSecret},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), statusOptions{})
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "my-secret")
	})

	t.Run("apply runner with Secrets Manager", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceSecret, staging.EntryKey{Name: "my-secret"}, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     new("secret-value"),
			StagedAt:  time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &applyRunner{
			useCase: &stagingusecase.ApplyUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceSecret},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), applyOptions{})
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "Updated")
	})
}

func TestRunners_DeleteOptions(t *testing.T) {
	t.Parallel()

	t.Run("status with delete options verbose", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceSecret, staging.EntryKey{Name: "my-secret"}, staging.Entry{
			Operation:     staging.OperationDelete,
			StagedAt:      time.Now(),
			DeleteOptions: &staging.DeleteOptions{RecoveryWindow: 14},
		})

		var stdout, stderr bytes.Buffer

		r := &statusRunner{
			useCase: &stagingusecase.StatusUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceSecret, hasDeleteOptions: true},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), statusOptions{name: "my-secret", verbose: true})
		require.NoError(t, err)
		// With verbose, should show delete options
		output := stdout.String()
		assert.Contains(t, output, "my-secret")
	})
}

func TestDiffRunner_OutputMetadata(t *testing.T) {
	t.Parallel()

	t.Run("only the metadata differs", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
			Operation: staging.OperationUpdate, Value: new("{}"), ValueType: domain.ValueTypeSecret, Description: new("new"),
		})

		var stdout, stderr bytes.Buffer

		r := &diffRunner{
			useCase: &stagingusecase.DiffUseCase{
				Strategy: staging.NewAWSParamStrategy(&providermock.Store{
					GetFunc: func(context.Context, string, provider.VersionRef) (*domain.Entry, error) {
						return &domain.Entry{Name: "/app/config", Value: "{}", Type: domain.ValueTypePlaintext}, nil
					},
				}),
				Store: store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		require.NoError(t, r.run(t.Context(), diffOptions{name: "/app/config", parseJSON: true}))
		assert.Equal(t, "/app/config (same value)\nType: String → SecureString\nDescription: new\n", stdout.String())
		assert.Empty(t, stderr.String())
	})

	t.Run("diff with description", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		desc := "Updated config description"
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
			Operation:   staging.OperationUpdate,
			Value:       new("new-value"),
			Description: &desc,
			StagedAt:    time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &diffRunner{
			useCase: &stagingusecase.DiffUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchCurrentVal: "old-value"},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), diffOptions{name: "/app/config"})
		require.NoError(t, err)

		output := stdout.String()
		assert.Contains(t, output, "Description:")
		assert.Contains(t, output, "Updated config description")
	})

	t.Run("diff with tags", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     new("new-value"),
			StagedAt:  time.Now(),
		})

		_ = store.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.TagEntry{
			Add:      map[string]string{"env": "prod", "team": "platform"},
			StagedAt: time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &diffRunner{
			useCase: &stagingusecase.DiffUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchCurrentVal: "old-value"},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), diffOptions{name: "/app/config"})
		require.NoError(t, err)

		output := stdout.String()
		assert.Contains(t, output, "Tags:")
		assert.Contains(t, output, "env=prod")
		assert.Contains(t, output, "team=platform")
	})

	t.Run("diff create with metadata", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		desc := "New parameter"
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/new-param"}, staging.Entry{
			Operation:   staging.OperationCreate,
			Value:       new("brand-new"),
			Description: &desc,
			StagedAt:    time.Now(),
		})

		_ = store.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/new-param"}, staging.TagEntry{
			Add:      map[string]string{"env": "staging"},
			StagedAt: time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &diffRunner{
			useCase: &stagingusecase.DiffUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchCurrentErr: errors.New("not found")},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), diffOptions{name: "/app/new-param"})
		require.NoError(t, err)

		output := stdout.String()
		assert.Contains(t, output, "+brand-new")
		assert.Contains(t, output, "staged for creation")
		assert.Contains(t, output, "Description:")
		assert.Contains(t, output, "New parameter")
		assert.Contains(t, output, "Tags:")
		assert.Contains(t, output, "env=staging")
	})
}

// =============================================================================
// editRunner Additional Tests
// =============================================================================

func TestEditRunner_WithMetadata(t *testing.T) {
	t.Parallel()

	t.Run("edit with description", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()

		var stdout, stderr bytes.Buffer

		r := &editRunner{
			useCase: &stagingusecase.EditUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchCurrentVal: "current"},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), editOptions{
			name:        "/app/config",
			value:       "new-value",
			hasValue:    true,
			description: "Updated description",
		})
		require.NoError(t, err)

		entry, err := store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config", Namespace: ""})
		require.NoError(t, err)
		assert.Equal(t, "Updated description", lo.FromPtr(entry.Description))
	})

	t.Run("edit preserves BaseModifiedAt from AWS", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		awsTime := time.Now().Add(-time.Hour).Truncate(time.Second)

		var stdout, stderr bytes.Buffer

		r := &editRunner{
			useCase: &stagingusecase.EditUseCase{
				Strategy: &cliFullMockStrategy{
					service:              staging.ServiceParam,
					fetchCurrentVal:      "current",
					fetchLastModifiedVal: awsTime,
				},
				Store: store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), editOptions{
			name:     "/app/config",
			value:    "new-value",
			hasValue: true,
		})
		require.NoError(t, err)

		entry, err := store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config", Namespace: ""})
		require.NoError(t, err)
		require.NotNil(t, entry.BaseModifiedAt)
		assert.WithinDuration(t, awsTime, *entry.BaseModifiedAt, time.Second)
	})

	t.Run("edit staged delete operation is blocked", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		// Stage a delete operation
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
			Operation: staging.OperationDelete,
			StagedAt:  time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &editRunner{
			useCase: &stagingusecase.EditUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchCurrentVal: "aws-value"},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
			openEditor: func(_ context.Context, _ string) (string, error) {
				t.Fatal("OpenEditor should not be called when delete is staged")

				return "", nil
			},
		}

		err := r.run(t.Context(), editOptions{name: "/app/config"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "staged for deletion")

		// Entry should still be DELETE
		entry, err := store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config", Namespace: ""})
		require.NoError(t, err)
		assert.Equal(t, staging.OperationDelete, entry.Operation)
	})
}

// TestApplyRunner_UnstageFailureWarns verifies that when the cloud apply
// succeeds but clearing the staged entry afterwards fails, the service-specific
// apply surfaces a warning instead of silently ignoring it (#327).
func TestApplyRunner_UnstageFailureWarns(t *testing.T) {
	t.Parallel()

	t.Run("entry unstage failure warns", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     new("v"),
			StagedAt:  time.Now(),
		})

		store.UnstageEntryErr = errors.New("disk full")

		var stdout, stderr bytes.Buffer

		r := &applyRunner{
			useCase: &stagingusecase.ApplyUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		require.NoError(t, r.run(t.Context(), applyOptions{}))
		assert.Contains(t, stdout.String(), "Updated /app/config")
		assert.Contains(t, stderr.String(), "failed to clear staging for /app/config")
		assert.Contains(t, stderr.String(), "disk full")
	})

	t.Run("tag unstage failure warns", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.TagEntry{
			Add:      map[string]string{"env": "prod"},
			StagedAt: time.Now(),
		})

		store.UnstageTagErr = errors.New("disk full")

		var stdout, stderr bytes.Buffer

		r := &applyRunner{
			useCase: &stagingusecase.ApplyUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		require.NoError(t, r.run(t.Context(), applyOptions{}))
		assert.Contains(t, stdout.String(), "Tagged /app/config")
		assert.Contains(t, stderr.String(), "failed to clear staging for /app/config tags")
	})
}

func TestApplyRunner_WithTags(t *testing.T) {
	t.Parallel()

	t.Run("apply with tags only", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.TagEntry{
			Add:      map[string]string{"env": "prod", "team": "backend"},
			StagedAt: time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &applyRunner{
			useCase: &stagingusecase.ApplyUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), applyOptions{})
		require.NoError(t, err)

		output := stdout.String()
		assert.Contains(t, output, "Tagged")
		assert.Contains(t, output, "+2")
	})

	t.Run("apply with untag keys only", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		removeKeys := make(map[string]struct{})
		removeKeys["deprecated"] = struct{}{}
		removeKeys["old"] = struct{}{}
		_ = store.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.TagEntry{
			Remove:   removeKeys,
			StagedAt: time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &applyRunner{
			useCase: &stagingusecase.ApplyUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), applyOptions{})
		require.NoError(t, err)

		output := stdout.String()
		assert.Contains(t, output, "Tagged")
		assert.Contains(t, output, "-2")
	})

	t.Run("apply with both tags and untag keys", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		removeKeys := make(map[string]struct{})
		removeKeys["deprecated"] = struct{}{}
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     new("new-value"),
			StagedAt:  time.Now(),
		})

		_ = store.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.TagEntry{
			Add:      map[string]string{"env": "prod"},
			Remove:   removeKeys,
			StagedAt: time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &applyRunner{
			useCase: &stagingusecase.ApplyUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), applyOptions{})
		require.NoError(t, err)

		output := stdout.String()
		assert.Contains(t, output, "Updated")
		assert.Contains(t, output, "Tagged")
		assert.Contains(t, output, "+1")
		assert.Contains(t, output, "-1")
	})
}

// stubConfirmer is a confirmer that returns a fixed reply and records whether
// it was asked (so tests can assert the apply flow reached confirmation rather
// than short-circuiting on "no changes staged").
type cliStubConfirmer struct {
	reply   bool
	called  bool
	message string
}

func (c *cliStubConfirmer) Confirm(message string, _ bool) (bool, error) {
	c.called = true
	c.message = message

	return c.reply, nil
}

// TestApplyRunner_RunInteractive_TagOnly covers the service-specific interactive
// apply flow for tag-only staged changes (#329): a staged tag with no staged
// entry must not be reported as "No changes staged", must be counted, and must
// be a valid name-filtered target.
func TestApplyRunner_RunInteractive_TagOnly(t *testing.T) {
	t.Parallel()

	newRunner := func(store *testutil.MockStore, conf *cliStubConfirmer, out, errOut *bytes.Buffer) *applyRunner {
		return &applyRunner{
			useCase: &stagingusecase.ApplyUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			store:     store,
			parser:    &cliFullMockStrategy{service: staging.ServiceParam},
			confirmer: conf,
			stdout:    out,
			stderr:    errOut,
		}
	}

	t.Run("tag-only staged is applied, not reported as no changes", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.TagEntry{
			Add:      map[string]string{"env": "prod"},
			StagedAt: time.Now(),
		})

		var stdout, stderr bytes.Buffer

		conf := &cliStubConfirmer{reply: true}
		require.NoError(t, newRunner(store, conf, &stdout, &stderr).runInteractive(t.Context(), applyOptions{}))

		assert.True(t, conf.called, "expected confirmation to be asked")
		assert.Contains(t, conf.message, "1 staged")
		assert.NotContains(t, stdout.String(), "No param changes staged")
		assert.Contains(t, stdout.String(), "Tagged")
	})

	t.Run("name-filtered apply accepts a tag-only name", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.TagEntry{
			Add:      map[string]string{"env": "prod"},
			StagedAt: time.Now(),
		})

		var stdout, stderr bytes.Buffer

		conf := &cliStubConfirmer{reply: true}
		err := newRunner(store, conf, &stdout, &stderr).runInteractive(t.Context(), applyOptions{name: "/app/config"})
		require.NoError(t, err)
		assert.True(t, conf.called)
	})

	t.Run("empty store still reports no changes", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()

		var stdout, stderr bytes.Buffer

		conf := &cliStubConfirmer{reply: true}
		require.NoError(t, newRunner(store, conf, &stdout, &stderr).runInteractive(t.Context(), applyOptions{}))

		assert.False(t, conf.called, "empty store must short-circuit before confirmation")
		assert.Contains(t, stdout.String(), "No param changes staged")
	})
}

// TestApplyRunner_RunInteractive_ProviderLabel verifies the confirmation prompt
// names the provider the runner is configured for, and falls back to "remote"
// when no label is set (the shared runner serves every provider).
func TestApplyRunner_RunInteractive_ProviderLabel(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		label, want string
	}{
		{label: "Google Cloud", want: "to Google Cloud?"},
		{label: "", want: "to remote?"},
	} {
		t.Run(tt.want, func(t *testing.T) {
			t.Parallel()

			store := testutil.NewMockStore()
			_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
				Operation: staging.OperationUpdate,
				Value:     new("v"),
				StagedAt:  time.Now(),
			})

			var stdout, stderr bytes.Buffer

			conf := &cliStubConfirmer{reply: false}
			r := &applyRunner{
				useCase:       &stagingusecase.ApplyUseCase{Strategy: &cliFullMockStrategy{service: staging.ServiceParam}, Store: store},
				store:         store,
				parser:        &cliFullMockStrategy{service: staging.ServiceParam},
				providerLabel: tt.label,
				confirmer:     conf,
				stdout:        &stdout,
				stderr:        &stderr,
			}
			require.NoError(t, r.runInteractive(t.Context(), applyOptions{}))
			assert.Contains(t, conf.message, tt.want)
			assert.NotContains(t, conf.message, "AWS")
		})
	}
}

// TestApplyRunner_RunInteractive_ReadsPrompterStdin verifies that the
// interactive apply flow reads its yes/no confirmation from the Prompter's
// Stdin reader (which the command wires to cmd.Root().Reader, #332) rather than
// from the process's os.Stdin. It feeds a bytes reader as Prompter.Stdin and
// asserts that declining aborts the apply and confirming performs it.
func TestApplyRunner_RunInteractive_ReadsPrompterStdin(t *testing.T) {
	t.Parallel()

	newRunner := func(store *testutil.MockStore, stdin io.Reader, out, errOut *bytes.Buffer) *applyRunner {
		return &applyRunner{
			useCase: &stagingusecase.ApplyUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			store:  store,
			parser: &cliFullMockStrategy{service: staging.ServiceParam},
			confirmer: &confirm.Prompter{
				Stdin:  stdin,
				Stdout: out,
				Stderr: errOut,
			},
			skipConfirm: false,
			stdout:      out,
			stderr:      errOut,
		}
	}

	t.Run("declines when reader says no", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.TagEntry{
			Add:      map[string]string{"env": "prod"},
			StagedAt: time.Now(),
		})

		var stdout, stderr bytes.Buffer

		err := newRunner(store, bytes.NewBufferString("n\n"), &stdout, &stderr).
			runInteractive(t.Context(), applyOptions{})
		require.NoError(t, err)

		// Declined: no apply happened, so the tag remains staged.
		assert.NotContains(t, stdout.String(), "Tagged")

		_, err = store.GetTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"})
		require.NoError(t, err)
	})

	t.Run("applies when reader says yes", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.TagEntry{
			Add:      map[string]string{"env": "prod"},
			StagedAt: time.Now(),
		})

		var stdout, stderr bytes.Buffer

		err := newRunner(store, bytes.NewBufferString("y\n"), &stdout, &stderr).
			runInteractive(t.Context(), applyOptions{})
		require.NoError(t, err)

		// Confirmed: apply happened and the tag was unstaged.
		assert.Contains(t, stdout.String(), "Tagged")

		_, err = store.GetTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"})
		assert.Equal(t, staging.ErrNotStaged, err)
	})
}

// =============================================================================
// statusRunner Tag Tests
// =============================================================================

func TestStatusRunner_WithTagEntries(t *testing.T) {
	t.Parallel()

	t.Run("show single - tag entry only", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.TagEntry{
			Add:      map[string]string{"env": "prod", "team": "backend"},
			StagedAt: time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &statusRunner{
			useCase: &stagingusecase.StatusUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), statusOptions{name: "/app/config"})
		require.NoError(t, err)

		output := stdout.String()
		assert.Contains(t, output, "/app/config")
		assert.Contains(t, output, "T") // Tag indicator
		assert.Contains(t, output, "+2 tag(s)")
	})

	t.Run("show single - tag entry with remove", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		removeKeys := map[string]struct{}{"deprecated": {}, "old": {}}
		_ = store.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.TagEntry{
			Add:      map[string]string{"env": "prod"},
			Remove:   removeKeys,
			StagedAt: time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &statusRunner{
			useCase: &stagingusecase.StatusUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), statusOptions{name: "/app/config"})
		require.NoError(t, err)

		output := stdout.String()
		assert.Contains(t, output, "+1 tag(s)")
		assert.Contains(t, output, "-2 tag(s)")
	})

	t.Run("show single - tag entry with verbose", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		removeKeys := map[string]struct{}{"deprecated": {}}
		_ = store.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.TagEntry{
			Add:      map[string]string{"env": "prod"},
			Remove:   removeKeys,
			StagedAt: time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &statusRunner{
			useCase: &stagingusecase.StatusUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), statusOptions{name: "/app/config", verbose: true})
		require.NoError(t, err)

		output := stdout.String()
		assert.Contains(t, output, "+ env=prod")
		assert.Contains(t, output, "- deprecated")
	})

	t.Run("show all - multiple tag entries", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config1"}, staging.TagEntry{
			Add:      map[string]string{"env": "prod"},
			StagedAt: time.Now(),
		})

		_ = store.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config2"}, staging.TagEntry{
			Add:      map[string]string{"env": "dev"},
			StagedAt: time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &statusRunner{
			useCase: &stagingusecase.StatusUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), statusOptions{})
		require.NoError(t, err)

		output := stdout.String()
		assert.Contains(t, output, "Staged")
		assert.Contains(t, output, "(2)")
		assert.Contains(t, output, "/app/config1")
		assert.Contains(t, output, "/app/config2")
	})

	t.Run("show all - mixed entries and tags", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/value"}, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     new("new-value"),
			StagedAt:  time.Now(),
		})

		_ = store.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/tags"}, staging.TagEntry{
			Add:      map[string]string{"env": "prod"},
			StagedAt: time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &statusRunner{
			useCase: &stagingusecase.StatusUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), statusOptions{})
		require.NoError(t, err)

		output := stdout.String()
		assert.Contains(t, output, "(2)") // 1 entry + 1 tag
		assert.Contains(t, output, "/app/value")
		assert.Contains(t, output, "/app/tags")
	})

	t.Run("show all - tag entries with verbose", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		removeKeys := map[string]struct{}{"old": {}}
		_ = store.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.TagEntry{
			Add:      map[string]string{"env": "prod"},
			Remove:   removeKeys,
			StagedAt: time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &statusRunner{
			useCase: &stagingusecase.StatusUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), statusOptions{verbose: true})
		require.NoError(t, err)

		output := stdout.String()
		assert.Contains(t, output, "+ env=prod")
		assert.Contains(t, output, "- old")
	})
}

func TestDeleteRunner_Run(t *testing.T) {
	t.Parallel()

	t.Run("delete SSM parameter", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()

		var stdout, stderr bytes.Buffer

		r := &deleteRunner{
			useCase: &stagingusecase.DeleteUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchLastModifiedVal: time.Now()},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), deleteOptions{name: "/app/config"})
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "Staged for deletion: /app/config")

		entry, err := store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config", Namespace: ""})
		require.NoError(t, err)
		assert.Equal(t, staging.OperationDelete, entry.Operation)
		assert.Nil(t, entry.DeleteOptions) // SSM has no delete options
	})

	t.Run("delete secret with recovery window", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()

		var stdout, stderr bytes.Buffer

		r := &deleteRunner{
			useCase: &stagingusecase.DeleteUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceSecret, hasDeleteOptions: true, fetchLastModifiedVal: time.Now()},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), deleteOptions{
			name:           "my-secret",
			recoveryWindow: 14,
		})
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "Staged for deletion (14-day recovery): my-secret")

		entry, err := store.GetEntry(t.Context(), staging.ServiceSecret, staging.EntryKey{Name: "my-secret", Namespace: ""})
		require.NoError(t, err)
		assert.Equal(t, staging.OperationDelete, entry.Operation)
		require.NotNil(t, entry.DeleteOptions)
		assert.Equal(t, 14, entry.DeleteOptions.RecoveryWindow)
		assert.False(t, entry.DeleteOptions.Force)
	})

	t.Run("delete secret with force", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()

		var stdout, stderr bytes.Buffer

		r := &deleteRunner{
			useCase: &stagingusecase.DeleteUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceSecret, hasDeleteOptions: true, fetchLastModifiedVal: time.Now()},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), deleteOptions{
			name:  "my-secret",
			force: true,
		})
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "Staged for immediate deletion: my-secret")

		entry, err := store.GetEntry(t.Context(), staging.ServiceSecret, staging.EntryKey{Name: "my-secret", Namespace: ""})
		require.NoError(t, err)
		assert.Equal(t, staging.OperationDelete, entry.Operation)
		require.NotNil(t, entry.DeleteOptions)
		assert.True(t, entry.DeleteOptions.Force)
	})

	t.Run("delete with fetch error", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()

		var stdout, stderr bytes.Buffer

		r := &deleteRunner{
			useCase: &stagingusecase.DeleteUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchLastModifiedErr: errors.New("not found")},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), deleteOptions{name: "/app/config"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not found")
	})

	t.Run("delete secret with invalid recovery window", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()

		var stdout, stderr bytes.Buffer

		r := &deleteRunner{
			useCase: &stagingusecase.DeleteUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceSecret, hasDeleteOptions: true, fetchLastModifiedVal: time.Now()},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), deleteOptions{
			name:           "my-secret",
			recoveryWindow: 5, // Invalid: must be 7-30
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "recovery window must be between 7 and 30 days")
	})

	t.Run("delete staged CREATE - unstages instead of delete", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()

		// Pre-stage a CREATE operation
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/new-config"}, staging.Entry{
			Operation: staging.OperationCreate,
			Value:     new("new-value"),
			StagedAt:  time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &deleteRunner{
			useCase: &stagingusecase.DeleteUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), deleteOptions{name: "/app/new-config"})
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "Unstaged creation: /app/new-config")

		// Verify entry was unstaged (not converted to delete)
		_, err = store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/new-config", Namespace: ""})
		assert.ErrorIs(t, err, staging.ErrNotStaged)
	})
}

// =============================================================================
// editRunner Skipped/Unstaged Tests
// =============================================================================

func TestEditRunner_Skipped_Unstaged(t *testing.T) {
	t.Parallel()

	t.Run("edit skipped - same as AWS", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()

		var stdout, stderr bytes.Buffer

		r := &editRunner{
			useCase: &stagingusecase.EditUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchCurrentVal: "aws-value"},
				Store:    store,
			},
			providerLabel: "AWS",
			stdout:        &stdout,
			stderr:        &stderr,
		}

		// Edit with value that matches AWS - should be skipped
		err := r.run(t.Context(), editOptions{
			name:     "/app/config",
			value:    "aws-value", // Same as current AWS value
			hasValue: true,
		})
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "Skipped /app/config (same as AWS)")

		// Verify nothing was staged
		_, err = store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config", Namespace: ""})
		assert.ErrorIs(t, err, staging.ErrNotStaged)
	})

	t.Run("edit unstaged - reverted to AWS", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()

		// Pre-stage an UPDATE operation
		_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     new("staged-value"),
			StagedAt:  time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &editRunner{
			useCase: &stagingusecase.EditUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchCurrentVal: "aws-value"},
				Store:    store,
			},
			providerLabel: "AWS",
			stdout:        &stdout,
			stderr:        &stderr,
		}

		// Edit back to AWS value - should auto-unstage
		err := r.run(t.Context(), editOptions{
			name:     "/app/config",
			value:    "aws-value", // Reverted to AWS value
			hasValue: true,
		})
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "Unstaged /app/config (reverted to AWS)")

		// Verify entry was unstaged
		_, err = store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config", Namespace: ""})
		assert.ErrorIs(t, err, staging.ErrNotStaged)
	})
}

// =============================================================================
// resetRunner Skipped Tests
// =============================================================================

func TestResetRunner_Skipped(t *testing.T) {
	t.Parallel()

	t.Run("restore version skipped - same as current AWS", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()

		var stdout, stderr bytes.Buffer
		// Fetcher returns version value that matches current AWS value
		fetcher := &cliFullMockStrategy{
			service:          staging.ServiceParam,
			parseSpecVersion: true,
			fetchVersionVal:  "current-value", // Version value
			fetchVersionLbl:  "#3",
			fetchCurrentVal:  "current-value", // Same as version - triggers skip
		}
		r := &resetRunner{
			useCase: &stagingusecase.ResetUseCase{
				Parser:  fetcher,
				Fetcher: fetcher,
				Store:   store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), resetOptions{spec: "/app/config#3"})
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "Skipped /app/config#3 (version #3 matches current value)")

		// Verify nothing was staged (auto-skipped)
		_, err = store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config#3", Namespace: ""})
		assert.ErrorIs(t, err, staging.ErrNotStaged)
	})
}

// =============================================================================
// diffRunner Tag Entry Tests
// =============================================================================

func TestDiffRunner_TagEntries(t *testing.T) {
	t.Parallel()

	t.Run("diff tag entry with add and remove", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		removeKeys := map[string]struct{}{"deprecated": {}, "old": {}}
		_ = store.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.TagEntry{
			Add:      map[string]string{"env": "prod", "team": "platform"},
			Remove:   removeKeys,
			StagedAt: time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &diffRunner{
			useCase: &stagingusecase.DiffUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), diffOptions{name: "/app/config"})
		require.NoError(t, err)

		output := stdout.String()
		assert.Contains(t, output, "Tags:")
		assert.Contains(t, output, "+")
		assert.Contains(t, output, "-")
	})

	t.Run("diff tag entry with add only", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.TagEntry{
			Add:      map[string]string{"env": "prod"},
			StagedAt: time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &diffRunner{
			useCase: &stagingusecase.DiffUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), diffOptions{name: "/app/config"})
		require.NoError(t, err)

		output := stdout.String()
		assert.Contains(t, output, "Tags:")
		assert.Contains(t, output, "env=prod")
	})

	t.Run("diff tag entry with remove only", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		removeKeys := map[string]struct{}{"deprecated": {}}
		_ = store.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.TagEntry{
			Remove:   removeKeys,
			StagedAt: time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &diffRunner{
			useCase: &stagingusecase.DiffUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), diffOptions{name: "/app/config"})
		require.NoError(t, err)

		output := stdout.String()
		assert.Contains(t, output, "Tags:")
		assert.Contains(t, output, "-")
		assert.Contains(t, output, "deprecated")
	})

	t.Run("diff multiple tag entries", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config1"}, staging.TagEntry{
			Add:      map[string]string{"env": "prod"},
			StagedAt: time.Now(),
		})

		_ = store.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config2"}, staging.TagEntry{
			Add:      map[string]string{"env": "dev"},
			StagedAt: time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &diffRunner{
			useCase: &stagingusecase.DiffUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), diffOptions{})
		require.NoError(t, err)

		output := stdout.String()
		assert.Contains(t, output, "/app/config1")
		assert.Contains(t, output, "/app/config2")
	})
}

// =============================================================================
// Status Runner Remove-Only Tag Tests
// =============================================================================

func TestStatusRunner_RemoveOnlyTag(t *testing.T) {
	t.Parallel()

	t.Run("show single - tag entry with remove only", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		removeKeys := map[string]struct{}{"deprecated": {}, "old": {}}
		_ = store.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.TagEntry{
			Remove:   removeKeys,
			StagedAt: time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &statusRunner{
			useCase: &stagingusecase.StatusUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), statusOptions{name: "/app/config"})
		require.NoError(t, err)

		output := stdout.String()
		assert.Contains(t, output, "T") // Tag indicator
		assert.Contains(t, output, "-2 tag(s)")
	})

	t.Run("show single - tag entry with verbose remove only", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		removeKeys := map[string]struct{}{"deprecated": {}, "old": {}}
		_ = store.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.TagEntry{
			Remove:   removeKeys,
			StagedAt: time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &statusRunner{
			useCase: &stagingusecase.StatusUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), statusOptions{name: "/app/config", verbose: true})
		require.NoError(t, err)

		output := stdout.String()
		assert.Contains(t, output, "- deprecated")
		assert.Contains(t, output, "- old")
	})
}

// =============================================================================
// Apply formatTagApplySummary Edge Cases
// =============================================================================

func TestApplyRunner_TagSummaryEdgeCases(t *testing.T) {
	t.Parallel()

	t.Run("apply with add tags only summary", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		_ = store.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.TagEntry{
			Add:      map[string]string{"env": "prod", "team": "backend"},
			StagedAt: time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &applyRunner{
			useCase: &stagingusecase.ApplyUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), applyOptions{})
		require.NoError(t, err)

		output := stdout.String()
		assert.Contains(t, output, "Tagged")
		assert.Contains(t, output, "+2")
	})

	t.Run("apply with remove tags only summary", func(t *testing.T) {
		t.Parallel()

		store := testutil.NewMockStore()
		removeKeys := map[string]struct{}{"deprecated": {}, "old": {}, "obsolete": {}}
		_ = store.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.TagEntry{
			Remove:   removeKeys,
			StagedAt: time.Now(),
		})

		var stdout, stderr bytes.Buffer

		r := &applyRunner{
			useCase: &stagingusecase.ApplyUseCase{
				Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
				Store:    store,
			},
			stdout: &stdout,
			stderr: &stderr,
		}

		err := r.run(t.Context(), applyOptions{})
		require.NoError(t, err)

		output := stdout.String()
		assert.Contains(t, output, "Tagged")
		assert.Contains(t, output, "-3")
	})
}

// TestApplyRunner_Namespaces verifies that a key staged under several App
// Configuration namespaces is reported once per namespace, each line carrying
// its namespace badge, rather than collapsing into one line per name.
func TestApplyRunner_Namespaces(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()

	for _, ns := range []string{"", "prod"} {
		key := staging.EntryKey{Name: "/app/config", Namespace: ns}
		require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, key, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     new("new-value"),
			StagedAt:  time.Now(),
		}))
		require.NoError(t, store.StageTag(t.Context(), staging.ServiceParam, key, staging.TagEntry{
			Add:      map[string]string{"env": "prod"},
			StagedAt: time.Now(),
		}))
	}

	var stdout, stderr bytes.Buffer

	r := &applyRunner{
		useCase: &stagingusecase.ApplyUseCase{
			Strategy: &cliFullMockStrategy{service: staging.ServiceParam},
			Store:    store,
		},
		stdout: &stdout,
		stderr: &stderr,
	}

	err := r.run(t.Context(), applyOptions{})
	require.NoError(t, err)

	output := stdout.String()
	assert.Contains(t, output, "Updated /app/config\n")
	assert.Contains(t, output, "Updated /app/config [prod]\n")
	assert.Contains(t, output, "Tagged /app/config [+1]\n")
	assert.Contains(t, output, "Tagged /app/config [prod] [+1]\n")
	assert.Less(t, strings.Index(output, "Updated /app/config\n"), strings.Index(output, "Updated /app/config [prod]\n"))
}

// TestApplyRunner_NamespacedFailure verifies that a failed apply names the
// namespace it failed under, for both value and tag changes.
func TestApplyRunner_NamespacedFailure(t *testing.T) {
	t.Parallel()

	key := staging.EntryKey{Name: "/app/config", Namespace: "prod"}
	store := testutil.NewMockStore()
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, key, staging.Entry{
		Operation: staging.OperationUpdate,
		Value:     new("new-value"),
		StagedAt:  time.Now(),
	}))
	require.NoError(t, store.StageTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/tagged", Namespace: "prod"}, staging.TagEntry{
		Add:      map[string]string{"env": "prod"},
		StagedAt: time.Now(),
	}))

	var stdout, stderr bytes.Buffer

	r := &applyRunner{
		useCase: &stagingusecase.ApplyUseCase{
			Strategy: &cliFullMockStrategy{service: staging.ServiceParam, applyErr: errors.New("boom"), applyTagsErr: errors.New("tag boom")},
			Store:    store,
		},
		stdout: &stdout,
		stderr: &stderr,
	}

	err := r.run(t.Context(), applyOptions{})
	require.Error(t, err)
	assert.Contains(t, stderr.String(), "/app/config [prod]: boom")
	assert.Contains(t, stderr.String(), "/app/tagged [prod] (tags): tag boom")
}

// TestDiffRunner_NamespacedAutoUnstage verifies that the auto-unstaged warning
// names the namespace of the entry it unstaged.
func TestDiffRunner_NamespacedAutoUnstage(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config", Namespace: "prod"}, staging.Entry{
		Operation: staging.OperationUpdate,
		Value:     new("same-value"),
		StagedAt:  time.Now(),
	}))

	var stdout, stderr bytes.Buffer

	r := &diffRunner{
		useCase: &stagingusecase.DiffUseCase{
			Strategy: &cliFullMockStrategy{service: staging.ServiceParam, fetchCurrentVal: "same-value"},
			Store:    store,
		},
		stdout: &stdout,
		stderr: &stderr,
	}

	require.NoError(t, r.run(t.Context(), diffOptions{}))
	assert.Contains(t, stderr.String(), "unstaged /app/config [prod]: identical")
}
