package staging_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mpyw/suve/internal/domain"
	"github.com/mpyw/suve/internal/provider"
	"github.com/mpyw/suve/internal/provider/providermock"
	"github.com/mpyw/suve/internal/staging"
	"github.com/mpyw/suve/internal/staging/store/testutil"
	usecase "github.com/mpyw/suve/internal/usecase/staging"
)

// TestApply_CreateConflictNamesTheWayOut guards #1150: when a resource with a
// staged create exists by now, applying again never helps, so the result says
// what does, with and without the conflict check.
func TestApply_CreateConflictNamesTheWayOut(t *testing.T) {
	t.Parallel()

	key := staging.EntryKey{Name: "/app/new"}
	store := testutil.NewMockStore()
	store.AddEntry(staging.ServiceParam, key, staging.Entry{Operation: staging.OperationCreate, Value: new("mine")})

	uc := &usecase.ApplyUseCase{
		Store: store,
		Strategy: staging.NewAWSParamStrategy(&providermock.Store{
			GetFunc: func(context.Context, string, provider.VersionRef) (*domain.Entry, error) {
				return &domain.Entry{Name: key.Name, Value: "theirs"}, nil
			},
			CreateFunc: func(
				context.Context, string, string, domain.ValueType, string, ...provider.WriteOption,
			) (domain.Version, error) {
				return domain.Version{}, provider.ErrAlreadyExists
			},
		}),
	}

	out, err := uc.Execute(t.Context(), usecase.ApplyInput{})
	require.Error(t, err)
	require.Len(t, out.Conflicts, 1)
	assert.Equal(t, key, out.Conflicts[0].Key)
	assert.Contains(t, out.Conflicts[0].Hint(), "unstage it (in the CLI, reset NAME of its service), then edit it")

	out, err = uc.Execute(t.Context(), usecase.ApplyInput{IgnoreConflicts: true})
	require.Error(t, err)
	require.Len(t, out.EntryResults, 1)
	require.ErrorIs(t, out.EntryResults[0].Error, provider.ErrAlreadyExists)
	assert.Contains(t, out.EntryResults[0].Error.Error(), "unstage it (in the CLI, reset NAME of its service), then edit it")

	// A secret without any version exists, but an edit would not find it.
	uc.Strategy = staging.NewGoogleCloudSecretStrategy(&providermock.Store{
		GetFunc: func(context.Context, string, provider.VersionRef) (*domain.Entry, error) {
			return nil, provider.ErrNotFound
		},
		CreateFunc: func(
			context.Context, string, string, domain.ValueType, string, ...provider.WriteOption,
		) (domain.Version, error) {
			return domain.Version{}, provider.ErrAlreadyExists
		},
	})
	store.AddEntry(staging.ServiceSecret, key, staging.Entry{Operation: staging.OperationCreate, Value: new("mine")})

	out, err = uc.Execute(t.Context(), usecase.ApplyInput{})
	require.Error(t, err)
	require.Len(t, out.EntryResults, 1)
	require.ErrorIs(t, out.EntryResults[0].Error, provider.ErrAlreadyExists)
	assert.NotContains(t, out.EntryResults[0].Error.Error(), "then edit it")

	// Another kind of conflict has no hint: ignoring conflicts does help there.
	assert.Empty(t, usecase.ApplyConflict{Key: key}.Hint())
}
