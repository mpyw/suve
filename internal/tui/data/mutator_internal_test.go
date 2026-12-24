// White-box tests of mutator.go.
//declscope:namespace mutator

package data

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mpyw/suve/internal/capability"
	"github.com/mpyw/suve/internal/domain"
	"github.com/mpyw/suve/internal/provider"
	"github.com/mpyw/suve/internal/provider/providermock"
	"github.com/mpyw/suve/internal/staging"
	"github.com/mpyw/suve/internal/staging/store"
	"github.com/mpyw/suve/internal/staging/store/file"
)

// awsParamCap returns the AWS param capability from the neutral matrix.
//
//declscope:shared // capability fixture shared with stage_test.go
func mutatorAwsParamCap(t *testing.T) capability.ServiceCapability {
	t.Helper()

	for _, pc := range capability.All() {
		if pc.Provider != string(provider.ProviderAWS) {
			continue
		}

		for _, sc := range pc.Services {
			if sc.Service == "param" {
				return sc
			}
		}
	}

	t.Fatal("aws param capability not found")

	return capability.ServiceCapability{}
}

// azureParamCap returns the Azure App Configuration param capability (the
// namespaced param service) from the neutral matrix.
//
//declscope:shared // capability fixture shared with stage_test.go
func mutatorAzureParamCap(t *testing.T) capability.ServiceCapability {
	t.Helper()

	for _, pc := range capability.All() {
		if pc.Provider != string(provider.ProviderAzure) {
			continue
		}

		for _, sc := range pc.Services {
			if sc.Service == "param" {
				return sc
			}
		}
	}

	t.Fatal("azure param capability not found")

	return capability.ServiceCapability{}
}

// TestParamMutator_RejectsFilterNamespace pins the server-side namespace guard on
// the write path: a write whose App Configuration namespace names all/multiple
// namespaces (`*` or a `,` OR-list) is rejected by literalNamespace ->
// namespaces.Literal BEFORE any provider or staging store is resolved, so a
// filter value can never be written as if it were one literal namespace.
//
//nolint:paralleltest // symmetrical with the other mutator tests; no shared state anyway
func TestParamMutator_RejectsFilterNamespace(t *testing.T) {
	ctx := context.Background()

	resolveCalled := false
	mut := NewParamMutator(
		mutatorAzureParamCap(t),
		func(context.Context, string) (provider.Store, error) {
			resolveCalled = true

			return nil, errors.New("store must not be resolved for an invalid namespace")
		},
		func(provider.Store) (staging.FullStrategy, error) {
			return nil, errors.New("strategy must not be built for an invalid namespace")
		},
		func() (store.ReadWriteOperator, error) {
			return nil, errors.New("staging store must not be resolved for an invalid namespace")
		},
	)

	_, err := mut.Create(ctx, StagedKey{Name: "k", Namespace: "*"}, "v", "", "", true)
	require.Error(t, err, "a staged create into * is rejected")
	assert.Contains(t, err.Error(), "all/multiple namespaces")

	_, err = mut.Delete(ctx, StagedKey{Name: "k", Namespace: "dev,prod"}, false, 0, false)
	require.Error(t, err, "an immediate delete across an OR-list is rejected")
	assert.Contains(t, err.Error(), "all/multiple namespaces")

	assert.False(t, resolveCalled, "the namespace guard rejects before any store is resolved")
}

// tempStagingStore configures a temp-home, env-keyed working store (the CI
// SUVE_STAGING_KEY discipline), cached so a single scope never races the
// keychain, and returns the resolver plus the store for read-back assertions.
func mutatorTempStagingStore(t *testing.T) (StagingStoreResolver, store.ReadWriteOperator) {
	t.Helper()

	t.Setenv("HOME", t.TempDir())
	// The all-zero base64 key CI exports; encrypts without touching the keychain.
	t.Setenv("SUVE_STAGING_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")

	scope := provider.AWSScope("123456789012", "ap-northeast-1")

	var (
		once   sync.Once
		cached store.ReadWriteOperator
		cErr   error
	)

	resolve := func() (store.ReadWriteOperator, error) {
		once.Do(func() { cached, cErr = file.NewWorkingStore(scope) })

		return cached, cErr
	}

	st, err := resolve()
	require.NoError(t, err)

	return resolve, st
}

// existingParamName is the one name existingParamStore reports as present.
const mutatorExistingParamName = "/app/EXISTS"

// existingParamStore is a providermock that reports one existing parameter, so
// edit/delete/tag see a resource; Get for any other name is not found.
func mutatorExistingParamStore(value string) *providermock.Store {
	return &providermock.Store{
		GetFunc: func(_ context.Context, got string, _ provider.VersionRef) (*domain.Entry, error) {
			if got == mutatorExistingParamName {
				return &domain.Entry{Name: mutatorExistingParamName, Value: value, Type: domain.ValueTypePlaintext}, nil
			}

			return nil, provider.ErrNotFound
		},
	}
}

// newParamMutator builds a param mutator over the given provider store and the
// temp staging store, using the AWS SSM strategy.
func newParamMutator(t *testing.T, provStore provider.Store) (Mutator, store.ReadWriteOperator) {
	t.Helper()

	resolve, st := mutatorTempStagingStore(t)

	mut := NewParamMutator(
		mutatorAwsParamCap(t),
		func(context.Context, string) (provider.Store, error) { return provStore, nil },
		func(s provider.Store) (staging.FullStrategy, error) { return staging.NewAWSParamStrategy(s), nil },
		resolve,
	)

	return mut, st
}

// TestParamMutator_StagedRoundTrip stages a create, an edit, a delete, and a tag
// through the mutator and asserts each lands in the working staging store.
//
//nolint:paralleltest // sets HOME / SUVE_STAGING_KEY via t.Setenv
func TestParamMutator_StagedRoundTrip(t *testing.T) {
	ctx := context.Background()

	t.Run("create", func(t *testing.T) {
		// A brand-new name: Get is not found, so a staged CREATE is recorded.
		mut, st := newParamMutator(t, &providermock.Store{
			GetFunc: func(context.Context, string, provider.VersionRef) (*domain.Entry, error) {
				return nil, provider.ErrNotFound
			},
		})

		_, err := mut.Create(ctx, StagedKey{Name: "/app/NEW"}, "v1", "String", "", true)
		require.NoError(t, err)

		entry, err := st.GetEntry(ctx, staging.ServiceParam, staging.EntryKey{Name: "/app/NEW"})
		require.NoError(t, err)
		assert.Equal(t, staging.OperationCreate, entry.Operation)
		require.NotNil(t, entry.Value)
		assert.Equal(t, "v1", *entry.Value)
	})

	t.Run("edit", func(t *testing.T) {
		mut, st := newParamMutator(t, mutatorExistingParamStore("old"))

		out, err := mut.Update(ctx, StagedKey{Name: "/app/EXISTS"}, "new", "String", "", nil, true, false)
		require.NoError(t, err)
		assert.False(t, out.Skipped)

		entry, err := st.GetEntry(ctx, staging.ServiceParam, staging.EntryKey{Name: "/app/EXISTS"})
		require.NoError(t, err)
		assert.Equal(t, staging.OperationUpdate, entry.Operation)
	})

	t.Run("edit matching current value is skipped", func(t *testing.T) {
		mut, _ := newParamMutator(t, mutatorExistingParamStore("same"))

		out, err := mut.Update(ctx, StagedKey{Name: "/app/EXISTS"}, "same", "String", "", nil, true, false)
		require.NoError(t, err)
		assert.True(t, out.Skipped, "editing to the live value stages nothing")
	})

	t.Run("delete", func(t *testing.T) {
		mut, st := newParamMutator(t, mutatorExistingParamStore("v"))

		_, err := mut.Delete(ctx, StagedKey{Name: "/app/EXISTS"}, false, 0, true)
		require.NoError(t, err)

		entry, err := st.GetEntry(ctx, staging.ServiceParam, staging.EntryKey{Name: "/app/EXISTS"})
		require.NoError(t, err)
		assert.Equal(t, staging.OperationDelete, entry.Operation)
	})

	t.Run("tag", func(t *testing.T) {
		mut, st := newParamMutator(t, mutatorExistingParamStore("v"))

		_, err := mut.AddTag(ctx, StagedKey{Name: "/app/EXISTS"}, "owner", "team", true)
		require.NoError(t, err)

		tagEntry, err := st.GetTag(ctx, staging.ServiceParam, staging.EntryKey{Name: "/app/EXISTS"})
		require.NoError(t, err)
		assert.Equal(t, "team", tagEntry.Add["owner"])
	})
}

// TestParamMutator_StagedCarriesValueType pins the #664/#680 end-to-end fix: a
// staged SecureString create routed through the TUI param mutator stores the
// SecureString value type in the working staging store AND, on apply through the
// AWS SSM param strategy, writes the parameter as SecureString (domain
// ValueTypeSecret) rather than silently downgrading it to plaintext String.
//
//nolint:paralleltest // sets HOME / SUVE_STAGING_KEY via t.Setenv
func TestParamMutator_StagedCarriesValueType(t *testing.T) {
	ctx := context.Background()

	var (
		appliedType  domain.ValueType
		appliedValue string
	)

	provStore := &providermock.Store{
		GetFunc: func(context.Context, string, provider.VersionRef) (*domain.Entry, error) {
			return nil, provider.ErrNotFound
		},
		CreateFunc: func(
			_ context.Context, _, value string, valueType domain.ValueType, _ string, _ ...provider.WriteOption,
		) (domain.Version, error) {
			appliedValue, appliedType = value, valueType

			return domain.Version{ID: "1"}, nil
		},
	}

	mut, st := newParamMutator(t, provStore)

	// TUI staged create with Type = SecureString.
	_, err := mut.Create(ctx, StagedKey{Name: "/app/SECRET"}, "s3cr3t", "SecureString", "", true)
	require.NoError(t, err)

	// The staged entry carries the SecureString value type end-to-end.
	entry, err := st.GetEntry(ctx, staging.ServiceParam, staging.EntryKey{Name: "/app/SECRET"})
	require.NoError(t, err)
	assert.Equal(t, staging.OperationCreate, entry.Operation)
	assert.Equal(t, domain.ValueTypeSecret, entry.ValueType, "staged create carries the SecureString type")

	// Apply the staged create through the AWS SSM param strategy: the parameter is
	// written as SecureString, not the old hardcoded plaintext String.
	strategy := staging.NewAWSParamStrategy(provStore)
	require.NoError(t, strategy.Apply(ctx, "/app/SECRET", *entry))
	assert.Equal(t, "s3cr3t", appliedValue)
	assert.Equal(t, domain.ValueTypeSecret, appliedType, "apply writes the parameter as SecureString")
}

// TestParamMutator_StagedEditValueType pins the staged-edit value-type rules: an
// explicit type is stored (so a staged edit can change the type), while an empty
// type — passed by the staging-review edit, which cannot seed the current type —
// preserves the existing staged type instead of downgrading it.
//
//nolint:paralleltest // sets HOME / SUVE_STAGING_KEY via t.Setenv
func TestParamMutator_StagedEditValueType(t *testing.T) {
	ctx := context.Background()

	t.Run("explicit type is stored", func(t *testing.T) {
		mut, st := newParamMutator(t, mutatorExistingParamStore("old"))

		_, err := mut.Update(ctx, StagedKey{Name: mutatorExistingParamName}, "new", "SecureString", "", nil, true, false)
		require.NoError(t, err)

		entry, err := st.GetEntry(ctx, staging.ServiceParam, staging.EntryKey{Name: mutatorExistingParamName})
		require.NoError(t, err)
		assert.Equal(t, staging.OperationUpdate, entry.Operation)
		assert.Equal(t, domain.ValueTypeSecret, entry.ValueType, "an explicit staged-edit type is stored")
	})

	t.Run("empty type preserves a staged SecureString create", func(t *testing.T) {
		mut, st := newParamMutator(t, &providermock.Store{
			GetFunc: func(context.Context, string, provider.VersionRef) (*domain.Entry, error) {
				return nil, provider.ErrNotFound
			},
		})

		// Stage a SecureString create, then edit its value with no type (the
		// staging-review edit path passes an empty type): the create's SecureString
		// type must survive rather than downgrade to plaintext.
		_, err := mut.Create(ctx, StagedKey{Name: "/app/NEW"}, "v1", "SecureString", "", true)
		require.NoError(t, err)

		_, err = mut.Update(ctx, StagedKey{Name: "/app/NEW"}, "v2", "", "", nil, true, false)
		require.NoError(t, err)

		entry, err := st.GetEntry(ctx, staging.ServiceParam, staging.EntryKey{Name: "/app/NEW"})
		require.NoError(t, err)
		assert.Equal(t, staging.OperationCreate, entry.Operation, "editing a staged create keeps it a create")
		require.NotNil(t, entry.Value)
		assert.Equal(t, "v2", *entry.Value, "the edit updates the draft value")
		assert.Equal(t, domain.ValueTypeSecret, entry.ValueType, "an empty edit type preserves the staged SecureString")
	})
}

// TestParamMutator_ImmediateRouting asserts an immediate write reaches the
// provider store directly and never touches the staging store.
//
//nolint:paralleltest // sets HOME / SUVE_STAGING_KEY via t.Setenv
func TestParamMutator_ImmediateRouting(t *testing.T) {
	ctx := context.Background()

	var created, deleted bool

	provStore := &providermock.Store{
		CreateFunc: func(context.Context, string, string, domain.ValueType, string, ...provider.WriteOption) (domain.Version, error) {
			created = true

			return domain.Version{ID: "1"}, nil
		},
		DeleteFunc: func(context.Context, string, ...provider.DeleteOption) error {
			deleted = true

			return nil
		},
	}

	mut, st := newParamMutator(t, provStore)

	_, err := mut.Create(ctx, StagedKey{Name: "/app/NEW"}, "v", "String", "", false)
	require.NoError(t, err)
	assert.True(t, created, "immediate create calls the provider directly")

	_, err = mut.Delete(ctx, StagedKey{Name: "/app/NEW"}, false, 0, false)
	require.NoError(t, err)
	assert.True(t, deleted, "immediate delete calls the provider directly")

	// Nothing was staged.
	_, err = st.GetEntry(ctx, staging.ServiceParam, staging.EntryKey{Name: "/app/NEW"})
	require.ErrorIs(t, err, staging.ErrNotStaged)
}

// TestParamMutator_ImmediateCreateUpserts pins the #691 fix: an immediate param
// create is a create-or-update (upsert), matching the GUI (ParamSet) and the CLI
// (`param set`). Creating over an EXISTING param no longer surfaces the raw
// provider.ErrAlreadyExists — it falls back to update and reports the outcome as
// an update so the dialog voices it. A create error that is NOT already-exists is
// still surfaced unchanged (never silently swallowed as an upsert).
//
//nolint:paralleltest // sets HOME / SUVE_STAGING_KEY via t.Setenv (newParamMutator)
func TestParamMutator_ImmediateCreateUpserts(t *testing.T) {
	ctx := context.Background()

	t.Run("create over an existing param falls back to update", func(t *testing.T) {
		var createTried, put bool

		provStore := &providermock.Store{
			CreateFunc: func(context.Context, string, string, domain.ValueType, string, ...provider.WriteOption) (domain.Version, error) {
				createTried = true

				return domain.Version{}, provider.ErrAlreadyExists
			},
			// UpdateUseCase reads the entry before writing; report it as present.
			GetFunc: func(_ context.Context, _ string, _ provider.VersionRef) (*domain.Entry, error) {
				return &domain.Entry{Name: mutatorExistingParamName, Value: "old", Type: domain.ValueTypePlaintext}, nil
			},
			PutFunc: func(context.Context, string, string, domain.ValueType, string, ...provider.WriteOption) (domain.Version, error) {
				put = true

				return domain.Version{ID: "2"}, nil
			},
		}

		mut, _ := newParamMutator(t, provStore)

		out, err := mut.Create(ctx, StagedKey{Name: mutatorExistingParamName}, "new", "String", "", false)
		require.NoError(t, err, "immediate create over an existing param upserts instead of raising already-exists")
		assert.True(t, createTried, "create is attempted first")
		assert.True(t, put, "the already-exists create falls back to update (Put)")
		assert.True(t, out.Updated, "the outcome reports an update so the dialog voices it")
	})

	t.Run("a non-already-exists create error is surfaced unchanged", func(t *testing.T) {
		sentinel := errors.New("provider exploded")

		provStore := &providermock.Store{
			CreateFunc: func(context.Context, string, string, domain.ValueType, string, ...provider.WriteOption) (domain.Version, error) {
				return domain.Version{}, sentinel
			},
		}

		mut, _ := newParamMutator(t, provStore)

		_, err := mut.Create(ctx, StagedKey{Name: "/app/NEW"}, "v", "String", "", false)
		require.ErrorIs(t, err, sentinel, "a non-already-exists error is returned, not treated as an upsert")
	})
}

// TestParamMutator_Capability pins the capability passthrough: the AWS SSM param
// service has neither force-delete nor restore (a dialog hides those controls).
//
//nolint:paralleltest // symmetrical with the other mutator tests
func TestParamMutator_Capability(t *testing.T) {
	mut, _ := newParamMutator(t, &providermock.Store{})

	svcCap := mut.Capability()
	assert.Equal(t, "param", svcCap.Service)
	assert.False(t, svcCap.HasForceDelete, "AWS param has no force-delete")
	assert.False(t, svcCap.HasRestore, "AWS param is not restorable")
}

// TestParamMutator_RemoveTag covers the param remove-tag path both immediately
// (Untag hits the provider) and staged (the removal lands in the staging store
// via the shared stageRemoveTag helper).
//
//nolint:paralleltest // sets HOME / SUVE_STAGING_KEY via t.Setenv
func TestParamMutator_RemoveTag(t *testing.T) {
	ctx := context.Background()

	t.Run("immediate hits the provider", func(t *testing.T) {
		var removed []string

		mut, _ := newParamMutator(t, &providermock.Store{
			UntagFunc: func(_ context.Context, _ string, keys []string) error {
				removed = keys

				return nil
			},
		})

		_, err := mut.RemoveTag(ctx, StagedKey{Name: mutatorExistingParamName}, "owner", false)
		require.NoError(t, err)
		assert.Equal(t, []string{"owner"}, removed, "immediate param remove-tag calls Untag on the provider")
	})

	t.Run("staged lands in the staging store", func(t *testing.T) {
		mut, st := newParamMutator(t, mutatorExistingParamStore("v"))

		_, err := mut.RemoveTag(ctx, StagedKey{Name: mutatorExistingParamName}, "owner", true)
		require.NoError(t, err)

		tagEntry, err := st.GetTag(ctx, staging.ServiceParam, staging.EntryKey{Name: mutatorExistingParamName})
		require.NoError(t, err)
		assert.Contains(t, tagEntry.Remove, "owner", "a staged param untag records the removed key")
	})
}

// TestParamMutator_TagWithoutEffect guards #1149: the screen has to know that
// nothing was staged, or that a staged tag change was taken back.
//
//nolint:paralleltest // sets HOME / SUVE_STAGING_KEY via t.Setenv
func TestParamMutator_TagWithoutEffect(t *testing.T) {
	ctx := context.Background()
	key := StagedKey{Name: mutatorExistingParamName}

	mut, _ := newParamMutator(t, &providermock.Store{
		GetFunc: func(context.Context, string, provider.VersionRef) (*domain.Entry, error) {
			return &domain.Entry{
				Name: mutatorExistingParamName, Value: "v", Tags: []domain.Tag{{Key: "env", Value: "prod"}}, TagsKnown: true,
			}, nil
		},
	})

	for _, step := range []struct {
		name string
		do   func() (WriteOutcome, error)
		want WriteOutcome
	}{
		{"same value", func() (WriteOutcome, error) { return mut.AddTag(ctx, key, "env", "prod", true) }, WriteOutcome{Skipped: true}},
		{"missing key", func() (WriteOutcome, error) { return mut.RemoveTag(ctx, key, "team", true) }, WriteOutcome{Skipped: true}},
		{"other value", func() (WriteOutcome, error) { return mut.AddTag(ctx, key, "env", "dev", true) }, WriteOutcome{}},
		{"back to the value", func() (WriteOutcome, error) { return mut.AddTag(ctx, key, "env", "prod", true) }, WriteOutcome{Unstaged: true}},
		{"new key", func() (WriteOutcome, error) { return mut.AddTag(ctx, key, "team", "a", true) }, WriteOutcome{}},
		{"new key removed", func() (WriteOutcome, error) { return mut.RemoveTag(ctx, key, "team", true) }, WriteOutcome{Unstaged: true}},
	} {
		got, err := step.do()
		require.NoError(t, err, step.name)
		assert.Equal(t, step.want, got, step.name)
	}
}

// TestParamMutator_RestoreUnsupported pins that the param mutator never restores:
// SSM has no soft-delete/restore, so Restore always reports ErrRestoreUnsupported.
//
//nolint:paralleltest // symmetrical with the other mutator tests
func TestParamMutator_RestoreUnsupported(t *testing.T) {
	mut, _ := newParamMutator(t, &providermock.Store{})

	_, err := mut.Restore(context.Background(), mutatorExistingParamName)
	require.ErrorIs(t, err, ErrRestoreUnsupported, "param restore is always unsupported")
}

// TestMutators_StrategyBuildErrorPropagates pins that a staged write fails with
// the builder's error (e.g. an unknown provider) instead of proceeding.
//
//nolint:paralleltest // sets HOME / SUVE_STAGING_KEY via t.Setenv
func TestMutators_StrategyBuildErrorPropagates(t *testing.T) {
	ctx := context.Background()
	errBuild := errors.New("no staging strategy for provider")
	var failBuild StrategyBuilder = func(provider.Store) (staging.FullStrategy, error) {
		return nil, errBuild
	}
	notFound := &providermock.Store{
		GetFunc: func(context.Context, string, provider.VersionRef) (*domain.Entry, error) {
			return nil, provider.ErrNotFound
		},
	}

	t.Run("param", func(t *testing.T) {
		resolve, _ := mutatorTempStagingStore(t)
		mut := NewParamMutator(mutatorAwsParamCap(t),
			func(context.Context, string) (provider.Store, error) { return notFound, nil },
			failBuild, resolve)

		_, err := mut.Create(ctx, StagedKey{Name: "/app/NEW"}, "v1", "String", "", true)
		require.ErrorIs(t, err, errBuild)
	})

	t.Run("secret", func(t *testing.T) {
		resolve, _ := mutatorTempStagingStore(t)
		mut := NewSecretMutator(mutatorAwsSecretCap(t), notFound, failBuild, resolve)

		_, err := mut.Create(ctx, StagedKey{Name: "app/NEW"}, "v1", "", "", true)
		require.ErrorIs(t, err, errBuild)
	})
}

// TestMutator_UpdateTakesShownBase covers #1133: a staged update keeps the
// modified time of the detail the user edited, not the one at the time it is staged.
//
//nolint:paralleltest // mutatorTempStagingStore sets environment variables.
func TestMutator_UpdateTakesShownBase(t *testing.T) {
	shownAt := time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.UTC)

	tests := map[string]struct {
		service staging.Service
		source  func(*testing.T, provider.Store) Source
		mutator func(*testing.T, provider.Store) (Mutator, store.ReadWriteOperator)
	}{
		"param": {
			service: staging.ServiceParam,
			source: func(t *testing.T, s provider.Store) Source {
				t.Helper()

				return NewParamSource(mutatorAwsParamCap(t), func(context.Context, string) (provider.Store, error) { return s, nil })
			},
			mutator: newParamMutator,
		},
		"secret": {
			service: staging.ServiceSecret,
			source: func(t *testing.T, s provider.Store) Source {
				t.Helper()

				return NewSecretSource(mutatorAwsSecretCap(t), s)
			},
			mutator: newSecretMutator,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			modified := shownAt
			remote := &providermock.Store{
				ResolveFunc: func(context.Context, string, string) (provider.VersionRef, error) { return provider.VersionRef{}, nil },
				GetFunc: func(_ context.Context, name string, _ provider.VersionRef) (*domain.Entry, error) {
					at := modified

					return &domain.Entry{Name: name, Value: "A", Modified: &at}, nil
				},
			}

			detail, err := tt.source(t, remote).Show(t.Context(), "item", "")
			require.NoError(t, err)

			modified = modified.Add(time.Nanosecond)

			mut, st := tt.mutator(t, remote)
			_, err = mut.Update(t.Context(), StagedKey{Name: "item"}, "mine", "", "", detail.Modified, true, false)
			require.NoError(t, err)

			entry, err := st.GetEntry(t.Context(), tt.service, staging.EntryKey{Name: "item"})
			require.NoError(t, err)
			require.NotNil(t, entry.BaseModifiedAt)
			assert.True(t, shownAt.Equal(*entry.BaseModifiedAt), entry.BaseModifiedAt)
		})
	}
}
