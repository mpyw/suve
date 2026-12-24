//go:build production || dev

// These are staging.go's in-package binding tests.
//declscope:namespace staging

package gui

import (
	"context"
	"errors"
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
)

// The staging WRITE bindings (StagingAdd/Edit/Delete/AddTag/RemoveTag/Diff) are
// the ones the older staging_integration_internal_test.go never exercises: it
// seeds staged state via stagingStore.StageEntry directly. Covering them needs
// BOTH seams at once — the mock staging store (so the executor has somewhere to
// stage) AND a registry override (so serviceStrategyScoped can resolve a
// providermock.Store-backed strategy through the package-global registry).
//
// setupStagingWriteBindingApp combines them: it builds an App on scope, runs Startup,
// injects the mock staging store, and swaps the package-global registry for one
// whose only factory returns store for every (scope, kind). The registry is a
// package global, so tests that call this must NOT run in parallel (matching
// secret_internal_test.go / param_internal_test.go). The cleanup restores it.
func setupStagingWriteBindingApp(t *testing.T, scope provider.Scope, store provider.Store) *App {
	t.Helper()

	app := newTestApp(t, scope, "")
	mustServiceStartup(t, app)
	app.stagingStore = testutil.NewMockStore()

	orig := registry
	registry = provider.NewRegistry()
	registry.Register(scope.Provider, fakeFactory{store: store})
	t.Cleanup(func() { registry = orig })

	return app
}

// stagingExistingParamStore is a providermock whose Get reports every name as an
// existing plaintext entry EXCEPT the reserved "not-found" names, which report
// provider.ErrNotFound. A create (StagingAdd) targets a not-found name so the
// resource "does not exist"; an edit/delete/tag targets an existing name.
func stagingExistingParamStore() *providermock.Store {
	return &providermock.Store{
		GetFunc: func(_ context.Context, name string, _ provider.VersionRef) (*domain.Entry, error) {
			if name == "/app/new" || name == "app/flag" {
				return nil, provider.ErrNotFound
			}

			return &domain.Entry{
				Name:    name,
				Value:   "remote-value",
				Type:    domain.ValueTypePlaintext,
				Version: domain.Version{ID: "1"},
			}, nil
		},
	}
}

// stagingExistingSecretStore mirrors stagingExistingParamStore for the secret service.
func stagingExistingSecretStore() *providermock.Store {
	return &providermock.Store{
		GetFunc: func(_ context.Context, name string, _ provider.VersionRef) (*domain.Entry, error) {
			if name == "new-secret" {
				return nil, provider.ErrNotFound
			}

			return &domain.Entry{
				Name:    name,
				Value:   "remote-secret",
				Type:    domain.ValueTypeSecret,
				Version: domain.Version{ID: "1"},
			}, nil
		},
	}
}

// TestApp_StagingAdd covers StagingAdd for the param and secret services: a
// create against a name the provider store reports as not-found is staged and
// surfaces through StagingStatus as an "create" operation. The secret case also
// exercises the serviceStrategyScoped secret branch + strategyAsScoped[EditStrategy].
//
//nolint:paralleltest // overrides the package-global registry.
func TestApp_StagingAdd(t *testing.T) {
	t.Run("param create", func(t *testing.T) {
		app := setupStagingWriteBindingApp(t, provider.Scope{Provider: provider.ProviderAWS}, stagingExistingParamStore())

		res, err := app.StagingAdd("param", "/app/new", "fresh", "", "", "")
		require.NoError(t, err)
		assert.Equal(t, "/app/new", res.Name)

		status, err := app.StagingStatus()
		require.NoError(t, err)
		require.Len(t, status.Param, 1)
		assert.Equal(t, "/app/new", status.Param[0].Name)
		assert.Equal(t, "create", status.Param[0].Operation)
		require.NotNil(t, status.Param[0].Value)
		assert.Equal(t, "fresh", *status.Param[0].Value)
	})

	t.Run("secret create", func(t *testing.T) {
		app := setupStagingWriteBindingApp(t, provider.Scope{Provider: provider.ProviderAWS}, stagingExistingSecretStore())

		res, err := app.StagingAdd("secret", "new-secret", "s3cr3t", "", "", "")
		require.NoError(t, err)
		assert.Equal(t, "new-secret", res.Name)

		status, err := app.StagingStatus()
		require.NoError(t, err)
		require.Len(t, status.Secret, 1)
		assert.Equal(t, "new-secret", status.Secret[0].Name)
		assert.Equal(t, "create", status.Secret[0].Operation)
	})

	t.Run("invalid service", func(t *testing.T) {
		app := setupStagingWriteBindingApp(t, provider.Scope{Provider: provider.ProviderAWS}, stagingExistingParamStore())

		_, err := app.StagingAdd("bogus", "/x", "v", "", "", "")
		assert.ErrorIs(t, err, errInvalidService)
	})
}

// TestApp_StagingEdit covers StagingEdit: an update against an existing item is
// staged (value must differ from the provider's current value or the edit would
// auto-skip). Exercises strategyAsScoped[EditStrategy] + serviceStrategyScoped.
//
//nolint:paralleltest // overrides the package-global registry.
func TestApp_StagingEdit(t *testing.T) {
	t.Run("param update", func(t *testing.T) {
		app := setupStagingWriteBindingApp(t, provider.Scope{Provider: provider.ProviderAWS}, stagingExistingParamStore())

		res, err := app.StagingEdit("param", "/app/config", "changed", "", "", "", "")
		require.NoError(t, err)
		assert.Equal(t, "/app/config", res.Name)

		status, err := app.StagingStatus()
		require.NoError(t, err)
		require.Len(t, status.Param, 1)
		assert.Equal(t, "update", status.Param[0].Operation)
		require.NotNil(t, status.Param[0].Value)
		assert.Equal(t, "changed", *status.Param[0].Value)
	})

	t.Run("secret update", func(t *testing.T) {
		app := setupStagingWriteBindingApp(t, provider.Scope{Provider: provider.ProviderAWS}, stagingExistingSecretStore())

		res, err := app.StagingEdit("secret", "my-secret", "rotated", "", "", "", "")
		require.NoError(t, err)
		assert.Equal(t, "my-secret", res.Name)

		status, err := app.StagingStatus()
		require.NoError(t, err)
		require.Len(t, status.Secret, 1)
		assert.Equal(t, "update", status.Secret[0].Operation)
	})

	t.Run("invalid service", func(t *testing.T) {
		app := setupStagingWriteBindingApp(t, provider.Scope{Provider: provider.ProviderAWS}, stagingExistingParamStore())

		_, err := app.StagingEdit("bogus", "/x", "v", "", "", "", "")
		assert.ErrorIs(t, err, errInvalidService)
	})
}

// TestApp_StagingWrites_ReportNoEffect guards #1169: a write that stages nothing, or
// takes back a staged change, says so.
//
//nolint:paralleltest // overrides the package-global registry.
func TestApp_StagingWrites_ReportNoEffect(t *testing.T) {
	app := setupStagingWriteBindingApp(t, provider.Scope{Provider: provider.ProviderAWS}, &providermock.Store{
		GetFunc: func(_ context.Context, name string, _ provider.VersionRef) (*domain.Entry, error) {
			if name == "/app/new" {
				return nil, provider.ErrNotFound
			}

			return &domain.Entry{
				Name: name, Value: "current", Type: domain.ValueTypePlaintext, Version: domain.Version{ID: "1"},
				Tags: []domain.Tag{{Key: "env", Value: "prod"}}, TagsKnown: true,
			}, nil
		},
	})

	edit := func(value string) StagingEditResult {
		t.Helper()

		res, err := app.StagingEdit("param", "/app/config", value, "", "", "", "")
		require.NoError(t, err)

		return *res
	}

	assert.Equal(t, StagingEditResult{Name: "/app/config", Skipped: true}, edit("current"))
	assert.Equal(t, StagingEditResult{Name: "/app/config"}, edit("changed"))
	assert.Equal(t, StagingEditResult{Name: "/app/config", Unstaged: true}, edit("current"))

	added, err := app.StagingAddTag("param", "/app/config", "env", "prod", "")
	require.NoError(t, err)
	assert.Equal(t, StagingAddTagResult{Name: "/app/config", Skipped: true}, *added)

	removed, err := app.StagingRemoveTag("param", "/app/config", "missing", "")
	require.NoError(t, err)
	assert.Equal(t, StagingRemoveTagResult{Name: "/app/config", Skipped: true}, *removed)

	_, err = app.StagingAdd("param", "/app/new", "v", "", "", "")
	require.NoError(t, err)

	deleted, err := app.StagingDelete("param", "/app/new", false, 0, "")
	require.NoError(t, err)
	assert.Equal(t, StagingDeleteResult{Name: "/app/new", Unstaged: true}, *deleted)
}

// TestApp_StagingDelete covers StagingDelete: a delete against an existing item
// is staged. Exercises strategyAsScoped[DeleteStrategy] + serviceStrategyScoped.
//
//nolint:paralleltest // overrides the package-global registry.
func TestApp_StagingDelete(t *testing.T) {
	t.Run("param delete", func(t *testing.T) {
		app := setupStagingWriteBindingApp(t, provider.Scope{Provider: provider.ProviderAWS}, stagingExistingParamStore())

		res, err := app.StagingDelete("param", "/app/config", false, 0, "")
		require.NoError(t, err)
		assert.Equal(t, "/app/config", res.Name)

		status, err := app.StagingStatus()
		require.NoError(t, err)
		require.Len(t, status.Param, 1)
		assert.Equal(t, "delete", status.Param[0].Operation)
		assert.Nil(t, status.Param[0].Value)
	})

	t.Run("secret delete", func(t *testing.T) {
		app := setupStagingWriteBindingApp(t, provider.Scope{Provider: provider.ProviderAWS}, stagingExistingSecretStore())

		// Secret delete has recovery-window options; force=true skips validation.
		res, err := app.StagingDelete("secret", "my-secret", true, 0, "")
		require.NoError(t, err)
		assert.Equal(t, "my-secret", res.Name)

		status, err := app.StagingStatus()
		require.NoError(t, err)
		require.Len(t, status.Secret, 1)
		assert.Equal(t, "delete", status.Secret[0].Operation)
	})

	t.Run("invalid service", func(t *testing.T) {
		app := setupStagingWriteBindingApp(t, provider.Scope{Provider: provider.ProviderAWS}, stagingExistingParamStore())

		_, err := app.StagingDelete("bogus", "/x", false, 0, "")
		assert.ErrorIs(t, err, errInvalidService)
	})
}

// TestApp_StagingAddRemoveTag covers StagingAddTag and StagingRemoveTag: staged
// tag add/remove against an existing item surface through StagingStatus.
//
//nolint:paralleltest // overrides the package-global registry.
func TestApp_StagingAddRemoveTag(t *testing.T) {
	t.Run("add tag", func(t *testing.T) {
		app := setupStagingWriteBindingApp(t, provider.Scope{Provider: provider.ProviderAWS}, stagingExistingParamStore())

		res, err := app.StagingAddTag("param", "/app/config", "env", "prod", "")
		require.NoError(t, err)
		assert.Equal(t, "/app/config", res.Name)

		status, err := app.StagingStatus()
		require.NoError(t, err)
		require.Len(t, status.ParamTags, 1)
		assert.Equal(t, "/app/config", status.ParamTags[0].Name)
		assert.Equal(t, "prod", status.ParamTags[0].AddTags["env"])
	})

	t.Run("remove tag", func(t *testing.T) {
		app := setupStagingWriteBindingApp(t, provider.Scope{Provider: provider.ProviderAWS}, stagingExistingParamStore())

		res, err := app.StagingRemoveTag("param", "/app/config", "deprecated", "")
		require.NoError(t, err)
		assert.Equal(t, "/app/config", res.Name)

		status, err := app.StagingStatus()
		require.NoError(t, err)
		require.Len(t, status.ParamTags, 1)
		assert.Contains(t, status.ParamTags[0].RemoveTags, "deprecated")
	})

	t.Run("add tag invalid service", func(t *testing.T) {
		app := setupStagingWriteBindingApp(t, provider.Scope{Provider: provider.ProviderAWS}, stagingExistingParamStore())

		_, err := app.StagingAddTag("bogus", "/x", "k", "v", "")
		assert.ErrorIs(t, err, errInvalidService)
	})

	t.Run("remove tag invalid service", func(t *testing.T) {
		app := setupStagingWriteBindingApp(t, provider.Scope{Provider: provider.ProviderAWS}, stagingExistingParamStore())

		_, err := app.StagingRemoveTag("bogus", "/x", "k", "")
		assert.ErrorIs(t, err, errInvalidService)
	})
}

// TestApp_StagingDiff covers StagingDiff: after staging an update via the write
// binding, the diff resolves the provider's current value through the
// registry-backed strategy (strategyAsScoped[DiffStrategy]) and reports a normal entry.
//
//nolint:paralleltest // overrides the package-global registry.
func TestApp_StagingDiff(t *testing.T) {
	t.Run("param diff of a staged update", func(t *testing.T) {
		app := setupStagingWriteBindingApp(t, provider.Scope{Provider: provider.ProviderAWS}, stagingExistingParamStore())

		_, err := app.StagingEdit("param", "/app/config", "changed", "", "", "", "")
		require.NoError(t, err)

		diff, err := app.StagingDiff("param", "/app/config")
		require.NoError(t, err)
		require.Len(t, diff.Entries, 1)
		assert.Equal(t, "/app/config", diff.Entries[0].Name)
		assert.Equal(t, "normal", diff.Entries[0].Type)
		assert.Equal(t, "remote-value", diff.Entries[0].RemoteValue)
		assert.Equal(t, "changed", diff.Entries[0].StagedValue)
	})

	t.Run("secret diff of a staged update", func(t *testing.T) {
		app := setupStagingWriteBindingApp(t, provider.Scope{Provider: provider.ProviderAWS}, stagingExistingSecretStore())

		_, err := app.StagingEdit("secret", "my-secret", "rotated", "", "", "", "")
		require.NoError(t, err)

		diff, err := app.StagingDiff("secret", "my-secret")
		require.NoError(t, err)
		require.Len(t, diff.Entries, 1)
		assert.Equal(t, "normal", diff.Entries[0].Type)
		assert.True(t, diff.Entries[0].Secret, "a secret-service entry masks its value")
	})

	t.Run("diff of an unstaged item warns", func(t *testing.T) {
		app := setupStagingWriteBindingApp(t, provider.Scope{Provider: provider.ProviderAWS}, stagingExistingParamStore())

		diff, err := app.StagingDiff("param", "/app/config")
		require.NoError(t, err)
		require.Len(t, diff.Entries, 1)
		assert.Equal(t, "warning", diff.Entries[0].Type)
	})

	t.Run("invalid service", func(t *testing.T) {
		app := setupStagingWriteBindingApp(t, provider.Scope{Provider: provider.ProviderAWS}, stagingExistingParamStore())

		_, err := app.StagingDiff("bogus", "/x")
		assert.ErrorIs(t, err, errInvalidService)
	})
}

// TestApp_StagingWriteBindings_AzureAppConfig covers the Azure App Configuration
// namespace-guard branches: stagingEditStrategyForNamespace validates+scopes the target
// namespace for the param service (staging.go:491-503), StagingDelete's own App
// Config branch (staging.go:558-568), and StagingDiff's serviceStrategyScoped
// Azure-param branch. A filter-shaped namespace (`*` / `,`-list) is rejected so
// a write can never target more than one concrete (key, namespace).
//
//nolint:paralleltest // overrides the package-global registry.
func TestApp_StagingWriteBindings_AzureAppConfig(t *testing.T) {
	azureScope := provider.Scope{Provider: provider.ProviderAzure, StoreName: "my-store"}

	t.Run("add stages under the concrete namespace", func(t *testing.T) {
		app := setupStagingWriteBindingApp(t, azureScope, stagingExistingParamStore())

		res, err := app.StagingAdd("param", "app/flag", "on", "dev", "", "")
		require.NoError(t, err)
		assert.Equal(t, "app/flag", res.Name)

		status, err := app.StagingStatus()
		require.NoError(t, err)
		require.Len(t, status.Param, 1)
		assert.Equal(t, "app/flag", status.Param[0].Name)
		assert.Equal(t, "dev", status.Param[0].Namespace, "the create is keyed to its namespace")
		assert.Equal(t, "create", status.Param[0].Operation)
	})

	t.Run("delete stages under the concrete namespace", func(t *testing.T) {
		app := setupStagingWriteBindingApp(t, azureScope, stagingExistingParamStore())

		res, err := app.StagingDelete("param", "app/existing", false, 0, "dev")
		require.NoError(t, err)
		assert.Equal(t, "app/existing", res.Name)

		status, err := app.StagingStatus()
		require.NoError(t, err)
		require.Len(t, status.Param, 1)
		assert.Equal(t, "dev", status.Param[0].Namespace)
		assert.Equal(t, "delete", status.Param[0].Operation)
	})

	t.Run("add rejects a filter-shaped namespace", func(t *testing.T) {
		app := setupStagingWriteBindingApp(t, azureScope, stagingExistingParamStore())

		_, err := app.StagingAdd("param", "app/flag", "on", "*", "", "")
		require.Error(t, err, "a `*` namespace names all namespaces and must be rejected")
	})

	t.Run("delete rejects a filter-shaped namespace", func(t *testing.T) {
		app := setupStagingWriteBindingApp(t, azureScope, stagingExistingParamStore())

		_, err := app.StagingDelete("param", "app/existing", false, 0, "dev,prd")
		require.Error(t, err, "a `,`-list namespace names multiple namespaces and must be rejected")
	})

	t.Run("diff resolves the App Config param strategy", func(t *testing.T) {
		app := setupStagingWriteBindingApp(t, azureScope, stagingExistingParamStore())

		_, err := app.StagingEdit("param", "app/existing", "changed", "dev", "", "", "")
		require.NoError(t, err)

		diff, err := app.StagingDiff("param", "app/existing")
		require.NoError(t, err)
		require.Len(t, diff.Entries, 1)
		assert.Equal(t, "app/existing", diff.Entries[0].Name)
		assert.Equal(t, "dev", diff.Entries[0].Namespace)
	})
}

// TestApp_StagingWriteBindings_AzureKeyVault covers the serviceStrategyScoped
// Azure secret branch: a Key Vault secret create resolves the Key Vault strategy
// through the registry override and stages a create.
//
//nolint:paralleltest // overrides the package-global registry.
func TestApp_StagingWriteBindings_AzureKeyVault(t *testing.T) {
	azureScope := provider.Scope{Provider: provider.ProviderAzure, VaultName: "my-vault"}
	app := setupStagingWriteBindingApp(t, azureScope, stagingExistingSecretStore())

	res, err := app.StagingAdd("secret", "new-secret", "s3cr3t", "", "", "")
	require.NoError(t, err)
	assert.Equal(t, "new-secret", res.Name)

	status, err := app.StagingStatus()
	require.NoError(t, err)
	require.Len(t, status.Secret, 1)
	assert.Equal(t, "create", status.Secret[0].Operation)
}

// TestApp_StagingWriteBindings_GoogleCloud covers the serviceStrategyScoped
// Google Cloud secret branch (Google Cloud has no param service): a secret
// create resolves the Google Cloud strategy through the registry override.
//
//nolint:paralleltest // overrides the package-global registry.
func TestApp_StagingWriteBindings_GoogleCloud(t *testing.T) {
	gcloudScope := provider.Scope{Provider: provider.ProviderGoogleCloud}
	app := setupStagingWriteBindingApp(t, gcloudScope, stagingExistingSecretStore())

	res, err := app.StagingAdd("secret", "new-secret", "s3cr3t", "", "", "")
	require.NoError(t, err)
	assert.Equal(t, "new-secret", res.Name)

	status, err := app.StagingStatus()
	require.NoError(t, err)
	require.Len(t, status.Secret, 1)
	assert.Equal(t, "create", status.Secret[0].Operation)
	assert.Empty(t, status.Param, "Google Cloud has no param service")
}

// stagingApplyAllStore is a providermock for both AWS services: "taken" already
// exists (so a staged create of it conflicts), every other name is not found.
// Each write is recorded in *writes.
func stagingApplyAllStore(writes *[]string) *providermock.Store {
	modified := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	record := func(_ context.Context, name, _ string, _ domain.ValueType, _ string, _ ...provider.WriteOption) (domain.Version, error) {
		*writes = append(*writes, name)

		return domain.Version{ID: "1"}, nil
	}

	return &providermock.Store{
		GetFunc: func(_ context.Context, name string, _ provider.VersionRef) (*domain.Entry, error) {
			if name != "taken" {
				return nil, provider.ErrNotFound
			}

			return &domain.Entry{Name: name, Value: "remote", Modified: &modified}, nil
		},
		CreateFunc: record,
		PutFunc:    record,
	}
}

// TestApp_StagingApplyAll pins the all-service apply to GlobalApplyUseCase's
// contract (#982): a conflict in one service rejects the whole apply, so the
// other service is neither written nor unstaged. Ignoring conflicts applies both.
//
//nolint:paralleltest // overrides the package-global registry.
func TestApp_StagingApplyAll(t *testing.T) {
	stage := func(t *testing.T, app *App) {
		t.Helper()

		require.NoError(t, app.stagingStore.StageEntry(app.ctx, staging.ServiceParam, staging.EntryKey{Name: "/app/new"}, staging.Entry{
			Operation: staging.OperationCreate,
			Value:     lo.ToPtr("p"),
		}))
		require.NoError(t, app.stagingStore.StageEntry(app.ctx, staging.ServiceSecret, staging.EntryKey{Name: "taken"}, staging.Entry{
			Operation: staging.OperationCreate,
			Value:     lo.ToPtr("s"),
		}))
	}

	t.Run("a conflict in one service applies nothing", func(t *testing.T) {
		var writes []string

		app := setupStagingWriteBindingApp(t, provider.Scope{Provider: provider.ProviderAWS}, stagingApplyAllStore(&writes))
		stage(t, app)

		result, err := app.StagingApplyAll(false, false)
		require.NoError(t, err)
		require.Len(t, result.Conflicts, 1)
		assert.Contains(t, result.Conflicts[0], "Secrets Manager: taken: ")
		assert.Contains(t, result.Conflicts[0], "then edit it", "a staged create needs another way out (#1150)")
		assert.Zero(t, result.EntrySucceeded)
		assert.Empty(t, writes)

		status, err := app.StagingStatus()
		require.NoError(t, err)
		assert.Len(t, status.Param, 1, "the conflict-free param must stay staged")
		assert.Len(t, status.Secret, 1)
	})

	t.Run("ignoring conflicts applies every service", func(t *testing.T) {
		var writes []string

		app := setupStagingWriteBindingApp(t, provider.Scope{Provider: provider.ProviderAWS}, stagingApplyAllStore(&writes))
		stage(t, app)

		result, err := app.StagingApplyAll(true, false)
		require.NoError(t, err)
		assert.Empty(t, result.Conflicts)
		assert.Equal(t, 2, result.EntrySucceeded)
		assert.ElementsMatch(t, []string{"/app/new", "taken"}, writes)
		assert.ElementsMatch(t, []string{"/app/new", "taken"}, lo.Map(result.EntryResults, func(r StagingApplyEntryResult, _ int) string { return r.Name }))

		status, err := app.StagingStatus()
		require.NoError(t, err)
		assert.Empty(t, status.Param)
		assert.Empty(t, status.Secret)
	})

	t.Run("a store read failure is an error", func(t *testing.T) {
		var writes []string

		app := setupStagingWriteBindingApp(t, provider.Scope{Provider: provider.ProviderAWS}, stagingApplyAllStore(&writes))
		mockStore := testutil.NewMockStore()
		mockStore.ListEntriesErr = errors.New("list boom")
		app.stagingStore = mockStore

		result, err := app.StagingApplyAll(false, false)
		require.ErrorContains(t, err, "list boom")
		assert.Nil(t, result)
	})

	t.Run("a per-entry failure returns the populated result", func(t *testing.T) {
		var writes []string

		store := stagingApplyAllStore(&writes)
		store.CreateFunc = func(context.Context, string, string, domain.ValueType, string, ...provider.WriteOption) (domain.Version, error) {
			return domain.Version{}, errors.New("create boom")
		}
		app := setupStagingWriteBindingApp(t, provider.Scope{Provider: provider.ProviderAWS}, store)
		stage(t, app)

		result, err := app.StagingApplyAll(true, false)
		require.NoError(t, err)
		assert.Equal(t, 2, result.EntryFailed)
		require.Len(t, result.EntryResults, 2)
		assert.Contains(t, result.EntryResults[0].Error, "create boom")
	})

	t.Run("a service with nothing staged builds no client", func(t *testing.T) {
		var writes []string

		store := stagingApplyAllStore(&writes)
		app := setupStagingWriteBindingApp(t, provider.Scope{Provider: provider.ProviderAWS}, store)
		require.NoError(t, app.stagingStore.StageEntry(app.ctx, staging.ServiceParam, staging.EntryKey{Name: "/app/new"}, staging.Entry{
			Operation: staging.OperationCreate,
			Value:     lo.ToPtr("p"),
		}))

		// Only the param service may resolve a provider store.
		registry = provider.NewRegistry()
		registry.Register(provider.ProviderAWS, stagingKindOnlyFactory{kind: provider.KindParam, store: store})

		result, err := app.StagingApplyAll(false, false)
		require.NoError(t, err)
		assert.Equal(t, 1, result.EntrySucceeded)
		assert.Equal(t, []string{"/app/new"}, writes)
	})

	t.Run("a service the scope does not configure is skipped", func(t *testing.T) {
		var writes []string

		// Azure with only a Key Vault: App Configuration is not configured.
		app := setupStagingWriteBindingApp(t, provider.Scope{Provider: provider.ProviderAzure, VaultName: "v"}, stagingApplyAllStore(&writes))
		require.NoError(t, app.stagingStore.StageEntry(app.ctx, staging.ServiceSecret, staging.EntryKey{Name: "fresh"}, staging.Entry{
			Operation: staging.OperationCreate,
			Value:     lo.ToPtr("s"),
		}))

		result, err := app.StagingApplyAll(false, false)
		require.NoError(t, err)
		assert.Equal(t, 1, result.EntrySucceeded)
		assert.Equal(t, []string{"fresh"}, writes)
	})
}

// stagingKindOnlyFactory serves store for one service kind and fails for any other.
type stagingKindOnlyFactory struct {
	kind  provider.Kind
	store provider.Store
}

func (f stagingKindOnlyFactory) Store(_ context.Context, _ provider.Scope, kind provider.Kind) (provider.Store, error) {
	if kind != f.kind {
		return nil, errors.New("client init failed")
	}

	return f.store, nil
}

// TestApp_StagingEdit_ShownBase covers #1133: a write made while the edit form is
// open is a conflict, and the time survives the trip through the frontend.
//
//nolint:paralleltest // overrides the package-global registry.
func TestApp_StagingEdit_ShownBase(t *testing.T) {
	shownAt := time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.UTC)

	for _, service := range []string{"param", "secret"} {
		t.Run(service, func(t *testing.T) {
			modified := shownAt
			app := setupStagingWriteBindingApp(t, provider.Scope{Provider: provider.ProviderAWS}, &providermock.Store{
				ResolveFunc: func(context.Context, string, string) (provider.VersionRef, error) { return provider.VersionRef{}, nil },
				GetFunc: func(_ context.Context, name string, _ provider.VersionRef) (*domain.Entry, error) {
					return &domain.Entry{Name: name, Value: "A", Modified: lo.ToPtr(modified)}, nil
				},
			})

			var base string

			if service == "param" {
				shown, err := app.ParamShow("item", "")
				require.NoError(t, err)

				base = shown.BaseModifiedAt
			} else {
				shown, err := app.SecretShow("item")
				require.NoError(t, err)

				base = shown.BaseModifiedAt
			}

			modified = modified.Add(time.Nanosecond)

			_, err := app.StagingEdit(service, "item", "mine", "", base, "", "")
			require.NoError(t, err)

			result, err := app.StagingApply(service, false, false)
			require.NoError(t, err)
			assert.Equal(t, []string{"item"}, result.Conflicts)
		})
	}

	t.Run("invalid time", func(t *testing.T) {
		app := setupStagingWriteBindingApp(t, provider.Scope{Provider: provider.ProviderAWS}, stagingExistingParamStore())

		_, err := app.StagingEdit("param", "item", "mine", "", "yesterday", "", "")
		require.ErrorContains(t, err, "invalid base modified time")
	})
}

// TestApp_StagingMetadata guards #1151: the form's type and description are staged,
// and the review shows what they change.
func TestApp_StagingMetadata(t *testing.T) {
	t.Parallel()

	app := setupStagingWriteBindingApp(t, provider.Scope{Provider: provider.ProviderAWS}, &providermock.Store{
		GetFunc: func(context.Context, string, provider.VersionRef) (*domain.Entry, error) {
			return &domain.Entry{Name: "/app/config", Value: "v", Type: domain.ValueTypePlaintext, Description: "old"}, nil
		},
	})

	_, err := app.StagingEdit("param", "/app/config", "v", "", "", "SecureString", "new")
	require.NoError(t, err)

	diff, err := app.StagingDiff("param", "")
	require.NoError(t, err)
	require.Len(t, diff.Entries, 1)
	assert.Equal(t, []StagingMetadataChange{
		{Name: "Type", From: "String", To: "SecureString"}, {Name: "Description", From: "old", To: "new"},
	}, diff.Entries[0].Changes)
	assert.True(t, diff.Entries[0].Secret, "the staged value is a secret already")
}

// TestApp_DropTags pins that each binding that writes a new Key Vault version keeps
// the tags unless it is told to drop them (#1180).
//
//nolint:paralleltest // overrides the package-global registry.
func TestApp_DropTags(t *testing.T) {
	stage := func(t *testing.T, app *App) {
		t.Helper()

		_, err := app.StagingEdit("secret", "s", "new", "", "", "", "")
		require.NoError(t, err)
	}

	for name, write := range map[string]func(t *testing.T, app *App, dropTags bool){
		"SecretUpdate": func(t *testing.T, app *App, dropTags bool) {
			t.Helper()

			_, err := app.SecretUpdate("s", "new", "", dropTags)
			require.NoError(t, err)
		},
		"StagingApply": func(t *testing.T, app *App, dropTags bool) {
			t.Helper()
			stage(t, app)

			result, err := app.StagingApply("secret", false, dropTags)
			require.NoError(t, err)
			assert.Equal(t, 1, result.EntrySucceeded)
		},
		"StagingApplyAll": func(t *testing.T, app *App, dropTags bool) {
			t.Helper()
			stage(t, app)

			result, err := app.StagingApplyAll(false, dropTags)
			require.NoError(t, err)
			assert.Equal(t, 1, result.EntrySucceeded)
		},
	} {
		t.Run(name, func(t *testing.T) {
			var wrote []string

			recording := func(as string) *providermock.Store {
				store := stagingExistingSecretStore()
				store.PutFunc = func(
					context.Context, string, string, domain.ValueType, string, ...provider.WriteOption,
				) (domain.Version, error) {
					wrote = append(wrote, as)

					return domain.Version{ID: "2"}, nil
				}

				return store
			}

			scope := provider.Scope{Provider: provider.ProviderAzure, VaultName: "my-vault"}
			app := setupStagingWriteBindingApp(t, scope, &providermock.TagCarrier{
				Store: recording("kept"), Dropping: recording("dropped"),
			})

			write(t, app, false)
			write(t, app, true)
			assert.Equal(t, []string{"kept", "dropped"}, wrote)
		})
	}
}
