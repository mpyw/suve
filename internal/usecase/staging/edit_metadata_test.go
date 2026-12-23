package staging_test

import (
	"context"
	"testing"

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

// TestEditMetadata guards #1151: an edit that changes only the value type or the
// description is a change. The parameter is the plaintext "v", described "old".
func TestEditMetadata(t *testing.T) {
	t.Parallel()

	key := staging.EntryKey{Name: "/app/config"}

	for name, tt := range map[string]struct {
		staged *staging.Entry // before the edit
		input  usecase.EditInput
		want   bool // the edit is staged, and diff keeps it
	}{
		"nothing changes":             {input: usecase.EditInput{Value: "v"}},
		"the current type is given":   {input: usecase.EditInput{Value: "v", ValueType: domain.ValueTypePlaintext}},
		"the current text is given":   {input: usecase.EditInput{Value: "v", Description: "old"}},
		"another type":                {input: usecase.EditInput{Value: "v", ValueType: domain.ValueTypeSecret}, want: true},
		"another description":         {input: usecase.EditInput{Value: "v", Description: "new"}, want: true},
		"back to the current value":   {staged: &staging.Entry{Value: new("w")}, input: usecase.EditInput{Value: "v"}},
		"a staged description counts": {staged: &staging.Entry{Value: new("w"), Description: new("new")}, input: usecase.EditInput{Value: "v"}, want: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			strategy := staging.NewAWSParamStrategy(&providermock.Store{
				GetFunc: func(context.Context, string, provider.VersionRef) (*domain.Entry, error) {
					return &domain.Entry{Name: key.Name, Value: "v", Type: domain.ValueTypePlaintext, Description: "old"}, nil
				},
			})
			store := testutil.NewMockStore()

			if tt.staged != nil {
				tt.staged.Operation = staging.OperationUpdate
				store.AddEntry(staging.ServiceParam, key, *tt.staged)
			}

			tt.input.Key = key

			out, err := (&usecase.EditUseCase{Strategy: strategy, Store: store}).Execute(t.Context(), tt.input)
			require.NoError(t, err)
			assert.Equal(t, tt.want, !out.Skipped && !out.Unstaged)

			_, err = (&usecase.DiffUseCase{Strategy: strategy, Store: store}).Execute(t.Context(), usecase.DiffInput{})
			require.NoError(t, err)

			kept, err := store.ListEntries(t.Context(), staging.ServiceParam)
			require.NoError(t, err)
			assert.Len(t, kept[staging.ServiceParam], lo.Ternary(tt.want, 1, 0))
		})
	}
}
