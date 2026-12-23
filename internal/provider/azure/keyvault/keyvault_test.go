package keyvault_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/security/keyvault/azsecrets"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mpyw/suve/internal/domain"
	"github.com/mpyw/suve/internal/provider"
	"github.com/mpyw/suve/internal/provider/azure/keyvault"
)

const vaultBase = "https://myvault.vault.azure.net/secrets/"

// secretID builds a Key Vault secret ID URL for the given name and version.
func secretID(name, version string) *azsecrets.ID {
	id := azsecrets.ID(vaultBase + name + "/" + version)

	return &id
}

func notFound() error {
	return &azcore.ResponseError{StatusCode: http.StatusNotFound}
}

// Test-local aliases keep the mock signatures within the line-length limit.
type (
	updParams = azsecrets.UpdateSecretPropertiesParameters
	updResp   = azsecrets.UpdateSecretPropertiesResponse
)

// mockClient is a configurable in-test implementation of keyvault.Client.
type mockClient struct {
	getFunc      func(ctx context.Context, name, version string) (azsecrets.GetSecretResponse, error)
	setFunc      func(ctx context.Context, name string, params azsecrets.SetSecretParameters) (azsecrets.SetSecretResponse, error)
	deleteFunc   func(ctx context.Context, name string) (azsecrets.DeleteSecretResponse, error)
	updateFunc   func(ctx context.Context, name, version string, params updParams) (updResp, error)
	listFunc     func(ctx context.Context) ([]*azsecrets.SecretProperties, error)
	listVersFunc func(ctx context.Context, name string) ([]*azsecrets.SecretProperties, error)
	recoverFunc  func(ctx context.Context, name string) (azsecrets.RecoverDeletedSecretResponse, error)
}

func (m *mockClient) GetSecret(ctx context.Context, name, version string) (azsecrets.GetSecretResponse, error) {
	return m.getFunc(ctx, name, version)
}

func (m *mockClient) SetSecret(
	ctx context.Context, name string, params azsecrets.SetSecretParameters,
) (azsecrets.SetSecretResponse, error) {
	return m.setFunc(ctx, name, params)
}

func (m *mockClient) DeleteSecret(ctx context.Context, name string) (azsecrets.DeleteSecretResponse, error) {
	return m.deleteFunc(ctx, name)
}

func (m *mockClient) RecoverDeletedSecret(
	ctx context.Context, name string,
) (azsecrets.RecoverDeletedSecretResponse, error) {
	return m.recoverFunc(ctx, name)
}

func (m *mockClient) UpdateSecretProperties(
	ctx context.Context, name, version string, params updParams,
) (updResp, error) {
	return m.updateFunc(ctx, name, version, params)
}

func (m *mockClient) ListSecretProperties(ctx context.Context) ([]*azsecrets.SecretProperties, error) {
	return m.listFunc(ctx)
}

func (m *mockClient) ListSecretPropertiesVersions(
	ctx context.Context, name string,
) ([]*azsecrets.SecretProperties, error) {
	return m.listVersFunc(ctx, name)
}

func TestResolve(t *testing.T) {
	t.Parallel()

	t.Run("current when empty spec", func(t *testing.T) {
		t.Parallel()

		store := keyvault.New(&mockClient{})
		ref, err := store.Resolve(t.Context(), "my-secret", "")
		require.NoError(t, err)
		assert.True(t, ref.IsLatest())
	})

	t.Run("explicit version id needs no listing", func(t *testing.T) {
		t.Parallel()

		store := keyvault.New(&mockClient{})
		ref, err := store.Resolve(t.Context(), "my-secret", "#abc123")
		require.NoError(t, err)
		assert.Equal(t, "abc123", ref.ID())
	})

	t.Run("shift walks versions newest first", func(t *testing.T) {
		t.Parallel()

		older := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
		newer := time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC)

		m := &mockClient{
			listVersFunc: func(_ context.Context, _ string) ([]*azsecrets.SecretProperties, error) {
				return []*azsecrets.SecretProperties{
					{ID: secretID("my-secret", "old"), Attributes: &azsecrets.SecretAttributes{Created: &older}},
					{ID: secretID("my-secret", "new"), Attributes: &azsecrets.SecretAttributes{Created: &newer}},
				}, nil
			},
		}
		store := keyvault.New(m)

		// ~1 from current => the second-newest version ("old").
		ref, err := store.Resolve(t.Context(), "my-secret", "~1")
		require.NoError(t, err)
		assert.Equal(t, "old", ref.ID())
	})

	t.Run("label spec rejected", func(t *testing.T) {
		t.Parallel()

		store := keyvault.New(&mockClient{})
		_, err := store.Resolve(t.Context(), "my-secret", ":latest")
		require.Error(t, err)
	})
}

func TestGet(t *testing.T) {
	t.Parallel()

	created := time.Date(2024, 5, 6, 7, 8, 9, 0, time.UTC)

	m := &mockClient{
		getFunc: func(_ context.Context, name, version string) (azsecrets.GetSecretResponse, error) {
			assert.Empty(t, version)

			return azsecrets.GetSecretResponse{
				ID:         secretID(name, "v1"),
				Value:      new("s3cr3t"),
				Attributes: &azsecrets.SecretAttributes{Created: &created, Enabled: new(true)},
				Tags:       map[string]*string{"env": new("prod")},
			}, nil
		},
	}
	store := keyvault.New(m)

	entry, err := store.Get(t.Context(), "my-secret", provider.VersionRef{})
	require.NoError(t, err)
	assert.Equal(t, "my-secret", entry.Name)
	assert.Equal(t, "s3cr3t", entry.Value)
	assert.Equal(t, domain.ValueTypeSecret, entry.Type)
	assert.Equal(t, "v1", entry.Version.ID)
	// State carries the per-version enable/disable; Labels is not a Key Vault concept.
	assert.Equal(t, "enabled", entry.Version.State)
	assert.Empty(t, entry.Version.Labels)
	assert.Equal(t, []domain.Tag{{Key: "env", Value: "prod"}}, entry.Tags)
}

func TestGet_NotFound(t *testing.T) {
	t.Parallel()

	m := &mockClient{
		getFunc: func(_ context.Context, _, _ string) (azsecrets.GetSecretResponse, error) {
			return azsecrets.GetSecretResponse{}, notFound()
		},
	}
	store := keyvault.New(m)

	_, err := store.Get(t.Context(), "missing", provider.VersionRef{})
	require.ErrorIs(t, err, provider.ErrNotFound)
}

func TestHistory(t *testing.T) {
	t.Parallel()

	older := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	newer := time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC)

	m := &mockClient{
		listVersFunc: func(_ context.Context, _ string) ([]*azsecrets.SecretProperties, error) {
			return []*azsecrets.SecretProperties{
				{ID: secretID("my-secret", "old"), Attributes: &azsecrets.SecretAttributes{Created: &older, Enabled: new(false)}},
				{ID: secretID("my-secret", "new"), Attributes: &azsecrets.SecretAttributes{Created: &newer, Enabled: new(true)}},
			}, nil
		},
	}
	store := keyvault.New(m)

	versions, err := store.History(t.Context(), "my-secret")
	require.NoError(t, err)
	require.Len(t, versions, 2)
	// Newest first.
	assert.Equal(t, "new", versions[0].ID)
	assert.Equal(t, "enabled", versions[0].State)
	assert.Empty(t, versions[0].Labels)
	assert.Equal(t, "old", versions[1].ID)
	assert.Equal(t, "disabled", versions[1].State)
	assert.Empty(t, versions[1].Labels)
	// The newest version is current (what an unversioned Get serves).
	assert.True(t, versions[0].Current)
	assert.False(t, versions[1].Current)
}

func TestList(t *testing.T) {
	t.Parallel()

	m := &mockClient{
		listFunc: func(_ context.Context) ([]*azsecrets.SecretProperties, error) {
			return []*azsecrets.SecretProperties{
				{ID: secretID("alpha", "v1")},
				{ID: secretID("beta", "v1")},
			}, nil
		},
	}
	store := keyvault.New(m)

	names, err := store.List(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{"alpha", "beta"}, names)
}

func TestCreate_AlreadyExists(t *testing.T) {
	t.Parallel()

	m := &mockClient{
		getFunc: func(_ context.Context, name, _ string) (azsecrets.GetSecretResponse, error) {
			// Secret exists.
			return azsecrets.GetSecretResponse{ID: secretID(name, "v1")}, nil
		},
	}
	store := keyvault.New(m)

	_, err := store.Create(t.Context(), "existing", "value", domain.ValueTypeSecret, "")
	require.ErrorIs(t, err, provider.ErrAlreadyExists)
}

func TestCreate_NewSecret(t *testing.T) {
	t.Parallel()

	var setCalled bool

	m := &mockClient{
		getFunc: func(_ context.Context, _, _ string) (azsecrets.GetSecretResponse, error) {
			return azsecrets.GetSecretResponse{}, notFound()
		},
		setFunc: func(_ context.Context, name string, params azsecrets.SetSecretParameters) (azsecrets.SetSecretResponse, error) {
			setCalled = true

			assert.Equal(t, "new-value", lo.FromPtr(params.Value))

			return azsecrets.SetSecretResponse{ID: secretID(name, "v1")}, nil
		},
	}
	store := keyvault.New(m)

	version, err := store.Create(t.Context(), "new-secret", "new-value", domain.ValueTypeSecret, "")
	require.NoError(t, err)
	assert.True(t, setCalled)
	assert.Equal(t, "v1", version.ID)
}

// TestSoftDeletedNameMapsSentinel is the #1012 regression: a soft-deleted
// secret is not readable (the Create probe gets 404) but holds its name, so
// SetSecret returns 409 ObjectIsDeletedButRecoverable. Create and Put map it to
// provider.ErrPendingDeletion with a restore hint.
func TestSoftDeletedNameMapsSentinel(t *testing.T) {
	t.Parallel()

	store := keyvault.New(&mockClient{
		getFunc: func(context.Context, string, string) (azsecrets.GetSecretResponse, error) {
			return azsecrets.GetSecretResponse{}, notFound()
		},
		setFunc: func(context.Context, string, azsecrets.SetSecretParameters) (azsecrets.SetSecretResponse, error) {
			// Azure's shape: top-level code "Conflict", inner code
			// ObjectIsDeletedButRecoverable.
			return azsecrets.SetSecretResponse{}, &azcore.ResponseError{StatusCode: http.StatusConflict, ErrorCode: "Conflict"}
		},
	})

	_, createErr := store.Create(t.Context(), "db", "v", domain.ValueTypeSecret, "")
	_, putErr := store.Put(t.Context(), "db", "v", domain.ValueTypeSecret, "")

	for op, err := range map[string]error{"create": createErr, "put": putErr} {
		require.ErrorIs(t, err, provider.ErrPendingDeletion, op)
		assert.Contains(t, err.Error(), "scheduled for deletion: db (run `secret restore` to recover it)", op)
	}

	// Any other failure stays a plain set failure.
	other := keyvault.New(&mockClient{
		getFunc: func(context.Context, string, string) (azsecrets.GetSecretResponse, error) {
			return azsecrets.GetSecretResponse{}, notFound()
		},
		setFunc: func(context.Context, string, azsecrets.SetSecretParameters) (azsecrets.SetSecretResponse, error) {
			return azsecrets.SetSecretResponse{}, &azcore.ResponseError{StatusCode: http.StatusForbidden, ErrorCode: "Forbidden"}
		},
	})

	_, err := other.Put(t.Context(), "db", "v", domain.ValueTypeSecret, "")
	require.Error(t, err)
	assert.NotErrorIs(t, err, provider.ErrPendingDeletion)
}

// TestPut guards #1142: a Key Vault version starts without tags and content type,
// so Put copies them, and writes nothing when it cannot read them.
func TestPut(t *testing.T) {
	t.Parallel()

	// One per use: Error() writes to the error, and the subtests run in parallel.
	forbidden := func() error { return &azcore.ResponseError{StatusCode: http.StatusForbidden} }
	older := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	newer := older.Add(time.Hour)
	tags := map[string]*string{"owner": new("team-a")}
	listed := []*azsecrets.SecretProperties{
		{ID: secretID("s", "old"), Tags: map[string]*string{"owner": new("old")}, Attributes: &azsecrets.SecretAttributes{Created: &older}},
		{ID: secretID("s", "new"), Tags: tags, ContentType: new("text/plain"), Attributes: &azsecrets.SecretAttributes{Created: &newer}},
	}

	for name, tt := range map[string]struct {
		getErr, listErr error
		listed          []*azsecrets.SecretProperties
		drop            bool
		want            *azsecrets.SetSecretParameters // nil: nothing is written
	}{
		"copies tags and content type": {
			want: &azsecrets.SetSecretParameters{Value: new("v"), Tags: tags, ContentType: new("text/plain")},
		},
		"copies from the version list when the value is not readable": {
			getErr: forbidden(), listed: listed,
			want: &azsecrets.SetSecretParameters{Value: new("v"), Tags: tags, ContentType: new("text/plain")},
		},
		"a missing secret has nothing to copy": {
			getErr: notFound(), want: &azsecrets.SetSecretParameters{Value: new("v")},
		},
		"unreadable tags stop the write":             {getErr: forbidden(), listErr: forbidden()},
		"an empty version list is not \"no tags\"":   {getErr: forbidden()},
		"two versions of one second are not guessed": {getErr: forbidden(), listed: []*azsecrets.SecretProperties{listed[1], listed[1]}},
		"WithoutTagCarry does not even read the tags": {
			getErr: forbidden(), listErr: forbidden(), drop: true,
			want: &azsecrets.SetSecretParameters{Value: new("v")},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var got *azsecrets.SetSecretParameters

			var store provider.Store = keyvault.New(&mockClient{
				getFunc: func(_ context.Context, name, version string) (azsecrets.GetSecretResponse, error) {
					assert.Empty(t, version)

					return azsecrets.GetSecretResponse{
						ID: secretID(name, "new"), Value: new("old"), Tags: tags, ContentType: new("text/plain"),
					}, tt.getErr
				},
				listVersFunc: func(context.Context, string) ([]*azsecrets.SecretProperties, error) {
					return tt.listed, tt.listErr
				},
				setFunc: func(_ context.Context, name string, params azsecrets.SetSecretParameters) (azsecrets.SetSecretResponse, error) {
					got = &params

					return azsecrets.SetSecretResponse{ID: secretID(name, "v2")}, nil
				},
			})

			if tt.drop {
				carrier, ok := store.(provider.TagCarrier)
				require.True(t, ok)

				store = carrier.WithoutTagCarry()
			}

			version, err := store.Put(t.Context(), "s", "v", domain.ValueTypeSecret, "")
			assert.Equal(t, tt.want, got)

			if tt.want == nil {
				require.ErrorContains(t, err, "--no-keep-tags")

				return
			}

			require.NoError(t, err)
			assert.Equal(t, "v2", version.ID)
		})
	}
}

func TestDelete(t *testing.T) {
	t.Parallel()

	var deleted string

	m := &mockClient{
		deleteFunc: func(_ context.Context, name string) (azsecrets.DeleteSecretResponse, error) {
			deleted = name

			return azsecrets.DeleteSecretResponse{}, nil
		},
	}
	store := keyvault.New(m)

	require.NoError(t, store.Delete(t.Context(), "my-secret"))
	assert.Equal(t, "my-secret", deleted)
}

func TestRestore(t *testing.T) {
	t.Parallel()

	var recovered string

	m := &mockClient{
		recoverFunc: func(_ context.Context, name string) (azsecrets.RecoverDeletedSecretResponse, error) {
			recovered = name

			return azsecrets.RecoverDeletedSecretResponse{}, nil
		},
	}
	store := keyvault.New(m)

	require.NoError(t, store.Restore(t.Context(), "my-secret"))
	assert.Equal(t, "my-secret", recovered)
}

func TestTag(t *testing.T) {
	t.Parallel()

	var written map[string]*string

	m := &mockClient{
		listVersFunc: func(_ context.Context, name string) ([]*azsecrets.SecretProperties, error) {
			return []*azsecrets.SecretProperties{{
				ID:         secretID(name, "v1"),
				Tags:       map[string]*string{"existing": new("keep")},
				Attributes: &azsecrets.SecretAttributes{Created: at(1, 1)},
			}}, nil
		},
		updateFunc: func(_ context.Context, _, version string, params updParams) (updResp, error) {
			// Must target the concrete current version, NOT an empty version:
			// PATCH /secrets/{name}/ (empty version) is rejected 405 by Key Vault.
			assert.Equal(t, "v1", version)

			written = params.Tags

			return updResp{}, nil
		},
	}
	store := keyvault.New(m)

	require.NoError(t, store.Tag(t.Context(), "my-secret", map[string]string{"env": "prod"}))
	assert.Equal(t, "keep", lo.FromPtr(written["existing"]))
	assert.Equal(t, "prod", lo.FromPtr(written["env"]))
}

func TestUntag(t *testing.T) {
	t.Parallel()

	var written map[string]*string

	m := &mockClient{
		listVersFunc: func(_ context.Context, name string) ([]*azsecrets.SecretProperties, error) {
			return []*azsecrets.SecretProperties{{
				ID:         secretID(name, "v1"),
				Tags:       map[string]*string{"env": new("prod"), "team": new("backend")},
				Attributes: &azsecrets.SecretAttributes{Created: at(1, 1)},
			}}, nil
		},
		updateFunc: func(_ context.Context, _, version string, params updParams) (updResp, error) {
			assert.Equal(t, "v1", version) // concrete version, never empty (405)

			written = params.Tags

			return updResp{}, nil
		},
	}
	store := keyvault.New(m)

	require.NoError(t, store.Untag(t.Context(), "my-secret", []string{"team"}))

	_, hasTeam := written["team"]
	assert.False(t, hasTeam)
	assert.Equal(t, "prod", lo.FromPtr(written["env"]))
}

// TestUpdateTags covers #1141: additions and removals go out in one write, so a
// failure leaves the modified time where it was.
func TestUpdateTags(t *testing.T) {
	t.Parallel()

	var writes []map[string]*string

	store := keyvault.New(&mockClient{
		listVersFunc: func(_ context.Context, name string) ([]*azsecrets.SecretProperties, error) {
			return []*azsecrets.SecretProperties{{
				ID:         secretID(name, "v1"),
				Tags:       map[string]*string{"env": new("dev"), "team": new("backend"), "keep": new("k")},
				Attributes: &azsecrets.SecretAttributes{Created: at(1, 1)},
			}}, nil
		},
		updateFunc: func(_ context.Context, _, _ string, params updParams) (updResp, error) {
			writes = append(writes, params.Tags)

			return updResp{}, nil
		},
	})

	require.NoError(t, store.UpdateTags(t.Context(), "my-secret", map[string]string{"env": "prod"}, []string{"team"}))
	assert.Equal(t, []map[string]*string{{"env": new("prod"), "keep": new("k")}}, writes)

	require.NoError(t, store.UpdateTags(t.Context(), "my-secret", nil, nil))
	assert.Len(t, writes, 1, "nothing to change writes nothing")
}

// TestTag_DisabledLatestVersion is the #1014 regression: an unversioned
// GetSecret returns 403 when the latest version is disabled, but its properties
// can still be updated. Tag reads the newest version's id and tags from the
// version list and never calls GetSecret.
func TestTag_DisabledLatestVersion(t *testing.T) {
	t.Parallel()

	var (
		gotVersion string
		written    map[string]*string
	)

	store := keyvault.New(&mockClient{
		getFunc: func(context.Context, string, string) (azsecrets.GetSecretResponse, error) {
			return azsecrets.GetSecretResponse{}, &azcore.ResponseError{StatusCode: http.StatusForbidden}
		},
		listVersFunc: func(_ context.Context, name string) ([]*azsecrets.SecretProperties, error) {
			return []*azsecrets.SecretProperties{
				{
					ID:         secretID(name, "old"),
					Tags:       map[string]*string{"stale": new("x")},
					Attributes: &azsecrets.SecretAttributes{Created: at(1, 1), Enabled: new(true)},
				},
				{
					ID:         secretID(name, "latest"),
					Tags:       map[string]*string{"existing": new("keep")},
					Attributes: &azsecrets.SecretAttributes{Created: at(2, 1), Enabled: new(false)},
				},
			}, nil
		},
		updateFunc: func(_ context.Context, _, version string, params updParams) (updResp, error) {
			gotVersion = version
			written = params.Tags

			return updResp{}, nil
		},
	})

	require.NoError(t, store.Tag(t.Context(), "my-secret", map[string]string{"env": "prod"}))
	assert.Equal(t, "latest", gotVersion)
	assert.Equal(t, map[string]*string{"existing": new("keep"), "env": new("prod")}, written)
}

// TestTag_NoVersions verifies tagging a secret with no versions is not-found.
func TestTag_NoVersions(t *testing.T) {
	t.Parallel()

	store := keyvault.New(&mockClient{
		listVersFunc: func(context.Context, string) ([]*azsecrets.SecretProperties, error) { return nil, nil },
	})

	require.ErrorIs(t, store.Tag(t.Context(), "gone", map[string]string{"k": "v"}), provider.ErrNotFound)
}

// Compile-time assertion that the mock satisfies the adapter's Client interface.
var _ keyvault.Client = (*mockClient)(nil)

// serverError returns a non-404 Key Vault error, which must NOT map to
// provider.ErrNotFound.
func serverError() error {
	return &azcore.ResponseError{StatusCode: http.StatusInternalServerError}
}

// verPair is a (version id, created time) pair for building version-list
// fixtures. A nil created time means the version has no Created attribute.
type verPair struct {
	version string
	created *time.Time
}

// versionsFixture builds a listVersFunc returning the given version pairs.
func versionsFixture(pairs ...verPair) func(context.Context, string) ([]*azsecrets.SecretProperties, error) {
	return func(_ context.Context, name string) ([]*azsecrets.SecretProperties, error) {
		out := make([]*azsecrets.SecretProperties, 0, len(pairs))
		for _, p := range pairs {
			out = append(out, &azsecrets.SecretProperties{
				ID:         secretID(name, p.version),
				Attributes: &azsecrets.SecretAttributes{Created: p.created},
			})
		}

		return out, nil
	}
}

// at returns a pointer to a fixed-year (2024) UTC date, for building ordered
// version timestamps in tests.
func at(mo time.Month, d int) *time.Time {
	t := time.Date(2024, mo, d, 0, 0, 0, 0, time.UTC)

	return &t
}

// TestResolve_ShiftResolution exhaustively covers the ~SHIFT resolution logic,
// which is the most provider-difference-prone path: Key Vault versions are
// opaque ids ordered only by creation time, so shifts walk a sorted list.
func TestResolve_ShiftResolution(t *testing.T) {
	t.Parallel()

	// Three versions, distinct timestamps: v3 (newest) .. v1 (oldest).
	threeVersions := versionsFixture(
		verPair{"v1", at(1, 1)},
		verPair{"v3", at(3, 15)},
		verPair{"v2", at(2, 10)},
	)

	tests := []struct {
		name    string
		spec    string
		want    string // expected resolved version id
		wantErr string // substring; empty means no error
	}{
		{name: "no shift is current", spec: "", want: ""},
		{name: "shift one back", spec: "~1", want: "v2"},
		{name: "shift two back reaches oldest", spec: "~2", want: "v1"},
		{name: "cumulative shift ~1~1", spec: "~1~1", want: "v1"},
		{name: "bare tilde is one back", spec: "~", want: "v2"},
		{name: "double tilde is two back", spec: "~~", want: "v1"},
		{name: "shift out of range", spec: "~3", wantErr: "out of range"},
		{name: "absolute id then shift", spec: "#v3~1", want: "v2"},
		{name: "absolute id no shift needs no ordering", spec: "#v2", want: "v2"},
		{name: "absolute id then shift to oldest", spec: "#v3~2", want: "v1"},
		{name: "absolute id not found with shift", spec: "#ghost~1", wantErr: "version not found"},
		{name: "absolute id shift out of range", spec: "#v1~1", wantErr: "out of range"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store := keyvault.New(&mockClient{listVersFunc: threeVersions})
			ref, err := store.Resolve(t.Context(), "my-secret", tc.spec)

			if tc.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErr)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tc.want, ref.ID())
		})
	}
}

// TestResolve_ShiftWithNoVersions verifies a shift against a secret with no
// versions is a clear error, not a panic or out-of-range index.
func TestResolve_ShiftWithNoVersions(t *testing.T) {
	t.Parallel()

	m := &mockClient{
		listVersFunc: func(_ context.Context, _ string) ([]*azsecrets.SecretProperties, error) {
			return nil, nil
		},
	}
	store := keyvault.New(m)

	_, err := store.Resolve(t.Context(), "my-secret", "~1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no versions")
}

// TestResolve_ShiftListError verifies a listing failure during shift resolution
// is surfaced (and not-found is mapped to provider.ErrNotFound).
func TestResolve_ShiftListError(t *testing.T) {
	t.Parallel()

	m := &mockClient{
		listVersFunc: func(_ context.Context, _ string) ([]*azsecrets.SecretProperties, error) {
			return nil, notFound()
		},
	}
	store := keyvault.New(m)

	_, err := store.Resolve(t.Context(), "my-secret", "~1")
	require.ErrorIs(t, err, provider.ErrNotFound)
}

// TestResolve_OrderingEqualTimestamps documents the #314 fix: Key Vault Created
// timestamps are second-granular and the list-versions API returns versions
// unordered, so two versions written in the same second are indistinguishable
// by time. A deterministic version-id tie-break (descending) is applied, so the
// ~N result no longer depends on the arbitrary API/input order. This is the
// fallback when the service cannot say which version it serves (here a 403).
func TestResolve_OrderingEqualTimestamps(t *testing.T) {
	t.Parallel()

	same := at(5, 20)

	// Both input orders must yield the same result: with the id-desc tie-break
	// "second" > "first", so "second" is newest (index 0) and ~1 is "first".
	for _, order := range [][]verPair{
		{{"first", same}, {"second", same}},
		{{"second", same}, {"first", same}},
	} {
		m := &mockClient{
			listVersFunc: versionsFixture(order...),
			getFunc: func(context.Context, string, string) (azsecrets.GetSecretResponse, error) {
				return azsecrets.GetSecretResponse{}, &azcore.ResponseError{StatusCode: http.StatusForbidden}
			},
		}
		store := keyvault.New(m)

		prev, err := store.Resolve(t.Context(), "my-secret", "~1")
		require.NoError(t, err)
		assert.Equal(t, "first", prev.ID(), "input order %v", order)
	}
}

// TestSameSecondTieUsesServedVersion is the #991 regression: when the newest
// versions share a creation second, the version the service serves (an
// unversioned GetSecret) is current and ~1 is the other one, even when the id
// tie-break would order them the other way round.
func TestSameSecondTieUsesServedVersion(t *testing.T) {
	t.Parallel()

	same := at(5, 20)
	served := "00000000000000000000000000000000"
	other := "ffffffffffffffffffffffffffffffff"

	newStore := func(getCalls *int) *keyvault.Store {
		return keyvault.New(&mockClient{
			listVersFunc: versionsFixture(verPair{"older", at(5, 19)}, verPair{other, same}, verPair{served, same}),
			getFunc: func(_ context.Context, name, version string) (azsecrets.GetSecretResponse, error) {
				*getCalls++

				assert.Empty(t, version)

				return azsecrets.GetSecretResponse{ID: secretID(name, served)}, nil
			},
		})
	}

	t.Run("History marks the served version current", func(t *testing.T) {
		t.Parallel()

		var calls int

		versions, err := newStore(&calls).History(t.Context(), "my-secret")
		require.NoError(t, err)
		assert.Equal(t, []string{served, other, "older"}, lo.Map(versions, func(v domain.Version, _ int) string {
			return v.ID
		}))
		assert.True(t, versions[0].Current)
		assert.False(t, versions[1].Current)
		assert.Equal(t, 1, calls)
	})

	t.Run("~1 resolves to the unserved version", func(t *testing.T) {
		t.Parallel()

		var calls int

		ref, err := newStore(&calls).Resolve(t.Context(), "my-secret", "~1")
		require.NoError(t, err)
		assert.Equal(t, other, ref.ID())
	})

	t.Run("no tie needs no GetSecret", func(t *testing.T) {
		t.Parallel()

		store := keyvault.New(&mockClient{
			listVersFunc: versionsFixture(verPair{"v1", at(1, 1)}, verPair{"v2", at(2, 1)}),
		})

		versions, err := store.History(t.Context(), "my-secret")
		require.NoError(t, err)
		assert.Equal(t, "v2", versions[0].ID)
	})
}

// TestHistory_NilCreatedSortsLast verifies versions with no Created timestamp
// are ordered after those that have one (newest-first), rather than crashing.
func TestHistory_NilCreatedSortsLast(t *testing.T) {
	t.Parallel()

	m := &mockClient{
		listVersFunc: versionsFixture(
			verPair{"no-time", nil},
			verPair{"dated", at(1, 5)},
		),
	}
	store := keyvault.New(m)

	versions, err := store.History(t.Context(), "my-secret")
	require.NoError(t, err)
	require.Len(t, versions, 2)
	// Dated version is "newer" than the one with no timestamp.
	assert.Equal(t, "dated", versions[0].ID)
	assert.Equal(t, "no-time", versions[1].ID)
}

// TestHistory_ListError verifies History surfaces a listing error (mapped to
// provider.ErrNotFound for a 404).
func TestHistory_ListError(t *testing.T) {
	t.Parallel()

	m := &mockClient{
		listVersFunc: func(_ context.Context, _ string) ([]*azsecrets.SecretProperties, error) {
			return nil, notFound()
		},
	}
	store := keyvault.New(m)

	_, err := store.History(t.Context(), "my-secret")
	require.ErrorIs(t, err, provider.ErrNotFound)
}

func TestGet_NoTags(t *testing.T) {
	t.Parallel()

	store := keyvault.New(&mockClient{
		getFunc: func(_ context.Context, name, _ string) (azsecrets.GetSecretResponse, error) {
			return azsecrets.GetSecretResponse{ID: secretID(name, "v1"), Value: new("v")}, nil
		},
	})

	entry, err := store.Get(t.Context(), "my-secret", provider.VersionRef{})
	require.NoError(t, err)
	assert.Empty(t, entry.Tags)
	assert.True(t, entry.TagsKnown)
}

// TestGet_ByExplicitVersion verifies a resolved opaque version id is passed
// through to GetSecret (the version-specific read path).
func TestGet_ByExplicitVersion(t *testing.T) {
	t.Parallel()

	var gotVersion string

	m := &mockClient{
		getFunc: func(_ context.Context, name, version string) (azsecrets.GetSecretResponse, error) {
			gotVersion = version

			return azsecrets.GetSecretResponse{
				ID:    secretID(name, version),
				Value: new("older-value"),
			}, nil
		},
	}
	store := keyvault.New(m)

	entry, err := store.Get(t.Context(), "my-secret", provider.NewVersionRef("abc123"))
	require.NoError(t, err)
	assert.Equal(t, "abc123", gotVersion)
	assert.Equal(t, "older-value", entry.Value)
}

// TestGet_NilFieldsTolerated verifies a response with a nil ID and nil Enabled
// flag does not crash and yields empty version id / no label.
func TestGet_NilFieldsTolerated(t *testing.T) {
	t.Parallel()

	m := &mockClient{
		getFunc: func(_ context.Context, _, _ string) (azsecrets.GetSecretResponse, error) {
			return azsecrets.GetSecretResponse{
				ID:         nil,
				Value:      new("v"),
				Attributes: &azsecrets.SecretAttributes{Enabled: nil},
			}, nil
		},
	}
	store := keyvault.New(m)

	entry, err := store.Get(t.Context(), "my-secret", provider.VersionRef{})
	require.NoError(t, err)
	assert.Empty(t, entry.Version.ID)
	assert.Empty(t, entry.Version.State)
}

// TestStore_ErrorPaths covers the non-not-found error branches of the write and
// list operations, ensuring they wrap the operation rather than masquerading as
// not-found.
func TestStore_ErrorPaths(t *testing.T) {
	t.Parallel()

	t.Run("list error", func(t *testing.T) {
		t.Parallel()

		store := keyvault.New(&mockClient{
			listFunc: func(_ context.Context) ([]*azsecrets.SecretProperties, error) {
				return nil, serverError()
			},
		})
		_, err := store.List(t.Context())
		require.Error(t, err)
		assert.NotErrorIs(t, err, provider.ErrNotFound)
	})

	t.Run("create existence-check error", func(t *testing.T) {
		t.Parallel()

		store := keyvault.New(&mockClient{
			getFunc: func(_ context.Context, _, _ string) (azsecrets.GetSecretResponse, error) {
				return azsecrets.GetSecretResponse{}, serverError()
			},
		})
		_, err := store.Create(t.Context(), "s", "v", domain.ValueTypeSecret, "")
		require.Error(t, err)
		assert.NotErrorIs(t, err, provider.ErrAlreadyExists)
	})

	t.Run("put error", func(t *testing.T) {
		t.Parallel()

		store := keyvault.New(&mockClient{
			getFunc: func(_ context.Context, _, _ string) (azsecrets.GetSecretResponse, error) {
				return azsecrets.GetSecretResponse{}, nil
			},
			setFunc: func(_ context.Context, _ string, _ azsecrets.SetSecretParameters) (azsecrets.SetSecretResponse, error) {
				return azsecrets.SetSecretResponse{}, serverError()
			},
		})
		_, err := store.Put(t.Context(), "s", "v", domain.ValueTypeSecret, "")
		require.Error(t, err)
	})

	t.Run("delete error", func(t *testing.T) {
		t.Parallel()

		store := keyvault.New(&mockClient{
			deleteFunc: func(_ context.Context, _ string) (azsecrets.DeleteSecretResponse, error) {
				return azsecrets.DeleteSecretResponse{}, serverError()
			},
		})
		err := store.Delete(t.Context(), "s")
		require.Error(t, err)
	})

	t.Run("tag current-tags fetch error", func(t *testing.T) {
		t.Parallel()

		store := keyvault.New(&mockClient{
			listVersFunc: func(context.Context, string) ([]*azsecrets.SecretProperties, error) {
				return nil, serverError()
			},
		})
		err := store.Tag(t.Context(), "s", map[string]string{"env": "prod"})
		require.Error(t, err)
	})

	t.Run("untag update error", func(t *testing.T) {
		t.Parallel()

		store := keyvault.New(&mockClient{
			listVersFunc: func(_ context.Context, name string) ([]*azsecrets.SecretProperties, error) {
				return []*azsecrets.SecretProperties{{
					ID:   secretID(name, "v1"),
					Tags: map[string]*string{"env": new("prod")},
				}}, nil
			},
			updateFunc: func(_ context.Context, _, _ string, _ updParams) (updResp, error) {
				return updResp{}, serverError()
			},
		})
		err := store.Untag(t.Context(), "s", []string{"env"})
		require.Error(t, err)
	})

	t.Run("empty tag/untag is a no-op", func(t *testing.T) {
		t.Parallel()

		// No client funcs set: if Tag/Untag tried to call the client with an
		// empty set, the nil func would panic. They must short-circuit.
		store := keyvault.New(&mockClient{})
		require.NoError(t, store.Tag(t.Context(), "s", nil))
		require.NoError(t, store.Untag(t.Context(), "s", nil))
	})
}
