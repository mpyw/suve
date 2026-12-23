package staging_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/mpyw/suve/internal/domain"
	"github.com/mpyw/suve/internal/maputil"
	"github.com/mpyw/suve/internal/provider"
	"github.com/mpyw/suve/internal/provider/providermock"
	"github.com/mpyw/suve/internal/staging"
	"github.com/mpyw/suve/internal/staging/store/testutil"
	"github.com/mpyw/suve/internal/usecase/param"
	"github.com/mpyw/suve/internal/usecase/secret"
	usecase "github.com/mpyw/suve/internal/usecase/staging"
	"github.com/mpyw/suve/internal/usecase/tagging"
)

const (
	lifecycleTable = "../../../spec/design/staging.tsv"
	lifecycleName  = "/app/item"
	lifecycleTag   = "env"
	// lifecycleVersion comes before a value in the version that holds it.
	lifecycleVersion = "#1"
	// lifecycleRecovery is a valid recovery window, which only Secrets Manager uses.
	lifecycleRecovery = 30
)

// lifecycleVariant is one way to run the use cases that the spec describes.
type lifecycleVariant struct {
	service  staging.Service
	strategy func(provider.Store) staging.FullStrategy
	// apply runs the apply use case of one entry point.
	apply func(context.Context, *usecase.ApplyUseCase, bool) (lifecycleApplied, error)
	// byName: apply names the item, and refuses one that is not staged.
	byName bool
	// tagsMoveTime: a tag write moves the modified time, as on Key Vault.
	tagsMoveTime bool
	// untimed: the strategy reports no modified time, so only a Create conflicts.
	untimed bool
}

func lifecycleVariants() map[string]lifecycleVariant {
	awsParam := func(s provider.Store) staging.FullStrategy { return staging.NewAWSParamStrategy(s) }

	return map[string]lifecycleVariant{
		"AWS param": {service: staging.ServiceParam, strategy: awsParam, apply: lifecycleApplyService},
		"AWS param, by name": {
			service: staging.ServiceParam, strategy: awsParam, apply: lifecycleApplyName, byName: true,
		},
		"AWS param, all services": {
			service: staging.ServiceParam, strategy: awsParam, apply: lifecycleApplyAll,
		},
		"AWS secret": {
			service:  staging.ServiceSecret,
			strategy: func(s provider.Store) staging.FullStrategy { return staging.NewAWSSecretStrategy(s) },
			apply:    lifecycleApplyService,
		},
		"Google Cloud secret": {
			service:  staging.ServiceSecret,
			strategy: func(s provider.Store) staging.FullStrategy { return staging.NewGoogleCloudSecretStrategy(s) },
			apply:    lifecycleApplyService,
		},
		"Azure secret": {
			service:      staging.ServiceSecret,
			strategy:     func(s provider.Store) staging.FullStrategy { return staging.NewAzureSecretStrategy(s) },
			apply:        lifecycleApplyService,
			tagsMoveTime: true,
		},
		"Azure param": {
			service:  staging.ServiceParam,
			strategy: func(s provider.Store) staging.FullStrategy { return staging.NewAzureParamStrategy(s) },
			apply:    lifecycleApplyService,
			untimed:  true,
		},
	}
}

// covers reports whether the spec speaks about action in state for v.
func (v lifecycleVariant) covers(state map[string]string, action string) bool {
	name, _, _ := strings.Cut(action, "(")

	switch {
	case name == "restore" && v.untimed:
		return false // App Configuration has no versions
	case name == "apply" && v.byName && state["entry"] == "NotStaged" && state["tag"] == "NoTag":
		return false
	case name == "apply" && v.untimed && state["entry"] != "Create" && !strings.Contains(action, "force=1"):
		return state["entryStale"] == "0" && state["tagStale"] == "0"
	default:
		return true
	}
}

// visible drops the variables of the spec that v does not have.
func (v lifecycleVariant) visible(state map[string]string) map[string]string {
	if v.untimed {
		return lo.OmitByKeys(state, []string{"tagBased", "entryStale", "tagStale"})
	}

	return state
}

// TestLifecycle_MatchesSpec replays every transition of spec/design/staging.fsl
// on the real use cases: from every reachable state, every action must lead to
// the state the spec gives, or be rejected and change nothing.
func TestLifecycle_MatchesSpec(t *testing.T) {
	t.Parallel()

	spec := lifecycleReadSpec(t)

	for name, variant := range lifecycleVariants() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			for id := range spec.states {
				t.Run(id, func(t *testing.T) {
					t.Parallel()
					spec.replay(t, variant, id)
				})
			}
		})
	}
}

// replay runs every action from one state.
func (s lifecycleSpec) replay(t *testing.T, variant lifecycleVariant, id string) {
	t.Helper()

	from := s.states[id]

	for _, action := range s.actions {
		if !variant.covers(from.want, action) {
			continue
		}

		w := lifecycleNewWorld(variant)
		for _, step := range s.paths[id] {
			_, err := w.do(t.Context(), step)
			require.NoError(t, err, "%s: set up by %v", id, s.paths[id])
		}

		require.Equal(t, variant.visible(from.want), w.observe(t), "%s: set up by %v", id, s.paths[id])

		to, target := from.want, from.next[action]
		if target != "-" {
			to = s.states[target].want
		}

		writes, tags := w.writes, maps.Clone(w.tags)
		applied, err := w.do(t.Context(), action)
		trace := append(slices.Clone(s.paths[id]), action)

		require.Equal(t, target == "-", err != nil, "%v: rejected: %v", trace, err)
		require.Equal(t, variant.visible(to), w.observe(t), "%v", trace)

		if name, _, _ := strings.Cut(action, "("); name == "apply" {
			lifecycleCheckApply(t, trace, from.want, to, target == "-", applied)
			require.Equal(t, lifecycleWantTags(tags, from.want, to), w.tags, "%v: remote tags", trace)
		} else if !strings.HasPrefix(name, "direct") && !strings.HasPrefix(name, "foreign") {
			require.Equal(t, writes, w.writes, "%v: staging wrote to the provider", trace)
		}
	}
}

// lifecycleApplied is what an apply reported.
type lifecycleApplied struct {
	conflicts, entryFailed, tagFailed int
	// writes counts the writes that reached the provider.
	writes int
}

func (a lifecycleApplied) failed() bool { return a.entryFailed+a.tagFailed > 0 }

// lifecycleCheckApply compares the report of an apply with what it did: a change
// that is still staged failed.
func lifecycleCheckApply(t *testing.T, trace []string, from, to map[string]string, rejected bool, applied lifecycleApplied) {
	t.Helper()

	if rejected {
		require.Equal(t, 1, applied.conflicts, "%v: conflicts", trace)
		require.Zero(t, applied.writes, "%v: a rejected apply wrote", trace)

		return
	}

	left := func(name, none string) int { return lo.Ternary(from[name] != none && to[name] != none, 1, 0) }

	require.Zero(t, applied.conflicts, "%v: conflicts", trace)
	require.Equal(t, left("entry", "NotStaged"), applied.entryFailed, "%v: failed entries", trace)
	require.Equal(t, left("tag", "NoTag"), applied.tagFailed, "%v: failed tags", trace)
}

// lifecycleWantTags gives the tags at the provider after an apply.
func lifecycleWantTags(before, from, to map[string]string) map[string]string {
	want := maps.Clone(before)

	switch {
	case to["remote"] == "none":
		return nil
	case want == nil:
		want = map[string]string{}
	}

	if to["tag"] == "NoTag" {
		switch from["tag"] {
		case "SetTag":
			want[lifecycleTag] = "mine"
		case "UnsetTag":
			delete(want, lifecycleTag)
		}
	}

	return want
}

func lifecycleApplyService(ctx context.Context, uc *usecase.ApplyUseCase, force bool) (lifecycleApplied, error) {
	return lifecycleApplyInput(ctx, uc, usecase.ApplyInput{IgnoreConflicts: force})
}

func lifecycleApplyName(ctx context.Context, uc *usecase.ApplyUseCase, force bool) (lifecycleApplied, error) {
	return lifecycleApplyInput(ctx, uc, usecase.ApplyInput{Name: lifecycleName, IgnoreConflicts: force})
}

func lifecycleApplyInput(ctx context.Context, uc *usecase.ApplyUseCase, input usecase.ApplyInput) (lifecycleApplied, error) {
	out, err := uc.Execute(ctx, input)
	if out == nil {
		return lifecycleApplied{}, err
	}

	return lifecycleApplied{conflicts: len(out.Conflicts), entryFailed: out.EntryFailed, tagFailed: out.TagFailed}, err
}

func lifecycleApplyAll(ctx context.Context, uc *usecase.ApplyUseCase, force bool) (lifecycleApplied, error) {
	out, err := (&usecase.GlobalApplyUseCase{Services: []*usecase.ApplyUseCase{uc}}).
		Execute(ctx, usecase.GlobalApplyInput{IgnoreConflicts: force})
	if out == nil {
		return lifecycleApplied{}, err
	}

	return lifecycleApplied{
		conflicts:   len(out.Conflicts),
		entryFailed: lo.SumBy(out.Services, func(o *usecase.ApplyOutput) int { return o.EntryFailed }),
		tagFailed:   lo.SumBy(out.Services, func(o *usecase.ApplyOutput) int { return o.TagFailed }),
	}, err
}

// lifecycleState is one row of the table.
type lifecycleState struct {
	want map[string]string // Every variable the code has, by its name in the spec
	next map[string]string // The state each action leads to, or "-" for a rejection
}

type lifecycleSpec struct {
	actions []string
	states  map[string]lifecycleState
	paths   map[string][]string // A shortest way to each state from the first one
}

func lifecycleReadSpec(t *testing.T) lifecycleSpec {
	t.Helper()

	raw, err := os.ReadFile(lifecycleTable)
	require.NoError(t, err)

	lines := lo.Reject(strings.Split(strings.TrimSpace(string(raw)), "\n"), func(l string, _ int) bool {
		return strings.HasPrefix(l, "#")
	})
	header := strings.Split(strings.TrimSpace(lines[0]), "\t")
	isAction := func(name string) bool { return strings.Contains(name, "(") }
	spec := lifecycleSpec{
		actions: lo.Filter(header, func(name string, _ int) bool { return isAction(name) }),
		states:  map[string]lifecycleState{},
		paths:   map[string][]string{},
	}

	for _, line := range lines[1:] {
		cells := strings.Split(strings.TrimSpace(line), "\t")
		require.Len(t, cells, len(header))

		state := lifecycleState{want: map[string]string{}, next: map[string]string{}}

		for i, name := range header[1:] {
			if isAction(name) {
				state.next[name] = cells[i+1]
			} else {
				state.want[name] = cells[i+1]
			}
		}

		spec.states[cells[0]] = state
	}

	first, _, _ := strings.Cut(lines[1], "\t")
	spec.paths[first] = nil

	for queue := []string{first}; len(queue) > 0; queue = queue[1:] {
		for _, action := range spec.actions {
			target := spec.states[queue[0]].next[action]
			if _, seen := spec.paths[target]; seen || target == "-" {
				continue
			}

			spec.paths[target] = append(slices.Clone(spec.paths[queue[0]]), action)
			queue = append(queue, target)
		}
	}

	require.Len(t, spec.paths, len(spec.states))

	return spec
}

// lifecycleWorld is one resource at an in-memory provider, and its staged
// changes. Every write moves the clock, so each has its own modified time.
type lifecycleWorld struct {
	lifecycleVariant

	store  *testutil.MockStore
	remote *domain.Entry
	tags   map[string]string // Of the remote
	clock  time.Time
	writes int

	entryFails, tagFails, tagTouches bool
}

func lifecycleNewWorld(variant lifecycleVariant) *lifecycleWorld {
	return &lifecycleWorld{
		lifecycleVariant: variant,
		store:            testutil.NewMockStore(),
		clock:            time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
}

var errLifecycleProvider = errors.New("provider failure")

func (w *lifecycleWorld) write(value string) {
	if w.remote == nil {
		w.tags = map[string]string{}
	}

	w.clock = w.clock.Add(time.Minute)
	w.writes++
	w.remote = &domain.Entry{Name: lifecycleName, Value: value, Modified: lo.ToPtr(w.clock)}
}

// writeTags changes the remote tags with change.
func (w *lifecycleWorld) writeTags(change func(map[string]string)) error {
	switch {
	case w.tagFails:
		return errLifecycleProvider
	case w.remote == nil:
		return provider.ErrNotFound
	}

	w.writes++
	change(w.tags)

	if w.tagTouches {
		w.write(w.remote.Value)
	}

	return nil
}

func (w *lifecycleWorld) remove() error {
	if w.remote == nil {
		return provider.ErrNotFound
	}

	w.remote, w.tags = nil, nil
	w.writes++

	return nil
}

func (w *lifecycleWorld) get(ref provider.VersionRef) (*domain.Entry, error) {
	if w.remote == nil {
		return nil, provider.ErrNotFound
	}

	entry := *w.remote
	if ref.ID() != "" {
		entry.Value = strings.TrimPrefix(ref.ID(), lifecycleVersion)
	}

	return &entry, nil
}

func (w *lifecycleWorld) provider() *providermock.Store {
	put := func(
		_ context.Context, _, value string, _ domain.ValueType, _ string, _ ...provider.WriteOption,
	) (domain.Version, error) {
		if w.entryFails {
			return domain.Version{}, errLifecycleProvider
		}

		w.write(value)

		return domain.Version{ID: "new"}, nil
	}

	return &providermock.Store{
		ResolveFunc: func(_ context.Context, _, suffix string) (provider.VersionRef, error) {
			return provider.NewVersionRef(suffix), nil
		},
		GetFunc: func(_ context.Context, _ string, ref provider.VersionRef) (*domain.Entry, error) { return w.get(ref) },
		CreateFunc: func(
			ctx context.Context, name, value string, t domain.ValueType, desc string, opts ...provider.WriteOption,
		) (domain.Version, error) {
			if w.remote != nil {
				return domain.Version{}, provider.ErrAlreadyExists
			}

			return put(ctx, name, value, t, desc, opts...)
		},
		PutFunc: put,
		DeleteFunc: func(context.Context, string, ...provider.DeleteOption) error {
			if w.entryFails {
				return errLifecycleProvider
			}

			return w.remove()
		},
		TagFunc: func(_ context.Context, _ string, add map[string]string) error {
			return w.writeTags(func(tags map[string]string) { maps.Copy(tags, add) })
		},
		UntagFunc: func(_ context.Context, _ string, keys []string) error {
			return w.writeTags(func(tags map[string]string) {
				for _, key := range keys {
					delete(tags, key)
				}
			})
		},
	}
}

// do runs one action of the spec, written as name(key=value,...). An error means
// that the action was rejected.
func (w *lifecycleWorld) do(ctx context.Context, action string) (lifecycleApplied, error) {
	name, rest, _ := strings.Cut(action, "(")
	args := lo.SliceToMap(strings.Split(strings.TrimSuffix(rest, ")"), ","), func(arg string) (string, string) {
		k, v, _ := strings.Cut(arg, "=")

		return k, v
	})
	w.entryFails, w.tagFails, w.tagTouches = false, false, args["touches"] == "1"

	switch {
	case name == "apply":
		w.entryFails, w.tagFails, w.tagTouches = args["entryFails"] == "1", args["tagFails"] == "1", w.tagsMoveTime

		return w.doApply(ctx, args["force"] == "1")
	case strings.HasPrefix(name, "direct"):
		return lifecycleApplied{}, w.doDirect(ctx, name, args["v"])
	case strings.HasPrefix(name, "foreign"):
		return lifecycleApplied{}, w.doForeign(name, args["v"])
	default:
		return lifecycleApplied{}, w.doStage(ctx, name, args["v"])
	}
}

func (w *lifecycleWorld) doApply(ctx context.Context, force bool) (lifecycleApplied, error) {
	writes := w.writes

	applied, err := w.apply(ctx, &usecase.ApplyUseCase{Strategy: w.strategy(w.provider()), Store: w.store}, force)
	applied.writes = w.writes - writes

	// The spec accepts an apply that the provider fails: it is one way for an
	// accepted apply to end.
	if applied.failed() {
		if err == nil {
			panic("apply reported a failure without an error")
		}

		err = nil
	}

	return applied, err
}

// doStage runs a staging command.
func (w *lifecycleWorld) doStage(ctx context.Context, name, value string) error {
	key := staging.EntryKey{Name: lifecycleName}
	strategy := w.strategy(w.provider())
	reset := &usecase.ResetUseCase{Parser: strategy, Fetcher: strategy, Store: w.store}
	tag := &usecase.TagUseCase{Strategy: strategy, Store: w.store}

	var err error

	switch name {
	case "add":
		_, err = (&usecase.AddUseCase{Strategy: strategy, Store: w.store}).
			Execute(ctx, usecase.AddInput{Key: key, Value: value})
	case "edit":
		_, err = (&usecase.EditUseCase{Strategy: strategy, Store: w.store}).
			Execute(ctx, usecase.EditInput{Key: key, Value: value})
	case "delete":
		_, err = (&usecase.DeleteUseCase{Strategy: strategy, Store: w.store}).
			Execute(ctx, usecase.DeleteInput{Key: key, RecoveryWindow: lifecycleRecovery})
	case "reset":
		_, err = reset.Execute(ctx, usecase.ResetInput{Spec: lifecycleName})
	case "restore":
		_, err = reset.Execute(ctx, usecase.ResetInput{Spec: lifecycleName + lifecycleVersion + value})
	case "cancelTag":
		err = w.cancelTag(ctx, key)
	case "resetAll":
		_, err = reset.Execute(ctx, usecase.ResetInput{All: true})
	case "tagSet":
		_, err = tag.Tag(ctx, usecase.TagInput{Key: key, Tags: map[string]string{lifecycleTag: "mine"}})
	case "untag":
		_, err = tag.Untag(ctx, usecase.UntagInput{Key: key, TagKeys: maputil.NewSet(lifecycleTag)})
	case "diff":
		_, err = (&usecase.DiffUseCase{Strategy: strategy, Store: w.store}).Execute(ctx, usecase.DiffInput{})
	default:
		panic(fmt.Sprintf("the spec has an action %q that this test does not know", name))
	}

	return err
}

// cancelTag takes back the staged change of the one tag, as the GUI and TUI do.
func (w *lifecycleWorld) cancelTag(ctx context.Context, key staging.EntryKey) error {
	unstage := &usecase.UnstageUseCase{Service: w.service, Store: w.store}

	staged, err := w.store.GetTag(ctx, w.service, key)
	if err == nil && staged.Remove.Contains(lifecycleTag) {
		return unstage.CancelRemoveTag(ctx, key, lifecycleTag)
	}

	return unstage.CancelAddTag(ctx, key, lifecycleTag)
}

// doDirect runs a command that skips staging.
func (w *lifecycleWorld) doDirect(ctx context.Context, name, value string) error {
	store := w.provider()
	isParam := w.service == staging.ServiceParam

	var err error

	switch {
	case name == "directTag":
		err = (&tagging.UseCase{Tagger: store}).
			Execute(ctx, tagging.Input{Name: lifecycleName, Add: map[string]string{lifecycleTag: "direct"}})
	case name == "directCreate" && isParam:
		_, err = (&param.CreateUseCase{Writer: store}).Execute(ctx, param.CreateInput{Name: lifecycleName, Value: value})
	case name == "directCreate":
		_, err = (&secret.CreateUseCase{Writer: store}).Execute(ctx, secret.CreateInput{Name: lifecycleName, Value: value})
	case name == "directUpdate" && isParam:
		_, err = (&param.UpdateUseCase{Store: store}).Execute(ctx, param.UpdateInput{Name: lifecycleName, Value: value})
	case name == "directUpdate":
		_, err = (&secret.UpdateUseCase{Store: store}).Execute(ctx, secret.UpdateInput{Name: lifecycleName, Value: value})
	case name == "directDelete" && isParam:
		_, err = (&param.DeleteUseCase{Store: store}).Execute(ctx, param.DeleteInput{Name: lifecycleName})
	case name == "directDelete":
		_, err = (&secret.DeleteUseCase{Store: store}).Execute(ctx, secret.DeleteInput{Name: lifecycleName})
	default:
		panic(fmt.Sprintf("the spec has an action %q that this test does not know", name))
	}

	return err
}

// doForeign is what somebody else does at the provider.
func (w *lifecycleWorld) doForeign(name, value string) error {
	theirs := func(tags map[string]string) { tags[lifecycleTag] = "theirs" }

	switch name {
	case "foreignTag":
		return w.writeTags(theirs)
	case "foreignWrite":
		w.write(value)
		theirs(w.tags)

		return nil
	case "foreignDelete":
		return w.remove()
	default:
		panic(fmt.Sprintf("the spec has an action %q that this test does not know", name))
	}
}

// observe reads the variables of the spec off the store and the provider.
func (w *lifecycleWorld) observe(t *testing.T) map[string]string {
	t.Helper()

	drained, err := w.store.Drain(t.Context(), w.service, true)
	require.NoError(t, err)

	// What the working file keeps is all that the next command knows.
	raw, err := json.Marshal(drained) //nolint:errchkjson // State has its own MarshalJSON
	require.NoError(t, err)

	state := staging.NewEmptyState()
	require.NoError(t, json.Unmarshal(raw, state))

	key := staging.EntryKey{Name: lifecycleName}
	entry, hasEntry := state.Entries[w.service][key]
	tag, hasTag := state.Tags[w.service][key]
	flag := func(b bool) string { return lo.Ternary(b, "1", "0") }
	stale := func(base *time.Time) string {
		return flag(w.remote != nil && base != nil && !w.remote.Modified.Equal(*base))
	}

	got := map[string]string{
		"remote":     "none",
		"entry":      "NotStaged",
		"draft":      "none",
		"tag":        "NoTag",
		"tagBased":   flag(tag.BaseModifiedAt != nil),
		"entryStale": stale(entry.BaseModifiedAt),
		"tagStale":   stale(tag.BaseModifiedAt),
	}

	if w.remote != nil {
		got["remote"] = w.remote.Value
	}

	if hasEntry {
		// Without a base, a later write by somebody else would go unnoticed.
		require.Equal(t, entry.Operation != staging.OperationCreate && !w.untimed, entry.BaseModifiedAt != nil, "base time")

		got["entry"] = map[staging.Operation]string{
			staging.OperationCreate: "Create", staging.OperationUpdate: "Update", staging.OperationDelete: "Delete",
		}[entry.Operation]
	}

	if entry.Value != nil {
		got["draft"] = *entry.Value
	}

	if hasTag {
		require.Equal(t, 1, len(tag.Add)+tag.Remove.Len(), "%v", slices.Collect(maps.Keys(tag.Add)))
		got["tag"] = lo.Ternary(len(tag.Add) > 0, "SetTag", "UnsetTag")
	}

	return w.visible(got)
}
