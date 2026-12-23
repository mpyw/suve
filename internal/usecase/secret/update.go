package secret

import (
	"context"
	"errors"
	"fmt"

	"github.com/mpyw/suve/internal/domain"
	"github.com/mpyw/suve/internal/provider"
)

// UpdateInput holds input for the update use case.
type UpdateInput struct {
	Name        string
	Value       string
	Description string
	// options carries provider-specific write options (e.g. AWS Secrets Manager
	// KMS key, rotation). They are passed through to the provider unchanged.
	options []provider.WriteOption
}

// UpdateOutput holds the result of the update use case.
type UpdateOutput struct {
	Name    string
	Version string // opaque version id
}

// UpdateUseCase executes update operations.
type UpdateUseCase struct {
	Store provider.Store
	// WriteUnreadable leaves it to Store.Put when the current secret cannot be read.
	// It suits a store whose Put checks for itself what an update must not lose.
	WriteUnreadable bool
}

// GetCurrentValue fetches the current secret value for preview. A non-existent
// secret yields an empty value with no error; any other read failure is
// propagated.
func (u *UpdateUseCase) GetCurrentValue(ctx context.Context, name string) (string, error) {
	entry, err := u.Store.Get(ctx, name, provider.VersionRef{})

	switch {
	case errors.Is(err, provider.ErrNotFound):
		return "", nil
	case err != nil:
		return "", err
	}

	return entry.Value, nil
}

// Execute runs the update use case. It updates an existing secret (new version
// plus, when provided, description); if the secret doesn't exist it returns
// ErrSecretNotFound. A read failure other than not-found is propagated unchanged
// (never treated as "does not exist"), unless WriteUnreadable is set.
func (u *UpdateUseCase) Execute(ctx context.Context, input UpdateInput) (*UpdateOutput, error) {
	_, err := u.Store.Get(ctx, input.Name, provider.VersionRef{})

	switch {
	case errors.Is(err, provider.ErrNotFound):
		return nil, fmt.Errorf("%w: %s", ErrSecretNotFound, input.Name)
	case err != nil && !u.WriteUnreadable:
		return nil, err
	}

	version, err := u.Store.Put(ctx, input.Name, input.Value, domain.ValueTypeSecret, input.Description, input.options...)
	if err != nil {
		return nil, fmt.Errorf("failed to update secret: %w", err)
	}

	return &UpdateOutput{
		Name:    input.Name,
		Version: version.ID,
	}, nil
}
