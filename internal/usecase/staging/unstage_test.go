package staging_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mpyw/suve/internal/domain"
	"github.com/mpyw/suve/internal/provider"
	"github.com/mpyw/suve/internal/provider/providermock"
	"github.com/mpyw/suve/internal/staging"
	"github.com/mpyw/suve/internal/staging/store/testutil"
	usecase "github.com/mpyw/suve/internal/usecase/staging"
)

// TestUnstage_FailedWriteKeepsBoth guards #1168: when the write fails, neither the
// staged value nor the staged tags are lost.
func TestUnstage_FailedWriteKeepsBoth(t *testing.T) {
	t.Parallel()

	key := staging.EntryKey{Name: "/app/config"}

	for name, run := range map[string]func(context.Context, *testutil.MockStore) error{
		"reset": func(ctx context.Context, store *testutil.MockStore) error {
			_, err := (&usecase.UnstageUseCase{Service: staging.ServiceParam, Store: store}).Execute(ctx, key)

			return err
		},
		"diff of a resource that is gone": func(ctx context.Context, store *testutil.MockStore) error {
			_, err := (&usecase.DiffUseCase{Store: store, Strategy: staging.NewAWSParamStrategy(&providermock.Store{
				GetFunc: func(context.Context, string, provider.VersionRef) (*domain.Entry, error) {
					return nil, provider.ErrNotFound
				},
			})}).Execute(ctx, usecase.DiffInput{})

			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			store := testutil.NewMockStore()
			store.AddEntry(staging.ServiceParam, key, staging.Entry{Operation: staging.OperationUpdate, Value: new("v")})
			store.AddTag(staging.ServiceParam, key, staging.TagEntry{Add: map[string]string{"env": "prod"}})
			store.UnstageTagErr = errors.New("disk full")

			require.ErrorIs(t, run(t.Context(), store), store.UnstageTagErr)

			_, err := store.GetEntry(t.Context(), staging.ServiceParam, key)
			require.NoError(t, err)

			_, err = store.GetTag(t.Context(), staging.ServiceParam, key)
			require.NoError(t, err)
		})
	}
}
