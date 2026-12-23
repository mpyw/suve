// The messages of tag.go and untag.go when a tag change has no effect.
//declscope:namespace tag

package cli

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mpyw/suve/internal/domain"
	"github.com/mpyw/suve/internal/maputil"
	"github.com/mpyw/suve/internal/provider"
	"github.com/mpyw/suve/internal/provider/providermock"
	"github.com/mpyw/suve/internal/staging"
	"github.com/mpyw/suve/internal/staging/store/testutil"
	stagingusecase "github.com/mpyw/suve/internal/usecase/staging"
)

// TestTagRunner_NoEffect guards #1149. The parameter has the one tag env=prod.
func TestTagRunner_NoEffect(t *testing.T) {
	t.Parallel()

	key := staging.EntryKey{Name: "/app/config"}

	for name, tt := range map[string]struct {
		staged  *staging.TagEntry
		entry   *staging.Entry // the staged value change
		unknown bool           // suve may not read the tags
		tag     []string
		untag   string
		message string
		want    *staging.TagEntry
	}{
		"tag with the current value": {tag: []string{"env=prod"}, message: "Skipped /app/config (it already has these tags)"},
		"tag with another value": {
			tag: []string{"env=dev"}, message: "Staged tags for: /app/config",
			want: &staging.TagEntry{Add: map[string]string{"env": "dev"}},
		},
		"tag back to the current value": {
			staged: &staging.TagEntry{Add: map[string]string{"env": "dev"}},
			tag:    []string{"env=prod"}, message: "Unstaged tag changes for /app/config",
		},
		"one of two tags has an effect": {
			tag: []string{"env=prod", "team=a"}, message: "Staged tags for: /app/config",
			want: &staging.TagEntry{Add: map[string]string{"team": "a"}},
		},
		// Somebody else created it meanwhile. The staged create says it is new.
		"tag on a staged create always stages": {
			entry: &staging.Entry{Operation: staging.OperationCreate, Value: new("v")},
			tag:   []string{"env=prod"}, message: "Staged tags for: /app/config",
			want: &staging.TagEntry{Add: map[string]string{"env": "prod"}},
		},
		"untag of a missing tag": {untag: "team", message: "Skipped /app/config (it does not have these tags)"},
		"untag of a staged new tag": {
			staged: &staging.TagEntry{Add: map[string]string{"team": "a"}},
			untag:  "team", message: "Unstaged tag changes for /app/config",
		},
		"untag keeps the other staged tag": {
			staged: &staging.TagEntry{Add: map[string]string{"team": "a", "env": "dev"}},
			untag:  "team", message: "Unstaged tag changes for /app/config",
			want: &staging.TagEntry{Add: map[string]string{"env": "dev"}},
		},
		"tag when the tags are unknown": {
			unknown: true, tag: []string{"env=prod"}, message: "Staged tags for: /app/config",
			want: &staging.TagEntry{Add: map[string]string{"env": "prod"}},
		},
		"untag when the tags are unknown": {
			unknown: true, untag: "env", message: "Staged tag removal for: /app/config",
			want: &staging.TagEntry{Remove: maputil.NewSet("env")},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			store := testutil.NewMockStore()
			if tt.staged != nil {
				require.NoError(t, store.StageTag(t.Context(), staging.ServiceParam, key, *tt.staged))
			}

			if tt.entry != nil {
				require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, key, *tt.entry))
			}

			remote := &domain.Entry{Name: key.Name, Value: "v"}
			if !tt.unknown {
				remote.Tags, remote.TagsKnown = []domain.Tag{{Key: "env", Value: "prod"}}, true
			}

			useCase := &stagingusecase.TagUseCase{
				Strategy: staging.NewAWSParamStrategy(&providermock.Store{
					GetFunc: func(context.Context, string, provider.VersionRef) (*domain.Entry, error) { return remote, nil },
				}),
				Store: store,
			}

			var stdout bytes.Buffer

			if tt.tag != nil {
				r := &tagRunner{useCase: useCase, stdout: &stdout, stderr: &stdout}
				require.NoError(t, r.run(t.Context(), tagOptions{name: key.Name, tags: tt.tag}))
			} else {
				r := &untagRunner{useCase: useCase, stdout: &stdout, stderr: &stdout}
				require.NoError(t, r.run(t.Context(), untagOptions{name: key.Name, keys: []string{tt.untag}}))
			}

			assert.Contains(t, stdout.String(), tt.message)

			got, err := store.GetTag(t.Context(), staging.ServiceParam, key)
			if tt.want == nil {
				require.ErrorIs(t, err, staging.ErrNotStaged)

				return
			}

			require.NoError(t, err)
			assert.Len(t, got.Add, len(tt.want.Add))
			assert.Subset(t, got.Add, tt.want.Add)
			assert.ElementsMatch(t, tt.want.Remove.Values(), got.Remove.Values())
		})
	}
}
