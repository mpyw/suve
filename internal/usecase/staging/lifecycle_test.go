package staging_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/samber/lo"

	"github.com/mpyw/suve/internal/maputil"
	"github.com/mpyw/suve/internal/provider"
	"github.com/mpyw/suve/internal/staging"
	"github.com/mpyw/suve/internal/staging/binding"
	"github.com/mpyw/suve/internal/usecase/param"
	"github.com/mpyw/suve/internal/usecase/secret"
	usecase "github.com/mpyw/suve/internal/usecase/staging"
	"github.com/mpyw/suve/internal/usecase/staging/lifecycletest"
	"github.com/mpyw/suve/internal/usecase/tagging"
)

// lifecycleApply is the apply use case of one entry point.
type lifecycleApply func(context.Context, *usecase.ApplyUseCase, bool) (lifecycletest.Applied, error)

// TestLifecycle_MatchesSpec replays the formal specification on the use cases.
func TestLifecycle_MatchesSpec(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		provider provider.Provider
		service  staging.Service
		apply    lifecycleApply
		skip     func(map[string]string, string) bool
	}{
		"AWS param": {provider: provider.ProviderAWS, service: staging.ServiceParam, apply: lifecycleApplyService},
		"AWS param, by name": {
			provider: provider.ProviderAWS, service: staging.ServiceParam, apply: lifecycleApplyName,
			// It refuses an item that is not staged.
			skip: func(state map[string]string, command string) bool {
				return command == "apply" && state["entry"] == "NotStaged" && state["tag"] == "NoTag"
			},
		},
		"AWS param, all services": {
			provider: provider.ProviderAWS, service: staging.ServiceParam, apply: lifecycleApplyAll,
		},
		"AWS secret": {provider: provider.ProviderAWS, service: staging.ServiceSecret, apply: lifecycleApplyService},
		"Google Cloud secret": {
			provider: provider.ProviderGoogleCloud, service: staging.ServiceSecret, apply: lifecycleApplyService,
		},
		"Azure secret": {provider: provider.ProviderAzure, service: staging.ServiceSecret, apply: lifecycleApplyService},
		"Azure param":  {provider: provider.ProviderAzure, service: staging.ServiceParam, apply: lifecycleApplyService},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			lifecycletest.Run(t, lifecycletest.Variant{
				Provider: tt.provider,
				Service:  tt.service,
				Skip:     tt.skip,
				New: func(t *testing.T, world *lifecycletest.World) lifecycletest.Frontend {
					t.Helper()

					b := lo.Must(binding.Lookup(tt.provider, provider.Kind(tt.service)))

					return lifecycleUseCases{
						World: world, service: tt.service, strategy: b.Strategy(world.Provider()), apply: tt.apply,
					}
				},
			})
		})
	}
}

// lifecycleUseCases runs the commands on the use cases, as the CLI does.
type lifecycleUseCases struct {
	*lifecycletest.World

	service  staging.Service
	strategy staging.FullStrategy
	apply    lifecycleApply
}

func (u lifecycleUseCases) Do(ctx context.Context, command, value string) error {
	key := staging.EntryKey{Name: lifecycletest.Name}
	reset := &usecase.ResetUseCase{Parser: u.strategy, Fetcher: u.strategy, Store: u.Store}
	tag := &usecase.TagUseCase{Strategy: u.strategy, Store: u.Store}
	unstage := &usecase.UnstageUseCase{Service: u.service, Store: u.Store}

	var err error

	switch command {
	case "add":
		_, err = (&usecase.AddUseCase{Strategy: u.strategy, Store: u.Store}).
			Execute(ctx, usecase.AddInput{Key: key, Value: value})
	case "edit":
		_, err = (&usecase.EditUseCase{Strategy: u.strategy, Store: u.Store}).
			Execute(ctx, usecase.EditInput{Key: key, Value: value})
	case "delete":
		_, err = (&usecase.DeleteUseCase{Strategy: u.strategy, Store: u.Store}).
			Execute(ctx, usecase.DeleteInput{Key: key, RecoveryWindow: lifecycletest.Recovery})
	case "reset":
		_, err = reset.Execute(ctx, usecase.ResetInput{Spec: lifecycletest.Name})
	case "restore":
		_, err = reset.Execute(ctx, usecase.ResetInput{Spec: lifecycletest.Name + lifecycletest.Version + value})
	case "resetAll":
		_, err = reset.Execute(ctx, usecase.ResetInput{All: true})
	case "tagSet":
		_, err = tag.Tag(ctx, usecase.TagInput{Key: key, Tags: map[string]string{lifecycletest.TagKey: lifecycletest.TagValue}})
	case "untag":
		_, err = tag.Untag(ctx, usecase.UntagInput{Key: key, TagKeys: maputil.NewSet(lifecycletest.TagKey)})
	case "cancelAddTag":
		err = unstage.CancelAddTag(ctx, key, lifecycletest.TagKey)
	case "cancelRemoveTag":
		err = unstage.CancelRemoveTag(ctx, key, lifecycletest.TagKey)
	case "diff":
		_, err = (&usecase.DiffUseCase{Strategy: u.strategy, Store: u.Store}).Execute(ctx, usecase.DiffInput{})
	default:
		err = u.direct(ctx, command, value)
	}

	return err
}

// direct runs a command that skips staging.
func (u lifecycleUseCases) direct(ctx context.Context, command, value string) error {
	const name = lifecycletest.Name

	store := u.Provider()
	isParam := u.service == staging.ServiceParam

	var err error

	switch {
	case command == "directTag":
		err = (&tagging.UseCase{Tagger: store}).
			Execute(ctx, tagging.Input{Name: name, Add: map[string]string{lifecycletest.TagKey: "direct"}})
	case command == "directCreate" && isParam:
		_, err = (&param.CreateUseCase{Writer: store}).Execute(ctx, param.CreateInput{Name: name, Value: value})
	case command == "directCreate":
		_, err = (&secret.CreateUseCase{Writer: store}).Execute(ctx, secret.CreateInput{Name: name, Value: value})
	case command == "directUpdate" && isParam:
		_, err = (&param.UpdateUseCase{Store: store}).Execute(ctx, param.UpdateInput{Name: name, Value: value})
	case command == "directUpdate":
		_, err = (&secret.UpdateUseCase{Store: store}).Execute(ctx, secret.UpdateInput{Name: name, Value: value})
	case command == "directDelete" && isParam:
		_, err = (&param.DeleteUseCase{Store: store}).Execute(ctx, param.DeleteInput{Name: name})
	case command == "directDelete":
		_, err = (&secret.DeleteUseCase{Store: store}).Execute(ctx, secret.DeleteInput{Name: name})
	default:
		panic(fmt.Sprintf("the spec has an action %q that this test does not know", command))
	}

	return err
}

func (u lifecycleUseCases) Apply(ctx context.Context, force bool) (lifecycletest.Applied, error) {
	applied, err := u.apply(ctx, &usecase.ApplyUseCase{Strategy: u.strategy, Store: u.Store}, force)

	failed := applied.Conflicts+applied.EntryFailed+applied.TagFailed > 0
	if failed && err == nil {
		panic("apply reported a failure without an error")
	}

	return applied, lo.Ternary(failed, nil, err)
}

func lifecycleApplyService(ctx context.Context, uc *usecase.ApplyUseCase, force bool) (lifecycletest.Applied, error) {
	return lifecycleApplyInput(ctx, uc, usecase.ApplyInput{IgnoreConflicts: force})
}

func lifecycleApplyName(ctx context.Context, uc *usecase.ApplyUseCase, force bool) (lifecycletest.Applied, error) {
	return lifecycleApplyInput(ctx, uc, usecase.ApplyInput{Name: lifecycletest.Name, IgnoreConflicts: force})
}

func lifecycleApplyInput(ctx context.Context, uc *usecase.ApplyUseCase, input usecase.ApplyInput) (lifecycletest.Applied, error) {
	out, err := uc.Execute(ctx, input)
	if out == nil {
		return lifecycletest.Applied{}, err
	}

	return lifecycletest.Applied{Conflicts: len(out.Conflicts), EntryFailed: out.EntryFailed, TagFailed: out.TagFailed}, err
}

func lifecycleApplyAll(ctx context.Context, uc *usecase.ApplyUseCase, force bool) (lifecycletest.Applied, error) {
	out, err := (&usecase.GlobalApplyUseCase{Services: []*usecase.ApplyUseCase{uc}}).
		Execute(ctx, usecase.GlobalApplyInput{IgnoreConflicts: force})
	if out == nil {
		return lifecycletest.Applied{}, err
	}

	return lifecycletest.Applied{
		Conflicts:   len(out.Conflicts),
		EntryFailed: lo.SumBy(out.Services, func(o *usecase.ApplyOutput) int { return o.EntryFailed }),
		TagFailed:   lo.SumBy(out.Services, func(o *usecase.ApplyOutput) int { return o.TagFailed }),
	}, err
}
