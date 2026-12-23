package staging_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mpyw/suve/internal/domain"
	"github.com/mpyw/suve/internal/provider"
	"github.com/mpyw/suve/internal/provider/providermock"
	"github.com/mpyw/suve/internal/staging"
	"github.com/mpyw/suve/internal/staging/store/testutil"
	usecase "github.com/mpyw/suve/internal/usecase/staging"
)

const applyLeftoverName = "/app/item"

var errApplyLeftover = errors.New("denied")

// applyLeftoverRemote is one resource at a provider that can fail a value write or
// a tag write. Every write moves its modified time.
type applyLeftoverRemote struct {
	entry *domain.Entry
	clock time.Time
	// failValue and failTags fail the write; failValueLate fails it once the value is
	// written.
	failValue, failValueLate, failTags bool
	// between runs after the last write of an apply, as somebody else.
	between func()
	getErr  error
	tagged  int
}

func (r *applyLeftoverRemote) write(value string) {
	r.clock = r.clock.Add(time.Minute)
	r.entry = &domain.Entry{Name: applyLeftoverName, Value: value, Modified: lo.ToPtr(r.clock)}
}

func (r *applyLeftoverRemote) strategy() staging.FullStrategy {
	put := func(
		_ context.Context, _, value string, _ domain.ValueType, _ string, _ ...provider.WriteOption,
	) (domain.Version, error) {
		if r.failValue {
			return domain.Version{}, errApplyLeftover
		}

		r.write(value)

		if r.failValueLate {
			return domain.Version{}, errApplyLeftover
		}

		return domain.Version{}, nil
	}

	return staging.NewAWSParamStrategy(&providermock.Store{
		GetFunc: func(context.Context, string, provider.VersionRef) (*domain.Entry, error) {
			switch {
			case r.getErr != nil:
				return nil, r.getErr
			case r.entry == nil:
				return nil, provider.ErrNotFound
			}

			return lo.ToPtr(*r.entry), nil
		},
		CreateFunc: put,
		PutFunc:    put,
		TagFunc: func(context.Context, string, map[string]string) error {
			if r.between != nil {
				defer r.between()
			}

			if r.failTags {
				return errApplyLeftover
			}

			r.tagged++

			return nil
		},
	})
}

func applyLeftoverRun(t *testing.T, r *applyLeftoverRemote, store *testutil.MockStore) (*usecase.ApplyOutput, error) {
	t.Helper()

	return (&usecase.ApplyUseCase{Strategy: r.strategy(), Store: store}).Execute(t.Context(), usecase.ApplyInput{})
}

func applyLeftoverStage(t *testing.T, r *applyLeftoverRemote) *testutil.MockStore {
	t.Helper()

	store := testutil.NewMockStore()
	key := staging.EntryKey{Name: applyLeftoverName}

	var err error
	if r.entry == nil {
		_, err = (&usecase.AddUseCase{Strategy: r.strategy(), Store: store}).
			Execute(t.Context(), usecase.AddInput{Key: key, Value: "mine"})
	} else {
		_, err = (&usecase.EditUseCase{Strategy: r.strategy(), Store: store}).
			Execute(t.Context(), usecase.EditInput{Key: key, Value: "mine"})
	}

	require.NoError(t, err)

	_, err = (&usecase.TagUseCase{Strategy: r.strategy(), Store: store}).
		Tag(t.Context(), usecase.TagInput{Key: key, Tags: map[string]string{"env": "dev"}})
	require.NoError(t, err)

	return store
}

func TestApplyLeftover_RetryAfterPartialFailure(t *testing.T) {
	t.Parallel()

	existing := func() *applyLeftoverRemote {
		r := &applyLeftoverRemote{clock: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
		r.write("old")

		return r
	}
	missing := func() *applyLeftoverRemote {
		return &applyLeftoverRemote{clock: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	}

	tests := []struct {
		name         string
		remote       *applyLeftoverRemote
		first        func(r *applyLeftoverRemote) // Sets how the first apply fails
		then         func(r *applyLeftoverRemote) // What happens before the second apply
		wantConflict bool
	}{
		{
			name: "update applied, tags failed", remote: existing(),
			first: func(r *applyLeftoverRemote) { r.failTags = true },
		},
		{
			name: "create applied, tags failed", remote: missing(),
			first: func(r *applyLeftoverRemote) { r.failTags = true },
		},

		{
			name: "update failed after the value was written", remote: existing(),
			first: func(r *applyLeftoverRemote) { r.failValueLate = true },
		},
		{
			name: "update failed after the value was written, later write by somebody else", remote: existing(),
			first:        func(r *applyLeftoverRemote) { r.failValueLate = true },
			then:         func(r *applyLeftoverRemote) { r.write("theirs") },
			wantConflict: true,
		},
		{
			name: "update failed before anything was written", remote: existing(),
			first: func(r *applyLeftoverRemote) { r.failValue = true },
		},
		{
			name: "update failed, later write by somebody else", remote: existing(),
			first:        func(r *applyLeftoverRemote) { r.failValue = true },
			then:         func(r *applyLeftoverRemote) { r.write("theirs") },
			wantConflict: true,
		},
		{
			name: "create failed", remote: missing(),
			first: func(r *applyLeftoverRemote) { r.failValue = true },
		},
		{
			name: "update applied, tags failed, later write by somebody else", remote: existing(),
			first:        func(r *applyLeftoverRemote) { r.failTags = true },
			then:         func(r *applyLeftoverRemote) { r.write("theirs") },
			wantConflict: true,
		},
		{
			name: "create applied, tags failed, later write by somebody else", remote: missing(),
			first:        func(r *applyLeftoverRemote) { r.failTags = true },
			then:         func(r *applyLeftoverRemote) { r.write("theirs") },
			wantConflict: true,
		},
		{
			name: "update applied, tags failed, somebody else wrote during the apply", remote: existing(),
			first: func(r *applyLeftoverRemote) {
				r.failTags = true
				r.between = func() { r.write("theirs") }
			},
			wantConflict: true,
		},
		{
			name: "create applied, tags failed, somebody else wrote during the apply", remote: missing(),
			first: func(r *applyLeftoverRemote) {
				r.failTags = true
				r.between = func() { r.write("theirs") }
			},
			wantConflict: true,
		},

		{
			name: "create applied, tags failed, remote unreadable afterwards", remote: missing(),
			first: func(r *applyLeftoverRemote) {
				r.failTags = true
				r.between = func() { r.getErr = errApplyLeftover }
			},
			wantConflict: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := tt.remote
			store := applyLeftoverStage(t, r)

			tt.first(r)

			_, err := applyLeftoverRun(t, r, store)
			require.Error(t, err)
			assert.Zero(t, r.tagged, "tags are applied only after their value")

			r.failValue, r.failValueLate, r.failTags, r.between, r.getErr = false, false, false, nil, nil
			if tt.then != nil {
				tt.then(r)
			}

			out, err := applyLeftoverRun(t, r, store)

			if tt.wantConflict {
				require.ErrorContains(t, err, "1 conflict(s) detected")
				assert.Equal(t, []usecase.ApplyConflict{{Key: staging.EntryKey{Name: applyLeftoverName}}}, out.Conflicts)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, "mine", r.entry.Value)
			assert.Equal(t, 1, r.tagged)

			state, err := store.Drain(t.Context(), staging.ServiceParam, true)
			require.NoError(t, err)
			assert.True(t, state.IsEmpty())
		})
	}
}

func TestApplyLeftover_ReportsStoreFailure(t *testing.T) {
	t.Parallel()

	r := &applyLeftoverRemote{failTags: true}
	store := applyLeftoverStage(t, r)
	store.StageTagErr = errors.New("disk full")

	out, err := applyLeftoverRun(t, r, store)
	require.Error(t, err)
	require.Len(t, out.TagResults, 1)
	require.ErrorIs(t, out.TagResults[0].Error, errApplyLeftover)
	require.ErrorContains(t, out.TagResults[0].Error, "failed to update the staged change: disk full")
}

// TestApplyLeftover_KeepsProviderError checks that the error of a failed tag write is
// reported alone when its base was moved.
func TestApplyLeftover_KeepsProviderError(t *testing.T) {
	t.Parallel()

	r := &applyLeftoverRemote{failTags: true}

	out, err := applyLeftoverRun(t, r, applyLeftoverStage(t, r))
	require.Error(t, err)
	require.Len(t, out.TagResults, 1)
	assert.Equal(t, errApplyLeftover.Error(), out.TagResults[0].Error.Error())
}

func TestApplyLeftover_AllServicesRetry(t *testing.T) {
	t.Parallel()

	r := &applyLeftoverRemote{failTags: true}
	r.write("old")

	store := applyLeftoverStage(t, r)
	uc := &usecase.GlobalApplyUseCase{Services: []*usecase.ApplyUseCase{{Strategy: r.strategy(), Store: store}}}

	_, err := uc.Execute(t.Context(), usecase.GlobalApplyInput{})
	require.ErrorContains(t, err, "applied 1, failed 1")

	r.failTags = false

	_, err = uc.Execute(t.Context(), usecase.GlobalApplyInput{})
	require.NoError(t, err)
	assert.Equal(t, 1, r.tagged)
}

// TestApplyLeftover_Namespace checks that a leftover is compared with the remote
// of its own namespace, which holds the staged value, and not the default one.
func TestApplyLeftover_Namespace(t *testing.T) {
	t.Parallel()

	key := staging.EntryKey{Name: applyLeftoverName, Namespace: "dev"}
	other, r := &applyLeftoverRemote{}, &applyLeftoverRemote{failTags: true}
	other.write("other")
	r.write("old")

	base := *r.entry.Modified
	store := testutil.NewMockStore()
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, key, staging.Entry{
		Operation: staging.OperationUpdate, Value: lo.ToPtr("mine"), BaseModifiedAt: &base,
	}))
	require.NoError(t, store.StageTag(t.Context(), staging.ServiceParam, key, staging.TagEntry{
		Add: map[string]string{"env": "dev"}, BaseModifiedAt: &base,
	}))

	_, err := (&usecase.ApplyUseCase{
		Strategy: other.strategy(), Store: store,
		StrategyFor: func(namespace string) (staging.ApplyStrategy, error) {
			return lo.Ternary(namespace == "dev", r, other).strategy(), nil
		},
	}).Execute(t.Context(), usecase.ApplyInput{})
	require.Error(t, err)

	tag, err := store.GetTag(t.Context(), staging.ServiceParam, key)
	require.NoError(t, err)
	assert.Equal(t, r.entry.Modified, tag.BaseModifiedAt)
}
