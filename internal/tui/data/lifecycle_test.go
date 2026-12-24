package data_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/samber/lo"

	"github.com/mpyw/suve/internal/capability"
	"github.com/mpyw/suve/internal/provider"
	"github.com/mpyw/suve/internal/staging"
	"github.com/mpyw/suve/internal/staging/binding"
	"github.com/mpyw/suve/internal/staging/store"
	"github.com/mpyw/suve/internal/tui/data"
	"github.com/mpyw/suve/internal/usecase/staging/lifecycletest"
)

// TestLifecycle_MatchesSpec replays the formal specification on what the pages
// and dialogs of the TUI call.
func TestLifecycle_MatchesSpec(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		provider provider.Provider
		service  staging.Service
		// together: the apply of several services.
		together bool
	}{
		"AWS param":           {provider: provider.ProviderAWS, service: staging.ServiceParam},
		"AWS param, together": {provider: provider.ProviderAWS, service: staging.ServiceParam, together: true},
		"AWS secret":          {provider: provider.ProviderAWS, service: staging.ServiceSecret},
		"Google Cloud secret": {provider: provider.ProviderGoogleCloud, service: staging.ServiceSecret},
		"Azure secret":        {provider: provider.ProviderAzure, service: staging.ServiceSecret},
		"Azure param":         {provider: provider.ProviderAzure, service: staging.ServiceParam},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			lifecycletest.Run(t, lifecycletest.Variant{
				Provider: tt.provider,
				Service:  tt.service,
				Skip: func(state map[string]string, command string) bool {
					// The TUI cannot stage an old version, and creates a parameter that
					// exists by updating it.
					return command == "restore" ||
						command == "directCreate" && tt.service == staging.ServiceParam && state["remote"] != "none"
				},
				New: func(t *testing.T, world *lifecycletest.World) lifecycletest.Frontend {
					t.Helper()

					return lifecycleNewTUI(world, tt.provider, tt.service, tt.together)
				},
			})
		})
	}
}

// lifecycleTUI runs the commands on the services behind the screens.
type lifecycleTUI struct {
	world   *lifecycletest.World
	mutator data.Mutator
	staging data.StagingService
	targets []data.StagingService
}

func lifecycleNewTUI(world *lifecycletest.World, p provider.Provider, service staging.Service, together bool) lifecycleTUI {
	b := lo.Must(binding.Lookup(p, provider.Kind(service)))
	svcCap, _ := capability.Service(p, string(service))
	strategy := func(s provider.Store) (staging.FullStrategy, error) { return b.Strategy(s), nil }
	staged := func() (store.ReadWriteOperator, error) { return world.Store, nil }

	mutator := data.NewSecretMutator(svcCap, world.Provider(), strategy, staged)
	if service == staging.ServiceParam {
		remote := func(context.Context, string) (provider.Store, error) { return world.Provider(), nil }
		mutator = data.NewParamMutator(svcCap, remote, strategy, staged)
	}

	page := data.NewStagingService(svcCap, "service", func(context.Context, bool) (data.StagingResources, error) {
		res := data.StagingResources{Store: world.Store, Strategy: b.Strategy(world.Provider())}
		if svcCap.HasNamespaces {
			res.StrategyFor = func(string) (staging.FullStrategy, error) { return b.Strategy(world.Provider()), nil }
		}

		return res, nil
	})
	targets := []data.StagingService{page}

	if together {
		// Nothing is ever staged for the other service.
		other := lo.Must(binding.Lookup(p, provider.KindSecret))
		otherCap, _ := capability.Service(p, string(staging.ServiceSecret))
		targets = append(targets, data.NewStagingService(otherCap, "other", func(context.Context, bool) (data.StagingResources, error) {
			return data.StagingResources{Store: world.Store, Strategy: other.Strategy(world.Provider())}, nil
		}))
	}

	return lifecycleTUI{world: world, mutator: mutator, staging: page, targets: targets}
}

func (f lifecycleTUI) Do(ctx context.Context, command, value string) error {
	const tag = lifecycletest.TagKey

	key := data.StagedKey{Name: lifecycletest.Name}

	var err error

	switch command {
	case "add", "directCreate":
		_, err = f.mutator.Create(ctx, key, value, "", "", command == "add")
	case "edit", "directUpdate":
		_, err = f.mutator.Update(ctx, key, value, "", "", f.world.Shown(), command == "edit", false)
	case "delete", "directDelete":
		_, err = f.mutator.Delete(ctx, key, false, lifecycletest.Recovery, command == "delete")
	case "tagSet":
		_, err = f.mutator.AddTag(ctx, key, tag, lifecycletest.TagValue, true)
	case "directTag":
		_, err = f.mutator.AddTag(ctx, key, tag, "direct", false)
	case "untag":
		_, err = f.mutator.RemoveTag(ctx, key, tag, true)
	case "cancelAddTag":
		err = f.staging.CancelAddTag(ctx, key, tag)
	case "cancelRemoveTag":
		err = f.staging.CancelRemoveTag(ctx, key, tag)
	case "reset":
		err = f.staging.Unstage(ctx, key)
	case "resetAll":
		_, err = f.staging.Reset(ctx)
	case "diff":
		_, err = f.staging.Review(ctx)
	default:
		panic(fmt.Sprintf("the spec has an action %q that this test does not know", command))
	}

	return err
}

func (f lifecycleTUI) Apply(ctx context.Context, force bool) (lifecycletest.Applied, error) {
	results, err := data.StagingApplyAll(ctx, f.targets, data.StagingApplyOptions{IgnoreConflicts: force})

	var applied lifecycletest.Applied

	for _, result := range results {
		applied.Conflicts += len(result.Conflicts)
		applied.EntryFailed += lo.CountBy(result.Entries, func(r data.ApplyEntryResult) bool { return r.Error != "" })
		applied.TagFailed += lo.CountBy(result.Tags, func(r data.ApplyTagResult) bool { return r.Error != "" })
	}

	return applied, err
}
