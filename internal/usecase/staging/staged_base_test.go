package staging_test

import (
	"context"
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
	"github.com/mpyw/suve/internal/staging/transition"
	usecase "github.com/mpyw/suve/internal/usecase/staging"
)

func stagedBaseKey() staging.EntryKey { return staging.EntryKey{Name: "/app/item"} }

// stagedBaseRemote is one parameter whose every write moves its modified time.
type stagedBaseRemote struct {
	entry    *domain.Entry
	versions map[string]string
	clock    time.Time
	putType  domain.ValueType
}

func (r *stagedBaseRemote) write(value string) {
	r.clock = r.clock.Add(time.Minute)
	r.entry = &domain.Entry{Name: stagedBaseKey().Name, Value: value, Type: domain.ValueTypePlaintext, Modified: lo.ToPtr(r.clock)}
}

func (r *stagedBaseRemote) strategy() staging.FullStrategy {
	return staging.NewAWSParamStrategy(&providermock.Store{
		ResolveFunc: func(_ context.Context, _, suffix string) (provider.VersionRef, error) {
			return provider.NewVersionRef(suffix), nil
		},
		GetFunc: func(_ context.Context, name string, ref provider.VersionRef) (*domain.Entry, error) {
			if value, ok := r.versions[ref.ID()]; ok {
				return &domain.Entry{Name: name, Value: value, Type: domain.ValueTypePlaintext}, nil
			}

			if r.entry == nil {
				return nil, provider.ErrNotFound
			}

			return lo.ToPtr(*r.entry), nil
		},
		PutFunc: func(
			_ context.Context, _, value string, valueType domain.ValueType, _ string, _ ...provider.WriteOption,
		) (domain.Version, error) {
			r.write(value)
			r.putType = valueType

			return domain.Version{}, nil
		},
		TagFunc: func(context.Context, string, map[string]string) error { return nil },
	})
}

func stagedBaseTag(t *testing.T, r *stagedBaseRemote, store *testutil.MockStore) error {
	t.Helper()

	_, err := (&usecase.TagUseCase{Strategy: r.strategy(), Store: store}).
		Tag(t.Context(), usecase.TagInput{Key: stagedBaseKey(), Tags: map[string]string{"env": "dev"}})

	return err
}

func stagedBaseApply(t *testing.T, r *stagedBaseRemote, store *testutil.MockStore) error {
	t.Helper()

	_, err := (&usecase.ApplyUseCase{Strategy: r.strategy(), Store: store}).Execute(t.Context(), usecase.ApplyInput{})

	return err
}

// TestStagedBase_DiffTakesBackCreate covers #1136: the tags of a create that the
// diff takes back are conflict-checked from then on.
func TestStagedBase_DiffTakesBackCreate(t *testing.T) {
	t.Parallel()

	for _, laterWrite := range []bool{false, true} {
		r, store := &stagedBaseRemote{}, testutil.NewMockStore()

		_, err := (&usecase.AddUseCase{Strategy: r.strategy(), Store: store}).
			Execute(t.Context(), usecase.AddInput{Key: stagedBaseKey(), Value: "v"})
		require.NoError(t, err)
		require.NoError(t, stagedBaseTag(t, r, store))

		r.write("v")

		_, err = (&usecase.DiffUseCase{Strategy: r.strategy(), Store: store}).Execute(t.Context(), usecase.DiffInput{})
		require.NoError(t, err)

		if laterWrite {
			r.write("theirs")
			require.ErrorContains(t, stagedBaseApply(t, r, store), "1 conflict(s) detected")
		} else {
			require.NoError(t, stagedBaseApply(t, r, store))
		}
	}
}

// TestStagedBase_TagOnUpdateOfMissing checks that tags cannot be staged on an
// update whose resource is gone: they would have no base and nothing to apply to.
func TestStagedBase_TagOnUpdateOfMissing(t *testing.T) {
	t.Parallel()

	r, store := &stagedBaseRemote{}, testutil.NewMockStore()
	r.write("old")

	_, err := (&usecase.EditUseCase{Strategy: r.strategy(), Store: store}).
		Execute(t.Context(), usecase.EditInput{Key: stagedBaseKey(), Value: "new"})
	require.NoError(t, err)

	r.entry = nil

	require.ErrorIs(t, stagedBaseTag(t, r, store), transition.ErrCannotTagNotFound)

	_, err = (&usecase.TagUseCase{Strategy: r.strategy(), Store: store}).
		Untag(t.Context(), usecase.UntagInput{Key: stagedBaseKey(), TagKeys: map[string]struct{}{"env": {}}})
	require.ErrorIs(t, err, transition.ErrCannotUntagNotFound)
}

// TestStagedBase_RestoreKeepsSecretType covers #1137.
func TestStagedBase_RestoreKeepsSecretType(t *testing.T) {
	t.Parallel()

	for staged, want := range map[domain.ValueType]domain.ValueType{
		domain.ValueTypeSecret: domain.ValueTypeSecret,
		// The restored value may be an old secret, so the type of the remote wins.
		domain.ValueTypePlaintext: domain.ValueTypeSecret,
		domain.ValueTypeList:      domain.ValueTypeSecret,
	} {
		t.Run(string(staged), func(t *testing.T) {
			t.Parallel()

			stagedBaseRestore(t, staged, want)
		})
	}
}

func stagedBaseRestore(t *testing.T, staged, want domain.ValueType) {
	t.Helper()

	r, store := &stagedBaseRemote{versions: map[string]string{"#1": "first"}}, testutil.NewMockStore()
	r.write("second")

	if staged != domain.ValueTypeSecret {
		r.entry.Type = domain.ValueTypeSecret
	}

	_, err := (&usecase.EditUseCase{Strategy: r.strategy(), Store: store}).Execute(t.Context(),
		usecase.EditInput{Key: stagedBaseKey(), Value: "mine", ValueType: staged, Description: "note"})
	require.NoError(t, err)

	_, err = (&usecase.ResetUseCase{Parser: r.strategy(), Fetcher: r.strategy(), Store: store}).
		Execute(t.Context(), usecase.ResetInput{Spec: stagedBaseKey().Name + "#1"})
	require.NoError(t, err)

	entry, err := store.GetEntry(t.Context(), staging.ServiceParam, stagedBaseKey())
	require.NoError(t, err)
	assert.Nil(t, entry.Description, "a restore drops the staged description on purpose")

	require.NoError(t, stagedBaseApply(t, r, store))
	assert.Equal(t, "first", r.entry.Value)
	assert.Equal(t, want, r.putType)
}

// TestStagedBase_MergeKeepsEarlierTagBase covers the import side of #1136.
func TestStagedBase_MergeKeepsEarlierTagBase(t *testing.T) {
	t.Parallel()

	early := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	late := early.Add(time.Hour)

	tests := map[string]struct{ working, incoming, want *time.Time }{
		"incoming has none":     {&early, nil, &early},
		"incoming is later":     {&early, &late, &early},
		"incoming is earlier":   {&late, &early, &early},
		"working has none":      {nil, &late, &late},
		"neither side has one":  {nil, nil, nil},
		"both sides are equal ": {&early, &early, &early},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			state, incoming := staging.NewEmptyState(), staging.NewEmptyState()
			state.Tags[staging.ServiceParam][stagedBaseKey()] = staging.TagEntry{
				Add: map[string]string{"env": "dev"}, BaseModifiedAt: tt.working,
			}
			incoming.Tags[staging.ServiceParam][stagedBaseKey()] = staging.TagEntry{
				Add: map[string]string{"team": "x"}, BaseModifiedAt: tt.incoming,
			}

			state.Merge(incoming)

			got := state.Tags[staging.ServiceParam][stagedBaseKey()]
			assert.Equal(t, tt.want, got.BaseModifiedAt)
			assert.Equal(t, map[string]string{"env": "dev", "team": "x"}, got.Add)
		})
	}
}
