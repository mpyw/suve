// Package lifecycletest replays spec/design/staging.tsv, the transition table of
// the formal specification, on one implementation of the staging commands: the
// use cases, or a frontend above them. It is for tests only.
package lifecycletest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/mpyw/suve/internal/domain"
	"github.com/mpyw/suve/internal/provider"
	"github.com/mpyw/suve/internal/provider/providermock"
	"github.com/mpyw/suve/internal/staging"
	"github.com/mpyw/suve/internal/staging/store/testutil"
)

const (
	// Name is the one item of the replay.
	Name = "/app/item"
	// TagKey is the one tag key.
	TagKey = "env"
	// TagValue is what the user stages for it.
	TagValue = "mine"
	// Version comes before a value in the version that holds it.
	Version = "#1"
	// Recovery is a valid recovery window, which only Secrets Manager uses.
	Recovery = 30

	lifecycleActionApply = "apply"
	lifecycleNone        = "none"
)

// Frontend runs the commands of the specification.
type Frontend interface {
	// Do runs a command other than apply: a staging command, or a direct one that
	// skips staging. cancelTag comes as cancelAddTag or cancelRemoveTag.
	Do(ctx context.Context, command, value string) error
	// Apply reports an error only when it cannot tell what it did.
	Apply(ctx context.Context, force bool) (Applied, error)
}

// Applied is what an apply reported.
type Applied struct {
	Conflicts, EntryFailed, TagFailed int
}

// Variant is one frontend on one service.
type Variant struct {
	Provider provider.Provider
	Service  staging.Service
	// New builds the frontend over the store and the provider of world.
	New func(t *testing.T, world *World) Frontend
	// Skip tells the commands that the frontend does not have, or that do something
	// else in state than the specification says.
	Skip func(state map[string]string, command string) bool
}

// tagsMoveTime: a tag write moves the modified time.
func (v Variant) tagsMoveTime() bool {
	return v.Provider == provider.ProviderAzure && v.Service == staging.ServiceSecret
}

// untimed: the strategy reports no modified time, so only a Create conflicts.
func (v Variant) untimed() bool {
	return v.Provider == provider.ProviderAzure && v.Service == staging.ServiceParam
}

// Run replays every transition of the table: from every state, every action must
// lead to the state the table gives, or be rejected and change nothing.
func Run(t *testing.T, variant Variant) {
	t.Helper()

	spec := lifecycleReadSpec(t, variant)

	// Not in parallel: the GUI has one provider for the whole process.
	for _, id := range slices.Sorted(maps.Keys(spec.states)) {
		t.Run(id, func(t *testing.T) { spec.replay(t, variant, id) })
	}
}

// covers reports whether the spec speaks about action in state for v.
func (v Variant) covers(state map[string]string, action string) bool {
	name, _, _ := strings.Cut(action, "(")

	switch {
	case v.Skip != nil && v.Skip(state, name):
		return false
	case name == "restore" && v.untimed():
		return false // App Configuration has no versions
	case name == lifecycleActionApply && v.untimed() && state["entry"] != "Create" && !strings.Contains(action, "force=1"):
		return state["entryStale"] == "0" && state["tagStale"] == "0"
	default:
		return true
	}
}

// visible drops the variables of the spec that v does not have.
func (v Variant) visible(state map[string]string) map[string]string {
	if v.untimed() {
		return lo.OmitByKeys(state, []string{"tagBased", "entryStale", "tagStale"})
	}

	return state
}

// replay runs every action from one state.
func (s lifecycleSpec) replay(t *testing.T, variant Variant, id string) {
	t.Helper()

	from := s.states[id]

	for _, action := range s.actions {
		if !variant.covers(from.want, action) {
			continue
		}

		w := lifecycleNewWorld(t, variant)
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

		if name, _, _ := strings.Cut(action, "("); name == lifecycleActionApply {
			lifecycleCheckApply(t, trace, from.want, to, target == "-", applied, w.writes-writes)
			require.Equal(t, lifecycleWantTags(tags, from.want, to), w.tags, "%v: remote tags", trace)
		} else if !strings.HasPrefix(name, "direct") && !strings.HasPrefix(name, "foreign") {
			require.Equal(t, writes, w.writes, "%v: staging wrote to the provider", trace)
		}
	}
}

// lifecycleCheckApply compares the report of an apply with what it did: a change
// that is still staged failed.
func lifecycleCheckApply(t *testing.T, trace []string, from, to map[string]string, rejected bool, applied Applied, writes int) {
	t.Helper()

	if rejected {
		require.Equal(t, 1, applied.Conflicts, "%v: conflicts", trace)
		require.Zero(t, writes, "%v: a rejected apply wrote", trace)

		return
	}

	left := func(name, none string) int { return lo.Ternary(from[name] != none && to[name] != none, 1, 0) }

	require.Zero(t, applied.Conflicts, "%v: conflicts", trace)
	require.Equal(t, left("entry", "NotStaged"), applied.EntryFailed, "%v: failed entries", trace)
	require.Equal(t, left("tag", "NoTag"), applied.TagFailed, "%v: failed tags", trace)
}

// lifecycleWantTags gives the tags at the provider after an apply.
func lifecycleWantTags(before, from, to map[string]string) map[string]string {
	want := maps.Clone(before)

	switch {
	case to["remote"] == lifecycleNone:
		return nil
	case want == nil:
		want = map[string]string{}
	}

	if to["tag"] == "NoTag" {
		switch from["tag"] {
		case "SetTag":
			want[TagKey] = TagValue
		case "UnsetTag":
			delete(want, TagKey)
		}
	}

	return want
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

// lifecycleReadTable finds the table from the directory of the running test.
func lifecycleReadTable(t *testing.T) string {
	t.Helper()

	dir, err := os.Getwd()
	require.NoError(t, err)

	for {
		raw, err := os.ReadFile(filepath.Join(dir, "spec", "design", "staging.tsv")) //nolint:gosec // a fixed path below a parent of the test
		if err == nil {
			return string(raw)
		}

		parent := filepath.Dir(dir)
		require.ErrorIs(t, err, os.ErrNotExist)
		require.NotEqual(t, dir, parent, "no spec/design/staging.tsv above the test")

		dir = parent
	}
}

func lifecycleReadSpec(t *testing.T, variant Variant) lifecycleSpec {
	t.Helper()

	lines := lo.Reject(strings.Split(strings.TrimSpace(lifecycleReadTable(t)), "\n"), func(l string, _ int) bool {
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
			if _, seen := spec.paths[target]; seen || target == "-" || !variant.covers(spec.states[queue[0]].want, action) {
				continue
			}

			spec.paths[target] = append(slices.Clone(spec.paths[queue[0]]), action)
			queue = append(queue, target)
		}
	}

	require.Len(t, spec.paths, len(spec.states), "states that the frontend cannot reach")

	return spec
}

// World is one resource at an in-memory provider, and its staged
// changes. Every write moves the clock, so each has its own modified time.
type World struct {
	// Store holds the staged changes.
	Store *testutil.MockStore

	variant  Variant
	frontend Frontend

	remote *domain.Entry
	tags   map[string]string // Of the remote
	clock  time.Time
	writes int

	entryFails, tagFails, tagTouches bool
}

func lifecycleNewWorld(t *testing.T, variant Variant) *World {
	t.Helper()

	w := &World{
		Store:   testutil.NewMockStore(),
		variant: variant,
		clock:   time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	w.frontend = variant.New(t, w)

	return w
}

var errLifecycleProvider = errors.New("provider failure")

func (w *World) write(value string) {
	if w.remote == nil {
		w.tags = map[string]string{}
	}

	w.clock = w.clock.Add(time.Minute)
	w.writes++
	w.remote = &domain.Entry{Name: Name, Value: value, Modified: lo.ToPtr(w.clock)}
}

// writeTags changes the remote tags with change.
func (w *World) writeTags(change func(map[string]string)) error {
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

func (w *World) remove() error {
	if w.remote == nil {
		return provider.ErrNotFound
	}

	w.remote, w.tags = nil, nil
	w.writes++

	return nil
}

func (w *World) get(ref provider.VersionRef) (*domain.Entry, error) {
	if w.remote == nil {
		return nil, provider.ErrNotFound
	}

	entry := *w.remote
	entry.TagsKnown = true
	entry.Tags = lo.MapToSlice(w.tags, func(k, v string) domain.Tag { return domain.Tag{Key: k, Value: v} })

	if ref.ID() != "" {
		entry.Value = strings.TrimPrefix(ref.ID(), Version)
	}

	return &entry, nil
}

// Shown is the modified time of the value that a screen shows, or nil when the
// resource does not exist.
func (w *World) Shown() *time.Time {
	if w.remote == nil {
		return nil
	}

	return w.remote.Modified
}

// Provider is the provider that holds the resource.
func (w *World) Provider() *providermock.Store {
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
func (w *World) do(ctx context.Context, action string) (Applied, error) {
	name, rest, _ := strings.Cut(action, "(")
	args := lo.SliceToMap(strings.Split(strings.TrimSuffix(rest, ")"), ","), func(arg string) (string, string) {
		k, v, _ := strings.Cut(arg, "=")

		return k, v
	})
	w.entryFails, w.tagFails, w.tagTouches = false, false, args["touches"] == "1"

	switch {
	case name == lifecycleActionApply:
		w.entryFails, w.tagFails, w.tagTouches = args["entryFails"] == "1", args["tagFails"] == "1", w.variant.tagsMoveTime()

		return w.apply(ctx, args["force"] == "1")
	case strings.HasPrefix(name, "foreign"):
		return Applied{}, w.doForeign(name, args["v"])
	case name == "cancelTag":
		name = "cancelAddTag"

		tag, err := w.Store.GetTag(ctx, w.variant.Service, staging.EntryKey{Name: Name})
		if err == nil && tag.Remove.Contains(TagKey) {
			name = "cancelRemoveTag"
		}
	}

	return Applied{}, w.frontend.Do(ctx, name, args["v"])
}

var errLifecycleConflict = errors.New("rejected with a conflict")

// apply counts only a conflict as a rejection. The specification accepts an apply
// that the provider fails: it is one way for an accepted apply to end.
func (w *World) apply(ctx context.Context, force bool) (Applied, error) {
	applied, err := w.frontend.Apply(ctx, force)
	if err == nil && applied.Conflicts > 0 {
		err = errLifecycleConflict
	}

	return applied, err
}

// doForeign is what somebody else does at the provider.
func (w *World) doForeign(name, value string) error {
	theirs := func(tags map[string]string) { tags[TagKey] = "theirs" }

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
func (w *World) observe(t *testing.T) map[string]string {
	t.Helper()

	drained, err := w.Store.Drain(t.Context(), w.variant.Service, true)
	require.NoError(t, err)

	// What the working file keeps is all that the next command knows.
	raw, err := json.Marshal(drained) //nolint:errchkjson // State has its own MarshalJSON
	require.NoError(t, err)

	state := staging.NewEmptyState()
	require.NoError(t, json.Unmarshal(raw, state))

	key := staging.EntryKey{Name: Name}
	entry, hasEntry := state.Entries[w.variant.Service][key]
	tag, hasTag := state.Tags[w.variant.Service][key]
	flag := func(b bool) string { return lo.Ternary(b, "1", "0") }
	stale := func(base *time.Time) string {
		return flag(w.remote != nil && base != nil && !w.remote.Modified.Equal(*base))
	}

	got := map[string]string{
		"remote":     lifecycleNone,
		"remoteTag":  "Absent",
		"entry":      "NotStaged",
		"draft":      lifecycleNone,
		"tag":        "NoTag",
		"tagBased":   flag(tag.BaseModifiedAt != nil),
		"entryStale": stale(entry.BaseModifiedAt),
		"tagStale":   stale(tag.BaseModifiedAt),
	}

	if w.remote != nil {
		got["remote"] = w.remote.Value
	}

	if value, ok := w.tags[TagKey]; ok {
		got["remoteTag"] = lo.Ternary(value == TagValue, "Mine", "Theirs")
	}

	if hasEntry {
		// Without a base, a later write by somebody else would go unnoticed.
		if !w.variant.untimed() {
			require.Equal(t, entry.Operation != staging.OperationCreate, entry.BaseModifiedAt != nil, "base time")
		}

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

	return w.variant.visible(got)
}
