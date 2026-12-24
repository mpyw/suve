// The TUI staging seam: the read-side probe the browser badges from, the
// staged-key and store types, and the review/apply/reset service the staging
// page drives.

package data

import (
	"context"
	"slices"
	"strings"

	"github.com/samber/lo"

	"github.com/mpyw/suve/internal/capability"
	"github.com/mpyw/suve/internal/staging"
	"github.com/mpyw/suve/internal/staging/store"
	stagingusecase "github.com/mpyw/suve/internal/usecase/staging"
)

// =============================================================================
// Neutral staging-review output types
// =============================================================================

// StagedDiffType classifies a staged entry's diff row (mirrors the staging
// DiffUseCase's DiffEntryType), so the page can color/label auto-unstaged and
// warning rows distinctly.
type StagedDiffType int

// StagedDiffType values.
const (
	StagedDiffNormal StagedDiffType = iota
	StagedDiffCreate
	StagedDiffAutoUnstaged
	StagedDiffWarning
)

// StagedDiffRow is one staged entry rendered as a Remote-vs-Staged diff. The
// page shows RemoteValue/StagedValue in diff view and StagedValue in value view;
// a delete carries an empty StagedValue.
type StagedDiffRow struct {
	Name        string
	Namespace   string
	Type        StagedDiffType
	Operation   string // "create" / "update" / "delete"
	RemoteValue string
	StagedValue string
	// Changes are the differences of an update besides the value.
	Changes []staging.MetadataChange
	Warning string
	// Secret reports whether this row's values are secret material (a secret
	// service, or a SecureString param), so the page masks them per-row rather
	// than keying off the section's service axis alone (#677).
	Secret bool
}

// StagedTagRow is one item's staged tag changes: independent +add and −remove
// deltas the page renders as separate cancellable rows.
type StagedTagRow struct {
	Name      string
	Namespace string
	// Adds are the staged tag adds/updates (key=value).
	Adds []Tag
	// Removes are the staged tag removals: the tag key plus the current remote
	// value (empty when unknown), so the row reads "−key (was value)".
	Removes []TagRemoval
}

// StagingReview is the full staged picture for one service — entries (as diffs)
// plus independent tag changes.
type StagingReview struct {
	Entries []StagedDiffRow
	Tags    []StagedTagRow
}

// EntryCount is the number of still-staged entry rows (auto-unstaged rows are
// excluded — they were removed from the store during the review).
func (r StagingReview) EntryCount() int {
	return lo.CountBy(r.Entries, func(e StagedDiffRow) bool {
		return e.Type != StagedDiffAutoUnstaged
	})
}

// TagCount is the number of staged tag-change rows.
func (r StagingReview) TagCount() int { return len(r.Tags) }

// AutoUnstaged returns the keys of entries auto-unstaged during the review
// (staged value equalled remote, or the target vanished), for the dismissible
// notice.
func (r StagingReview) AutoUnstaged() []StagedKey {
	return lo.FilterMap(r.Entries, func(e StagedDiffRow, _ int) (StagedKey, bool) {
		return StagedKey{Name: e.Name, Namespace: e.Namespace}, e.Type == StagedDiffAutoUnstaged
	})
}

// StagingApplyResult is the aggregated result of applying a service's staged
// changes.
type StagingApplyResult struct {
	// ServiceLabel is the service's display name for the results header.
	ServiceLabel string
	Entries      []ApplyEntryResult
	Tags         []ApplyTagResult
	// Conflicts are the entries rejected because remote changed after staging
	// (empty unless conflict detection tripped).
	Conflicts []StagingConflict
}

// StagingConflict is one entry that remote changed after staging.
type StagingConflict struct {
	Label string
	// Hint is the way out when ignoring conflicts does not help, else empty.
	Hint string
}

func newStagingConflict(c stagingusecase.ApplyConflict) StagingConflict {
	return StagingConflict{Label: c.Key.Label(), Hint: c.Hint()}
}

// StagingResetType mirrors the staging ResetUseCase's ResetResultType so the
// page can voice the exact outcome.
type StagingResetType int

// StagingResetType values (mirror stagingusecase.ResetResultType).
const (
	StagingResetUnstaged StagingResetType = iota
	StagingResetUnstagedAll
	StagingResetRestored
	StagingResetNotStaged
	StagingResetNothingStaged
	StagingResetSkipped
	StagingResetUnstagedTag
)

// StagingResetResult is the outcome of resetting a service.
type StagingResetResult struct {
	Type         StagingResetType
	Count        int
	ServiceLabel string
}

// StagingApplyOptions are the choices of one apply.
type StagingApplyOptions struct {
	// IgnoreConflicts applies over a remote value that changed since it was staged.
	IgnoreConflicts bool
	// DropTags makes a value change of a service with TagsPerVersion leave the tags
	// and the content type of the current version behind.
	DropTags bool
}

// StagingService is the review/apply/reset seam the staging page depends on for
// one service. It wraps the internal/usecase/staging use cases over a
// per-scope-cached staging store paired with a scope-matched strategy, mirroring
// the GUI's staging methods. Keeping the page behind this interface lets a test
// drive it over providermock + an in-memory staging store without a keychain.
type StagingService interface {
	// Service is the internal key ("param" / "secret").
	Service() string
	// Label is the display name for the section/results header (e.g. "Key Vault").
	Label() string
	// Capability gates the section's controls.
	Capability() capability.ServiceCapability
	// Review returns the staged entries (as diffs) and tag changes; it may
	// auto-unstage entries whose staged value now equals remote.
	Review(ctx context.Context) (StagingReview, error)
	// Apply applies the service's staged changes. A conflict rejection or a
	// per-entry failure returns a POPULATED result (the detail is in its fields),
	// not an error; only a hard store failure returns a non-nil error. Applying
	// several services goes through StagingApplyAll instead.
	Apply(ctx context.Context, opts StagingApplyOptions) (StagingApplyResult, error)
	// ApplyUseCase builds the service's apply use case over its resolved store
	// and strategy, so StagingApplyAll can join several services into one
	// all-service apply.
	ApplyUseCase(ctx context.Context, opts StagingApplyOptions) (*stagingusecase.ApplyUseCase, error)
	// Reset unstages every staged change for the service.
	Reset(ctx context.Context) (StagingResetResult, error)
	// Unstage removes one item's staged entry and its staged tags.
	Unstage(ctx context.Context, key StagedKey) error
	// CancelAddTag drops one staged tag add.
	CancelAddTag(ctx context.Context, key StagedKey, tagKey string) error
	// CancelRemoveTag drops one staged tag removal.
	CancelRemoveTag(ctx context.Context, key StagedKey, tagKey string) error
}

// StagingResources bundle the resolved staging store and strategy for one
// service. Store and Strategy MUST be paired to the same scope (the
// serviceStrategyScoped discipline).
type StagingResources struct {
	Store    store.ReadWriteOperator
	Strategy staging.FullStrategy
	// StrategyFor resolves a per-namespace strategy for Azure App Configuration,
	// whose settings share one staging store across namespaces; nil for every
	// other provider/service (the single Strategy handles all).
	StrategyFor func(namespace string) (staging.FullStrategy, error)
}

// StagingResolver lazily builds a service's staging resources. It is invoked
// inside the async Review/Apply/Reset commands (never at page construction), so
// touching the keychain/registry never blocks the update loop; a key-loss
// hard-fail surfaces as the returned error. dropTags asks for a Strategy whose
// writes copy no tags (provider.CarryTags).
type StagingResolver func(ctx context.Context, dropTags bool) (StagingResources, error)

// stagingService is the concrete StagingService over the staging use cases.
type stagingService struct {
	service staging.Service
	key     string // "param" / "secret"
	label   string
	svcCap  capability.ServiceCapability
	resolve StagingResolver
}

// NewStagingService builds a StagingService for one service. resolve lazily
// yields the scope-paired store and strategy.
func NewStagingService(svcCap capability.ServiceCapability, label string, resolve StagingResolver) StagingService {
	return &stagingService{
		service: staging.Service(svcCap.Service),
		key:     svcCap.Service,
		label:   label,
		svcCap:  svcCap,
		resolve: resolve,
	}
}

func (s *stagingService) Service() string                          { return s.key }
func (s *stagingService) Label() string                            { return s.label }
func (s *stagingService) Capability() capability.ServiceCapability { return s.svcCap }

func (s *stagingService) Review(ctx context.Context) (StagingReview, error) {
	res, err := s.resolve(ctx, false)
	if err != nil {
		return StagingReview{}, err
	}

	uc := &stagingusecase.DiffUseCase{Strategy: res.Strategy, Store: res.Store}
	if res.StrategyFor != nil {
		uc.StrategyFor = func(ns string) (staging.DiffStrategy, error) {
			return res.StrategyFor(ns)
		}
	}

	out, err := uc.Execute(ctx, stagingusecase.DiffInput{})
	if err != nil {
		return StagingReview{}, err
	}

	// DiffUseCase appends entries/tags in map-iteration (nondeterministic) order;
	// sort by (name, namespace) so the page — and its goldens — render stably.
	review := StagingReview{
		Entries: lo.Map(out.Entries, func(e stagingusecase.DiffEntry, _ int) StagedDiffRow {
			return StagedDiffRow{
				Name:        e.Name,
				Namespace:   e.Namespace,
				Type:        stagedDiffType(e.Type),
				Operation:   string(e.Operation),
				RemoteValue: e.RemoteValue,
				StagedValue: e.StagedValue,
				Changes:     e.Changes,
				Warning:     e.Warning,
				Secret:      e.Secret,
			}
		}),
		Tags: lo.Map(out.TagEntries, func(t stagingusecase.DiffTagEntry, _ int) StagedTagRow {
			return StagedTagRow{
				Name:      t.Name,
				Namespace: t.Namespace,
				Adds:      mapToStagedTags(t.Add),
				Removes: sortedStagedRemovals(lo.MapToSlice(t.Remove, func(k, v string) TagRemoval {
					return TagRemoval{Key: k, Value: v}
				})),
			}
		}),
	}

	slices.SortFunc(review.Entries, func(a, b StagedDiffRow) int { return compareStagedKeys(a.Name, a.Namespace, b.Name, b.Namespace) })
	slices.SortFunc(review.Tags, func(a, b StagedTagRow) int { return compareStagedKeys(a.Name, a.Namespace, b.Name, b.Namespace) })

	return review, nil
}

// compareStagedKeys orders two (name, namespace) pairs deterministically.
func compareStagedKeys(aName, aNS, bName, bNS string) int {
	if c := strings.Compare(aName, bName); c != 0 {
		return c
	}

	return strings.Compare(aNS, bNS)
}

func (s *stagingService) ApplyUseCase(ctx context.Context, opts StagingApplyOptions) (*stagingusecase.ApplyUseCase, error) {
	res, err := s.resolve(ctx, opts.DropTags)
	if err != nil {
		return nil, err
	}

	uc := &stagingusecase.ApplyUseCase{Strategy: res.Strategy, Store: res.Store}
	if res.StrategyFor != nil {
		uc.StrategyFor = func(ns string) (staging.ApplyStrategy, error) {
			return res.StrategyFor(ns)
		}
	}

	return uc, nil
}

func (s *stagingService) Apply(ctx context.Context, opts StagingApplyOptions) (StagingApplyResult, error) {
	uc, err := s.ApplyUseCase(ctx, opts)
	if err != nil {
		return StagingApplyResult{}, err
	}

	// A conflict/partial-failure returns a populated output with an error; only a
	// nil output (a store read failure) is a hard error with nothing to show.
	out, err := uc.Execute(ctx, stagingusecase.ApplyInput{IgnoreConflicts: opts.IgnoreConflicts})
	if out == nil {
		return StagingApplyResult{}, err
	}

	return newStagingApplyResult(s.label, out), nil
}

// StagingApplyAll applies the staged changes of every target as one operation,
// the same contract as the CLI's all-service `stage apply`: with conflict
// detection on, every target is conflict-checked before any is applied, so a
// conflict in one service rejects the whole apply and nothing is written. Then
// every target's value changes are applied, followed by every target's tag
// changes. One target is applied through its own Apply.
//
// The results follow the targets' order and list only the targets that had
// staged changes. A rejection returns one result per conflicting target, holding
// only its conflicts. As with Apply, a conflict or a per-entry failure is
// reported in the results, and only a hard failure returns an error.
func StagingApplyAll(ctx context.Context, targets []StagingService, opts StagingApplyOptions) ([]StagingApplyResult, error) {
	if len(targets) == 1 {
		res, err := targets[0].Apply(ctx, opts)
		if err != nil {
			return nil, err
		}

		return []StagingApplyResult{res}, nil
	}

	global := &stagingusecase.GlobalApplyUseCase{}
	// The use case reports each service by its strategy's ServiceName; the
	// results header shows the target's own label.
	labels := map[string]string{}

	for _, target := range targets {
		uc, err := target.ApplyUseCase(ctx, opts)
		if err != nil {
			return nil, err
		}

		global.Services = append(global.Services, uc)
		labels[uc.Strategy.ServiceName()] = target.Label()
	}

	out, err := global.Execute(ctx, stagingusecase.GlobalApplyInput{IgnoreConflicts: opts.IgnoreConflicts})
	if out == nil {
		return nil, err
	}

	if len(out.Conflicts) > 0 {
		return stagingConflictResults(global.Services, labels, out.Conflicts), nil
	}

	return lo.Map(out.Services, func(svc *stagingusecase.ApplyOutput, _ int) StagingApplyResult {
		return newStagingApplyResult(labels[svc.ServiceName], svc)
	}), nil
}

// stagingConflictResults groups a rejected all-service apply's conflicts into one
// result per conflicting service, in the use cases' service order.
func stagingConflictResults(
	useCases []*stagingusecase.ApplyUseCase, labels map[string]string, conflicts []stagingusecase.GlobalApplyConflict,
) []StagingApplyResult {
	return lo.FilterMap(useCases, func(uc *stagingusecase.ApplyUseCase, _ int) (StagingApplyResult, bool) {
		name := uc.Strategy.ServiceName()
		keys := lo.FilterMap(conflicts, func(c stagingusecase.GlobalApplyConflict, _ int) (StagingConflict, bool) {
			return newStagingConflict(c.ApplyConflict), c.ServiceName == name
		})

		return StagingApplyResult{ServiceLabel: labels[name], Conflicts: keys}, len(keys) > 0
	})
}

// newStagingApplyResult converts one service's apply output into the neutral
// result the apply dialog renders under label.
func newStagingApplyResult(label string, out *stagingusecase.ApplyOutput) StagingApplyResult {
	return StagingApplyResult{
		ServiceLabel: label,
		Conflicts: lo.Map(out.Conflicts, func(c stagingusecase.ApplyConflict, _ int) StagingConflict {
			return newStagingConflict(c)
		}),
		Entries: lo.Map(out.EntryResults, func(r stagingusecase.ApplyEntryResult, _ int) ApplyEntryResult {
			entry := ApplyEntryResult{
				Name:      r.Name,
				Namespace: r.Namespace,
				Status:    stagingApplyStatusLabel(r.Status),
			}
			if r.Status == stagingusecase.ApplyResultFailed && r.Error != nil {
				entry.Error = r.Error.Error()
			}

			if r.UnstageError != nil {
				entry.UnstageError = r.UnstageError.Error()
			}

			return entry
		}),
		Tags: lo.Map(out.TagResults, func(r stagingusecase.ApplyTagResult, _ int) ApplyTagResult {
			tag := ApplyTagResult{
				Name:      r.Name,
				Namespace: r.Namespace,
				Adds:      mapToStagedTags(r.AddTags),
				Removes:   r.RemoveTag.Values(),
			}
			if r.Error != nil {
				tag.Error = r.Error.Error()
			}

			if r.UnstageError != nil {
				tag.UnstageError = r.UnstageError.Error()
			}

			return tag
		}),
	}
}

func (s *stagingService) Reset(ctx context.Context) (StagingResetResult, error) {
	res, err := s.resolve(ctx, false)
	if err != nil {
		return StagingResetResult{}, err
	}

	uc := &stagingusecase.ResetUseCase{Parser: res.Strategy, Store: res.Store}

	out, err := uc.Execute(ctx, stagingusecase.ResetInput{All: true})
	if err != nil {
		return StagingResetResult{}, err
	}

	return StagingResetResult{
		Type:         stagingResetType(out.Type),
		Count:        out.Count,
		ServiceLabel: s.label,
	}, nil
}

func (s *stagingService) Unstage(ctx context.Context, key StagedKey) error {
	uc, err := s.unstageUseCase(ctx)
	if err != nil {
		return err
	}

	_, err = uc.Execute(ctx, staging.EntryKey{Name: key.Name, Namespace: key.Namespace})

	return err
}

func (s *stagingService) CancelAddTag(ctx context.Context, key StagedKey, tagKey string) error {
	uc, err := s.unstageUseCase(ctx)
	if err != nil {
		return err
	}

	return uc.CancelAddTag(ctx, staging.EntryKey{Name: key.Name, Namespace: key.Namespace}, tagKey)
}

func (s *stagingService) CancelRemoveTag(ctx context.Context, key StagedKey, tagKey string) error {
	uc, err := s.unstageUseCase(ctx)
	if err != nil {
		return err
	}

	return uc.CancelRemoveTag(ctx, staging.EntryKey{Name: key.Name, Namespace: key.Namespace}, tagKey)
}

func (s *stagingService) unstageUseCase(ctx context.Context) (*stagingusecase.UnstageUseCase, error) {
	res, err := s.resolve(ctx, false)
	if err != nil {
		return nil, err
	}

	return &stagingusecase.UnstageUseCase{Service: s.service, Store: res.Store}, nil
}

// mapToStagedTags renders a tag map as a slice of neutral Tags sorted by key, so the
// page (and its goldens) render staged tags in a stable order.
func mapToStagedTags(m map[string]string) []Tag {
	tags := lo.MapToSlice(m, func(k, v string) Tag { return Tag{Key: k, Value: v} })
	slices.SortFunc(tags, func(a, b Tag) int { return strings.Compare(a.Key, b.Key) })

	return tags
}

// sortedStagedRemovals sorts tag removals by key for a stable render order.
func sortedStagedRemovals(rs []TagRemoval) []TagRemoval {
	slices.SortFunc(rs, func(a, b TagRemoval) int { return strings.Compare(a.Key, b.Key) })

	return rs
}

// stagedDiffType maps the use-case diff type onto the neutral one.
func stagedDiffType(t stagingusecase.DiffEntryType) StagedDiffType {
	switch t {
	case stagingusecase.DiffEntryCreate:
		return StagedDiffCreate
	case stagingusecase.DiffEntryAutoUnstaged:
		return StagedDiffAutoUnstaged
	case stagingusecase.DiffEntryWarning:
		return StagedDiffWarning
	default:
		return StagedDiffNormal
	}
}

// stagingResetType maps the use-case reset type onto the neutral one.
func stagingResetType(t stagingusecase.ResetResultType) StagingResetType {
	switch t {
	case stagingusecase.ResetResultUnstagedAll:
		return StagingResetUnstagedAll
	case stagingusecase.ResetResultRestored:
		return StagingResetRestored
	case stagingusecase.ResetResultNotStaged:
		return StagingResetNotStaged
	case stagingusecase.ResetResultNothingStaged:
		return StagingResetNothingStaged
	case stagingusecase.ResetResultSkipped:
		return StagingResetSkipped
	case stagingusecase.ResetResultUnstagedTag:
		return StagingResetUnstagedTag
	default:
		return StagingResetUnstaged
	}
}

// stagingApplyStatusLabel maps an apply status enum onto its display verb.
func stagingApplyStatusLabel(s stagingusecase.ApplyResultStatus) string {
	switch s {
	case stagingusecase.ApplyResultCreated:
		return "created"
	case stagingusecase.ApplyResultUpdated:
		return "updated"
	case stagingusecase.ApplyResultDeleted:
		return "deleted"
	default:
		return "failed"
	}
}

// StagedKey identifies a staged item by its (name, namespace) composite, so a
// name staged under several App Configuration namespaces is tracked per
// namespace (empty namespace for the null namespace and every other provider).
type StagedKey struct {
	Name      string
	Namespace string
}

// StagingSnapshot is the browser's read-only view of a service's staged state.
// Keys drives the [staged] badge and the detail banner; DeleteKeys is the subset
// staged for deletion, so the browser can gate the edit/delete/tag affordances
// that the reducer would reject as dead-end transitions (#692). EntryKeys and
// TagKeys split Keys by change kind — a value/entry change and a tag change —
// so the detail banner can distinguish value-only / tag-only / both, mirroring
// the GUI's StagingStatus {hasEntry, hasTags} pair
// (internal/gui/frontend/src/lib/StagingBanner.svelte) (#701). EntryCount and
// TagCount are the staged entry-row and tag-change totals whose sum feeds the
// Staging tab badge — the same entries+tags definition the staging page uses, so
// the badge no longer oscillates between two counts (#693).
type StagingSnapshot struct {
	Keys       map[StagedKey]struct{}
	DeleteKeys map[StagedKey]struct{}
	EntryKeys  map[StagedKey]struct{}
	TagKeys    map[StagedKey]struct{}
	EntryCount int
	TagCount   int
}

// StagingProbe reports which items in the current service have staged changes
// (an entry or a tag change), so the browser can show a [staged] badge and the
// detail pane a staged-changes banner. It is read-only — the parity of the
// GUI's StagingCheckStatus/StagingStatus reads (the staging page owns the mutations).
type StagingProbe interface {
	// Staged returns the staged snapshot (badge keys, delete-staged subset, and
	// entry/tag counts) for the service.
	Staged(ctx context.Context) (StagingSnapshot, error)
}

// StagingStoreResolver resolves (and caches, upstream) the on-disk staging store
// for the mutator's service. It is nil when the service has no staging workflow.
// Deferring resolution to the first staged write keeps dialog open off the
// keychain.
type StagingStoreResolver func() (store.ReadWriteOperator, error)

// stagingProbe wraps the staging StatusUseCase, mirroring the GUI's
// StagingStatus read (strategy parser + read store).
type stagingProbe struct {
	strategy staging.ServiceStrategy
	store    store.ReadOperator
}

// NewStagingProbe builds a StagingProbe over a staging strategy (parser) and a
// read-only staging store, both resolved for the same scope (the invariant the
// GUI's getStagingStoreScoped/getParserScoped pairing keeps).
func NewStagingProbe(strategy staging.ServiceStrategy, store store.ReadOperator) StagingProbe {
	return &stagingProbe{strategy: strategy, store: store}
}

func (p *stagingProbe) Staged(ctx context.Context) (StagingSnapshot, error) {
	uc := &stagingusecase.StatusUseCase{Strategy: p.strategy, Store: p.store}

	out, err := uc.Execute(ctx, stagingusecase.StatusInput{})
	if err != nil {
		return StagingSnapshot{}, err
	}

	snap := StagingSnapshot{
		Keys:       make(map[StagedKey]struct{}, len(out.Entries)+len(out.TagEntries)),
		DeleteKeys: map[StagedKey]struct{}{},
		EntryKeys:  make(map[StagedKey]struct{}, len(out.Entries)),
		TagKeys:    make(map[StagedKey]struct{}, len(out.TagEntries)),
		EntryCount: len(out.Entries),
		TagCount:   len(out.TagEntries),
	}

	for _, e := range out.Entries {
		key := StagedKey{Name: e.Name, Namespace: e.Namespace}
		snap.Keys[key] = struct{}{}
		snap.EntryKeys[key] = struct{}{}

		if e.Operation == staging.OperationDelete {
			snap.DeleteKeys[key] = struct{}{}
		}
	}

	for _, t := range out.TagEntries {
		key := StagedKey{Name: t.Name, Namespace: t.Namespace}
		snap.Keys[key] = struct{}{}
		snap.TagKeys[key] = struct{}{}
	}

	return snap, nil
}
