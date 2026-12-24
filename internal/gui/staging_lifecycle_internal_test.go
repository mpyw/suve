//go:build production || dev

// The staging bindings against the formal specification.
//declscope:namespace staging

package gui

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/mpyw/suve/internal/provider"
	"github.com/mpyw/suve/internal/staging"
	"github.com/mpyw/suve/internal/usecase/staging/lifecycletest"
)

// TestLifecycle_MatchesSpec replays the formal specification on the bindings that
// the GUI's screens call.
//
//nolint:paralleltest // swaps the package-global registry
func TestLifecycle_MatchesSpec(t *testing.T) {
	azure := provider.Scope{Provider: provider.ProviderAzure, VaultName: "vault", StoreName: "store"}

	for name, tt := range map[string]struct {
		scope   provider.Scope
		service staging.Service
		// together: "Apply All" instead of the apply of one service.
		together bool
	}{
		"AWS param":            {scope: provider.Scope{Provider: provider.ProviderAWS}, service: staging.ServiceParam},
		"AWS param, apply all": {scope: provider.Scope{Provider: provider.ProviderAWS}, service: staging.ServiceParam, together: true},
		"AWS secret":           {scope: provider.Scope{Provider: provider.ProviderAWS}, service: staging.ServiceSecret},
		"Google Cloud secret": {
			scope:   provider.Scope{Provider: provider.ProviderGoogleCloud, ProjectID: "project"},
			service: staging.ServiceSecret,
		},
		"Azure secret": {scope: azure, service: staging.ServiceSecret},
		"Azure param":  {scope: azure, service: staging.ServiceParam},
	} {
		t.Run(name, func(t *testing.T) {
			lifecycletest.Run(t, lifecycletest.Variant{
				Provider: tt.scope.Provider,
				Service:  tt.service,
				Skip: func(state map[string]string, command string) bool {
					isParam, exists := tt.service == staging.ServiceParam, state["remote"] != "none"

					switch command {
					case "restore":
						return true // The GUI cannot stage an old version
					case "directCreate":
						return isParam && exists // It updates the parameter
					default:
						return false
					}
				},
				New: func(t *testing.T, world *lifecycletest.World) lifecycletest.Frontend {
					t.Helper()

					app := setupStagingWriteBindingApp(t, tt.scope, world.Provider())
					app.stagingStore = world.Store

					return stagingLifecycleGUI{App: app, world: world, service: string(tt.service), together: tt.together}
				},
			})
		})
	}
}

// stagingLifecycleGUI runs the commands on the bindings.
type stagingLifecycleGUI struct {
	*App

	world    *lifecycletest.World
	service  string
	together bool
}

func (f stagingLifecycleGUI) Do(_ context.Context, command, value string) error {
	const (
		name = lifecycletest.Name
		tag  = lifecycletest.TagKey
	)

	isParam := f.service == string(staging.ServiceParam)

	var err error

	switch {
	case command == "add":
		_, err = f.StagingAdd(f.service, name, value, "", "", "")
	case command == "edit":
		shown := ""
		if modified := f.world.Shown(); modified != nil {
			shown = modified.Format(time.RFC3339Nano)
		}

		_, err = f.StagingEdit(f.service, name, value, "", shown, "", "")
	case command == "delete":
		_, err = f.StagingDelete(f.service, name, false, lifecycletest.Recovery, "")
	case command == "tagSet":
		_, err = f.StagingAddTag(f.service, name, tag, lifecycletest.TagValue, "")
	case command == "untag":
		_, err = f.StagingRemoveTag(f.service, name, tag, "")
	case command == "cancelAddTag":
		_, err = f.StagingCancelAddTag(f.service, name, tag, "")
	case command == "cancelRemoveTag":
		_, err = f.StagingCancelRemoveTag(f.service, name, tag, "")
	case command == "reset":
		_, err = f.StagingUnstage(f.service, name, "")
	case command == "resetAll":
		_, err = f.StagingReset(f.service)
	case command == "diff":
		_, err = f.StagingDiff(f.service, "")
	case command == "directTag" && isParam:
		err = f.ParamAddTag(name, tag, "direct", "")
	case command == "directTag":
		err = f.SecretAddTag(name, tag, "direct")
	case command == "directCreate" && isParam:
		_, err = f.ParamSet(name, value, "", "", "")
	case command == "directUpdate" && isParam:
		_, err = f.ParamUpdate(name, value, "", "", "")
	case command == "directCreate":
		_, err = f.SecretCreate(name, value, "")
	case command == "directUpdate":
		_, err = f.SecretUpdate(name, value, "", false)
	case command == "directDelete" && isParam:
		_, err = f.ParamDelete(name, "")
	case command == "directDelete":
		_, err = f.SecretDelete(name, false)
	default:
		panic(fmt.Sprintf("the spec has an action %q that this test does not know", command))
	}

	return err
}

func (f stagingLifecycleGUI) Apply(_ context.Context, force bool) (lifecycletest.Applied, error) {
	apply := func() (*StagingApplyResult, error) { return f.StagingApply(f.service, force, false) }
	if f.together {
		apply = func() (*StagingApplyResult, error) { return f.StagingApplyAll(force, false) }
	}

	result, err := apply()
	if err != nil {
		return lifecycletest.Applied{}, err
	}

	return lifecycletest.Applied{
		Conflicts: len(result.Conflicts), EntryFailed: result.EntryFailed, TagFailed: result.TagFailed,
	}, nil
}
