package staging_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mpyw/suve/internal/maputil"
	"github.com/mpyw/suve/internal/provider/providermock"
	"github.com/mpyw/suve/internal/staging"
)

// applyTagsStore is a provider that can change tags in one write.
type applyTagsStore struct {
	providermock.Store

	updates []string
}

func (s *applyTagsStore) UpdateTags(_ context.Context, name string, add map[string]string, remove []string) error {
	s.updates = append(s.updates, name)

	if add["env"] != "prod" || len(remove) != 1 || remove[0] != "team" {
		return errors.New("unexpected tags")
	}

	return nil
}

// TestApplyTags_OneWrite covers #1141: a provider that can change tags in one
// write gets one, so no half of a staged change is written before the other fails.
func TestApplyTags_OneWrite(t *testing.T) {
	t.Parallel()

	store := &applyTagsStore{}
	change := staging.TagEntry{Add: map[string]string{"env": "prod"}, Remove: maputil.NewSet("team")}

	require.NoError(t, staging.NewAzureSecretStrategy(store).ApplyTags(t.Context(), "item", change))
	assert.Equal(t, []string{"item"}, store.updates)
}

// TestApplyTags_TwoWrites checks the order for every other provider.
func TestApplyTags_TwoWrites(t *testing.T) {
	t.Parallel()

	var calls []string

	store := &providermock.Store{
		TagFunc: func(_ context.Context, name string, add map[string]string) error {
			calls = append(calls, "tag "+name+" env="+add["env"])

			return nil
		},
		UntagFunc: func(_ context.Context, name string, keys []string) error {
			calls = append(calls, "untag "+name+" "+keys[0])

			return nil
		},
	}
	change := staging.TagEntry{Add: map[string]string{"env": "prod"}, Remove: maputil.NewSet("team")}

	require.NoError(t, staging.NewAWSSecretStrategy(store).ApplyTags(t.Context(), "item", change))
	assert.Equal(t, []string{"tag item env=prod", "untag item team"}, calls)
}
