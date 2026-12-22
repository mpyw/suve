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
	usecase "github.com/mpyw/suve/internal/usecase/staging"
)

// TestEditBase covers #1133: a write made while the user edits the value they
// were shown is a conflict on apply.
func TestEditBase(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		strategy func(provider.Store) staging.FullStrategy
		// shown passes the baseline's time on, as an editor or a form does.
		shown bool
		// untimed drops the time from the read at staging, as Secret Manager does
		// when it cannot read the version's metadata.
		untimed      bool
		wantConflict bool
	}{
		"shown to the user": {
			strategy:     func(s provider.Store) staging.FullStrategy { return staging.NewAWSParamStrategy(s) },
			shown:        true,
			wantConflict: true,
		},
		"shown to the user, no time when staged": {
			strategy:     func(s provider.Store) staging.FullStrategy { return staging.NewAWSParamStrategy(s) },
			shown:        true,
			untimed:      true,
			wantConflict: true,
		},
		"nothing shown": {
			strategy: func(s provider.Store) staging.FullStrategy { return staging.NewAWSParamStrategy(s) },
		},
		"App Configuration has no conflict check": {
			strategy: func(s provider.Store) staging.FullStrategy { return staging.NewAzureParamStrategy(s) },
			shown:    true,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			key := staging.EntryKey{Name: "/app/item"}
			shownAt := time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.UTC)
			remote := domain.Entry{Name: key.Name, Value: "A", Type: domain.ValueTypePlaintext, Modified: &shownAt}

			strategy := tt.strategy(&providermock.Store{
				GetFunc: func(context.Context, string, provider.VersionRef) (*domain.Entry, error) {
					return lo.ToPtr(remote), nil
				},
				PutFunc: func(
					_ context.Context, _, value string, _ domain.ValueType, _ string, _ ...provider.WriteOption,
				) (domain.Version, error) {
					remote.Value = value

					return domain.Version{}, nil
				},
			})
			store := testutil.NewMockStore()
			edit := &usecase.EditUseCase{Strategy: strategy, Store: store}

			baseline, err := edit.Baseline(t.Context(), usecase.BaselineInput{Key: key})
			require.NoError(t, err)

			written := lo.ToPtr(shownAt.Add(time.Nanosecond))
			remote.Value, remote.Modified = "B", lo.Ternary(tt.untimed, nil, written)

			input := usecase.EditInput{Key: key, Value: "A-mine"}
			if tt.shown {
				// A form can hold a time even where the strategy reports none.
				input.BaseModifiedAt = lo.CoalesceOrEmpty(baseline.BaseModifiedAt, &shownAt)
			}

			_, err = edit.Execute(t.Context(), input)
			require.NoError(t, err)

			remote.Modified = written

			_, err = (&usecase.ApplyUseCase{Strategy: strategy, Store: store}).Execute(t.Context(), usecase.ApplyInput{})
			if tt.wantConflict {
				require.ErrorContains(t, err, "1 conflict(s) detected")
				assert.Equal(t, "B", remote.Value)
			} else {
				require.NoError(t, err)
				assert.Equal(t, "A-mine", remote.Value)
			}
		})
	}
}

// TestEditBase_StagedBaseline checks that a staged value, which keeps its own
// base, is shown without one.
func TestEditBase_StagedBaseline(t *testing.T) {
	t.Parallel()

	key := staging.EntryKey{Name: "/app/item"}
	store := testutil.NewMockStore()
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, key, staging.Entry{
		Operation: staging.OperationUpdate, Value: lo.ToPtr("mine"), BaseModifiedAt: lo.ToPtr(time.Unix(1, 0)),
	}))

	edit := &usecase.EditUseCase{Strategy: staging.NewAWSParamStrategy(&providermock.Store{}), Store: store}

	baseline, err := edit.Baseline(t.Context(), usecase.BaselineInput{Key: key})
	require.NoError(t, err)
	assert.Equal(t, "mine", baseline.Value)
	assert.Nil(t, baseline.BaseModifiedAt)
}
