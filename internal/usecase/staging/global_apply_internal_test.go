// The all-service apply tests belong with the apply use case.
//declscope:namespace apply

package staging

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mpyw/suve/internal/staging"
	"github.com/mpyw/suve/internal/staging/store/testutil"
)

// newGlobalApplySecretStrategy is a secret-service apply strategy.
func newGlobalApplySecretStrategy() *doublesMockApplyStrategy {
	s := doublesNewMockApplyStrategy()
	s.doublesMockServiceStrategy = doublesNewSecretStrategy()

	return s
}

// TestGlobalApplyUseCase_ConflictBlocksEveryService verifies a conflict in one
// service rejects the whole apply: nothing is applied in any service.
func TestGlobalApplyUseCase_ConflictBlocksEveryService(t *testing.T) {
	t.Parallel()

	base := time.Now().Add(-time.Hour)
	store := testutil.NewMockStore()
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
		Operation: staging.OperationUpdate, Value: new("v"), StagedAt: time.Now(),
	}))
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceSecret, staging.EntryKey{Name: "my-secret"}, staging.Entry{
		Operation: staging.OperationUpdate, Value: new("s"), StagedAt: time.Now(), BaseModifiedAt: &base,
	}))

	uc := &GlobalApplyUseCase{Services: []*ApplyUseCase{
		{Strategy: doublesNewMockApplyStrategy(), Store: store},
		{Strategy: newGlobalApplySecretStrategy(), Store: store},
	}}

	output, err := uc.Execute(t.Context(), GlobalApplyInput{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "apply rejected: 1 conflict(s) detected")
	assert.Equal(t, []GlobalApplyConflict{
		{ServiceName: "Secrets Manager", ApplyConflict: ApplyConflict{Key: staging.EntryKey{Name: "my-secret"}}},
	}, output.Conflicts)
	assert.Empty(t, output.Services)

	// The conflict-free param stays staged too.
	_, err = store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"})
	require.NoError(t, err)
}

// TestGlobalApplyUseCase_SkipsEmptyServicesAndCounts verifies services with
// nothing staged produce no output, and failures are counted across services.
func TestGlobalApplyUseCase_SkipsEmptyServicesAndCounts(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/ok"}, staging.Entry{
		Operation: staging.OperationCreate, Value: new("v"), StagedAt: time.Now(),
	}))
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/bad"}, staging.Entry{
		Operation: staging.OperationCreate, Value: new("v"), StagedAt: time.Now(),
	}))

	param := doublesNewMockApplyStrategy()
	param.lastModified["/ok"] = time.Time{}
	param.lastModified["/bad"] = time.Time{}
	param.applyErrors["/bad"] = errors.New("denied")

	uc := &GlobalApplyUseCase{Services: []*ApplyUseCase{
		{Strategy: param, Store: store},
		{Strategy: newGlobalApplySecretStrategy(), Store: store},
	}}

	output, err := uc.Execute(t.Context(), GlobalApplyInput{})
	require.EqualError(t, err, "applied 1, failed 1")
	require.Len(t, output.Services, 1, "the secret service had nothing staged")
	assert.Equal(t, "Parameter Store", output.Services[0].ServiceName)
	assert.Equal(t, 1, output.Succeeded)
	assert.Equal(t, 1, output.Failed)
}

// TestGlobalApplyUseCase_ProbeErrorBlocksEveryService covers #989: a conflict
// probe that fails (other than not-found) in one service rejects the whole
// apply with the probe error, and nothing is applied in any service.
func TestGlobalApplyUseCase_ProbeErrorBlocksEveryService(t *testing.T) {
	t.Parallel()

	base := time.Now().Add(-time.Hour)
	store := testutil.NewMockStore()
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: "/app/config"}, staging.Entry{
		Operation: staging.OperationUpdate, Value: new("v"), StagedAt: time.Now(), BaseModifiedAt: &base,
	}))
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceSecret, staging.EntryKey{Name: "my-secret"}, staging.Entry{
		Operation: staging.OperationDelete, StagedAt: time.Now(), BaseModifiedAt: &base,
	}))

	param := doublesNewMockApplyStrategy()
	param.lastModified["/app/config"] = base
	secret := newGlobalApplySecretStrategy()
	secret.fetchModifiedErr = errors.New("ThrottlingException: rate exceeded")

	uc := &GlobalApplyUseCase{Services: []*ApplyUseCase{
		{Strategy: param, Store: store},
		{Strategy: secret, Store: store},
	}}

	output, err := uc.Execute(t.Context(), GlobalApplyInput{})
	require.EqualError(t, err, "apply rejected: conflict check failed (ignore conflicts to skip it): "+
		"Secrets Manager: cannot check my-secret for conflicts: ThrottlingException: rate exceeded")
	assert.Nil(t, output)

	for svc, name := range map[staging.Service]string{staging.ServiceParam: "/app/config", staging.ServiceSecret: "my-secret"} {
		_, err = store.GetEntry(t.Context(), svc, staging.EntryKey{Name: name})
		require.NoError(t, err, "%s must stay staged", name)
	}

	// Ignoring conflicts skips the probe entirely, so the apply goes through.
	output, err = uc.Execute(t.Context(), GlobalApplyInput{IgnoreConflicts: true})
	require.NoError(t, err)
	assert.Equal(t, 2, output.Succeeded)
}

// newGlobalApplyStore stages one value and one tag change in both services.
func newGlobalApplyStore() *testutil.MockStore {
	store := testutil.NewMockStore()
	key := staging.EntryKey{Name: "item"}

	for _, svc := range []staging.Service{staging.ServiceParam, staging.ServiceSecret} {
		store.AddEntry(svc, key, staging.Entry{Operation: staging.OperationUpdate, Value: new("v")})
		store.AddTag(svc, key, staging.TagEntry{Add: map[string]string{"env": "dev"}})
	}

	return store
}

// TestGlobalApplyUseCase_CountsEveryService checks the totals over two services
// that both have results of the same kind.
func TestGlobalApplyUseCase_CountsEveryService(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		err               error
		succeeded, failed int
	}{
		"all succeed": {succeeded: 4},
		// The tags of a failed value are held back, which counts as failed too.
		"all fail": {err: errors.New("denied"), failed: 4},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			store := newGlobalApplyStore()
			param, secret := doublesNewMockApplyStrategy(), newGlobalApplySecretStrategy()

			if tt.err != nil {
				param.applyErrors["item"], secret.applyErrors["item"] = tt.err, tt.err
			}

			output, err := (&GlobalApplyUseCase{Services: []*ApplyUseCase{
				{Strategy: param, Store: store}, {Strategy: secret, Store: store},
			}}).Execute(t.Context(), GlobalApplyInput{})
			assert.Equal(t, tt.err != nil, err != nil)
			assert.Equal(t, tt.succeeded, output.Succeeded)
			assert.Equal(t, tt.failed, output.Failed)
		})
	}
}

// TestGlobalApplyUseCase_EmptyFirstService checks that a service with nothing
// staged does not hide the ones after it.
func TestGlobalApplyUseCase_EmptyFirstService(t *testing.T) {
	t.Parallel()

	store := testutil.NewMockStore()
	doublesStageEntry(t, store, staging.ServiceSecret, "item", "v")

	output, err := (&GlobalApplyUseCase{Services: []*ApplyUseCase{
		{Strategy: doublesNewMockApplyStrategy(), Store: store},
		{Strategy: newGlobalApplySecretStrategy(), Store: store},
	}}).Execute(t.Context(), GlobalApplyInput{})
	require.NoError(t, err)
	assert.Equal(t, 1, output.Succeeded)
}

// TestGlobalApplyUseCase_ReportsEveryProbeError checks that the first service whose
// check fails does not hide the next one.
func TestGlobalApplyUseCase_ReportsEveryProbeError(t *testing.T) {
	t.Parallel()

	base := time.Now()
	store := testutil.NewMockStore()

	for _, svc := range []staging.Service{staging.ServiceParam, staging.ServiceSecret} {
		store.AddEntry(svc, staging.EntryKey{Name: "item"}, staging.Entry{
			Operation: staging.OperationUpdate, Value: new("v"), BaseModifiedAt: &base,
		})
	}

	param, secret := doublesNewMockApplyStrategy(), newGlobalApplySecretStrategy()
	param.fetchModifiedErr, secret.fetchModifiedErr = errors.New("param is down"), errors.New("secret is down")

	_, err := (&GlobalApplyUseCase{Services: []*ApplyUseCase{
		{Strategy: param, Store: store}, {Strategy: secret, Store: store},
	}}).Execute(t.Context(), GlobalApplyInput{})
	require.ErrorIs(t, err, param.fetchModifiedErr)
	require.ErrorIs(t, err, secret.fetchModifiedErr)
}
