package staging_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mpyw/suve/internal/domain"
	"github.com/mpyw/suve/internal/provider"
	"github.com/mpyw/suve/internal/provider/providermock"
	"github.com/mpyw/suve/internal/staging"
)

// TestApply_UpdateMissing checks that no service re-creates a resource that was
// deleted after its update was staged (#1131).
func TestApply_UpdateMissing(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		strategy func(provider.Store) staging.ApplyStrategy
		wantErr  string
	}{
		"AWS Parameter Store": {
			func(s provider.Store) staging.ApplyStrategy { return staging.NewAWSParamStrategy(s) }, "parameter not found: item",
		},
		"AWS Secrets Manager": {
			func(s provider.Store) staging.ApplyStrategy { return staging.NewAWSSecretStrategy(s) }, "secret not found: item",
		},
		"Google Cloud Secret Manager": {
			func(s provider.Store) staging.ApplyStrategy { return staging.NewGoogleCloudSecretStrategy(s) }, "secret not found: item",
		},
		"Azure Key Vault": {
			func(s provider.Store) staging.ApplyStrategy { return staging.NewAzureSecretStrategy(s) }, "secret not found: item",
		},
		"Azure App Configuration": {
			func(s provider.Store) staging.ApplyStrategy { return staging.NewAzureParamStrategy(s) }, "setting not found: item",
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := tt.strategy(&providermock.Store{
				GetFunc: func(context.Context, string, provider.VersionRef) (*domain.Entry, error) {
					return nil, notFoundError("item")
				},
				PutFunc: func(
					context.Context, string, string, domain.ValueType, string, ...provider.WriteOption,
				) (domain.Version, error) {
					assert.Fail(t, "Put must not run for a missing resource")

					return domain.Version{}, nil
				},
			}).Apply(t.Context(), "item", staging.Entry{Operation: staging.OperationUpdate, Value: new("v")})
			require.EqualError(t, err, tt.wantErr)
		})
	}
}

// TestApply_UpdateUnreadable checks what happens when the read before an update
// fails for a reason other than "not found".
func TestApply_UpdateUnreadable(t *testing.T) {
	t.Parallel()

	denied := errors.New("denied")
	put := false
	store := &providermock.Store{
		GetFunc: func(context.Context, string, provider.VersionRef) (*domain.Entry, error) { return nil, denied },
		PutFunc: func(
			context.Context, string, string, domain.ValueType, string, ...provider.WriteOption,
		) (domain.Version, error) {
			put = true

			return domain.Version{}, nil
		},
	}
	update := staging.Entry{Operation: staging.OperationUpdate, Value: new("v")}

	require.ErrorIs(t, staging.NewAzureParamStrategy(store).Apply(t.Context(), "item", update), denied)
	assert.False(t, put, "App Configuration has no other check, so it must not write")

	require.NoError(t, staging.NewAzureSecretStrategy(store).Apply(t.Context(), "item", update))
	assert.True(t, put, "a caller that may write but not read can still apply")
}
