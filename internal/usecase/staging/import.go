package staging

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/mpyw/suve/internal/staging"
	"github.com/mpyw/suve/internal/staging/store"
)

// ImportOp identifies the stage of an import operation that failed.
type ImportOp string

// Import error Op codes.
const (
	importOpLoad        ImportOp = "load"
	importOpWrite       ImportOp = "write"
	importOpReadWorking ImportOp = "read-working"
)

// ImportMode determines how to reconcile imported state with the existing
// working staging area.
type ImportMode int

const (
	// ImportModeMerge combines the imported state with the existing working
	// staging area. Later entries win on key conflicts.
	ImportModeMerge ImportMode = iota
	// ImportModeOverwrite replaces the existing working staging area with the
	// imported state.
	ImportModeOverwrite
)

// ImportInput holds input for the import use case.
type ImportInput struct {
	// Service filters the import to a specific service. Empty means all services.
	Service staging.Service
	// Mode determines how to reconcile with an existing working staging area.
	// ImportModeMerge combines the imported state with the working area.
	// ImportModeOverwrite replaces the working area with the imported state.
	Mode ImportMode
	// ReAnchor requests re-basing each staged item's BaseModifiedAt against the
	// target scope's current LastModified. It is set for a cross-scope import
	// (CLI --allow-scope-mismatch / GUI force), where the envelope's
	// BaseModifiedAt belongs to a foreign scope's timeline and would make apply's
	// conflict detection meaningless. It is a no-op unless the use case also has
	// a ReAnchor resolver configured.
	ReAnchor bool
}

// ImportOutput holds the result of the import use case.
type ImportOutput struct {
	// Merged indicates whether the imported state was merged with pre-existing
	// working state.
	Merged bool
	// EntryCount is the number of entries in the final working state.
	//
	//declscope:ignore overexported // internal/gui/staging_transfer.go reads it behind production || dev
	EntryCount int
	// TagCount is the number of tag entries in the final working state.
	//
	//declscope:ignore overexported // internal/gui/staging_transfer.go reads it behind production || dev
	TagCount int
	// Warnings holds non-fatal diagnostics produced during import, e.g. an item
	// left unanchored because its LastModified could not be fetched from the
	// target scope during a cross-scope re-anchor.
	Warnings []string
}

// ImportUseCase reads an export source into the working staging area. It keeps
// the merge/overwrite reconciliation of the former stash pop for the working
// area (a legitimate conflict), but is read-only on the source: nothing is
// consumed or deleted, so there is no Keep concept.
type ImportUseCase struct {
	// Source provides the imported per-service state.
	Source EnvelopeReader
	// Working is the working staging area (param.json/secret.json).
	Working store.WorkingStore
	// ReAnchor, when set, resolves a strategy that fetches the target scope's
	// current LastModified so a cross-scope import (ImportInput.ReAnchor) re-bases
	// each staged item's conflict-detection timestamp. Nil disables re-anchoring
	// even when ImportInput.ReAnchor is set (same-scope import needs none).
	ReAnchor ReAnchorResolver
}

// Execute runs the import use case.
func (u *ImportUseCase) Execute(ctx context.Context, input ImportInput) (*ImportOutput, error) {
	// Read the imported state from the source (read-only; never mutated).
	sourceState, err := u.readSource(ctx, input.Service)
	if err != nil {
		return nil, &ImportError{Op: importOpLoad, Err: err}
	}

	if sourceState.IsEmpty() {
		return nil, ErrNothingToImport
	}

	if err := checkImportedEntries(sourceState); err != nil {
		return nil, &ImportError{Op: importOpLoad, Err: err}
	}

	output := &ImportOutput{}

	// For a cross-scope import, the envelope's BaseModifiedAt values track a
	// foreign scope's timeline; re-base them against the target scope's current
	// LastModified BEFORE reconciling so apply's conflict detection is meaningful
	// for the scope the items land in.
	if input.ReAnchor && u.ReAnchor != nil {
		u.reAnchorState(ctx, sourceState, output)
	}

	// Reconcile the source into the working area as a single atomic
	// read-modify-write. Update re-reads the working state fresh under the store
	// lock and writes it back without releasing the lock, so a concurrent
	// StageEntry can no longer land between a stale snapshot and the write-back
	// and be silently clobbered. A missing working file yields an empty state
	// with a nil error, so any error is a real failure (wrong key, corrupt file).
	reconciled := false

	err = u.Working.Update(ctx, "", func(workingState *staging.State) error {
		reconcileImport(workingState, sourceState, input, output)

		reconciled = true

		return nil
	})
	if err != nil {
		// fn (reconcileImport) runs only after a successful read, so if it never
		// ran the read failed; otherwise the write-back did.
		if !reconciled {
			return nil, &ImportError{Op: importOpReadWorking, Err: err}
		}

		return nil, &ImportError{Op: importOpWrite, Err: err}
	}

	return output, nil
}

// checkImportedEntries rejects entries that no command can stage. Apply would skip
// an update without a value and report a success.
func checkImportedEntries(state *staging.State) error {
	var errs []error

	for _, svc := range []staging.Service{staging.ServiceParam, staging.ServiceSecret} {
		for _, key := range staging.SortedEntryKeys(state.Entries[svc]) {
			entry := state.Entries[svc][key]

			switch entry.Operation {
			case staging.OperationCreate, staging.OperationUpdate:
				if entry.Value == nil {
					errs = append(errs, fmt.Errorf("%s %s: %s without a value", svc, key.Label(), entry.Operation))
				}
			case staging.OperationDelete:
			default:
				errs = append(errs, fmt.Errorf("%s %s: unknown operation %q", svc, key.Label(), entry.Operation))
			}
		}
	}

	return errors.Join(errs...)
}

// reAnchorState re-bases every staged item that carries a BaseModifiedAt onto
// the target scope's current LastModified, mutating sourceState in place. A
// Create entry carries no base and is left untouched. When the target resource
// does not exist (or reports no modification time) the item is left unanchored
// (BaseModifiedAt = nil) so it never trips a spurious conflict against a
// timeline it never belonged to; a genuine fetch failure is recorded as a
// warning and likewise unanchors the item rather than aborting the whole import.
func (u *ImportUseCase) reAnchorState(ctx context.Context, sourceState *staging.State, output *ImportOutput) {
	for svc, entries := range sourceState.Entries {
		for key, entry := range entries {
			if entry.BaseModifiedAt == nil {
				continue
			}

			entry.BaseModifiedAt = u.currentBase(ctx, svc, key, output)
			entries[key] = entry
		}
	}

	for svc, tags := range sourceState.Tags {
		for key, tag := range tags {
			if tag.BaseModifiedAt == nil {
				continue
			}

			tag.BaseModifiedAt = u.currentBase(ctx, svc, key, output)
			tags[key] = tag
		}
	}
}

// currentBase fetches key's current LastModified in the target scope and returns
// it as a conflict-detection base, or nil when the resource is missing, reports
// no modification time, or cannot be fetched. A fetch failure (anything other
// than a not-found) appends a warning to output.
func (u *ImportUseCase) currentBase(
	ctx context.Context, svc staging.Service, key staging.EntryKey, output *ImportOutput,
) *time.Time {
	strategy, err := u.ReAnchor(svc, key.Namespace)
	if err != nil {
		output.Warnings = append(output.Warnings, fmt.Sprintf(
			"could not re-anchor %s: %v; left unanchored (conflict detection skipped)", key.Label(), err))

		return nil
	}

	lastModified, err := strategy.FetchLastModified(ctx, key.Name)
	if err != nil {
		// A missing resource has no base to anchor to; leave it unanchored without
		// a warning. Any other error is surfaced so the unanchored item is visible.
		if notFound := (*staging.ResourceNotFoundError)(nil); !errors.As(err, &notFound) {
			output.Warnings = append(output.Warnings, fmt.Sprintf(
				"could not re-anchor %s: %v; left unanchored (conflict detection skipped)", key.Label(), err))
		}

		return nil
	}

	if lastModified.IsZero() {
		// The resource exists but carries no modification time (or the provider
		// disables conflict detection): there is nothing to anchor to.
		return nil
	}

	return &lastModified
}

// reconcileImport merges sourceState into workingState in place per the import
// mode, then records the resulting counts and merge flag in output. It is pure
// (in-memory) so it can run inside the store's atomic Update callback.
func reconcileImport(workingState, sourceState *staging.State, input ImportInput, output *ImportOutput) {
	// Capture whether the working area already held data BEFORE any mutation, for
	// the Merged output flag.
	hasExistingData := !workingState.ExtractService(input.Service).IsEmpty()
	workingWasEmpty := workingState.IsEmpty()

	merged := false

	switch {
	case input.Service != "":
		// Service-specific: always preserve other services from the working area.
		if input.Mode == ImportModeOverwrite {
			workingState.RemoveService(input.Service)
			workingState.Merge(sourceState)
		} else {
			workingState.Merge(sourceState)

			merged = hasExistingData
		}
	case input.Mode == ImportModeMerge:
		// Global merge: combine working state with imported state.
		workingState.Merge(sourceState)

		merged = !workingWasEmpty
	default:
		// Global overwrite: replace only the services actually present in the
		// source. A partial import (e.g. a directory holding only param.json,
		// with secret.json skipped) must not wipe an untouched working service,
		// so services absent from the source are left intact.
		for _, svc := range []staging.Service{staging.ServiceParam, staging.ServiceSecret} {
			if !sourceState.ExtractService(svc).IsEmpty() {
				workingState.RemoveService(svc)
			}
		}

		workingState.Merge(sourceState)
	}

	dropImportedDeleteTags(workingState, output)

	output.Merged = merged
	output.EntryCount = workingState.EntryCount()
	output.TagCount = workingState.TagCount()
}

// dropImportedDeleteTags unstages the tag changes of every key whose entry ends
// up a staged Delete, with a warning for each. Merge replaces an entry wholesale
// but unions tags, so an imported Delete over a working entry with staged tags
// (or imported tags over a working Delete) would stage both. The reducer never
// allows that state: apply would delete the resource, then fail its tag apply
// on every later apply until a reset.
func dropImportedDeleteTags(state *staging.State, output *ImportOutput) {
	for _, svc := range []staging.Service{staging.ServiceParam, staging.ServiceSecret} {
		tags := state.Tags[svc]

		for _, key := range staging.SortedEntryKeys(state.Entries[svc]) {
			if state.Entries[svc][key].Operation != staging.OperationDelete {
				continue
			}

			if _, ok := tags[key]; !ok {
				continue
			}

			delete(tags, key)

			output.Warnings = append(output.Warnings, fmt.Sprintf(
				"dropped the staged tag changes of %s: it is staged for deletion", key.Label()))
		}
	}
}

// readSource reads the imported state. With a service filter it reads that one
// service; otherwise it reads each service (param, secret) and merges them
// (a missing per-service file yields an empty state, so it is simply skipped).
func (u *ImportUseCase) readSource(ctx context.Context, service staging.Service) (*staging.State, error) {
	if service != "" {
		return u.Source.ReadState(ctx, service)
	}

	result := staging.NewEmptyState()

	for _, svc := range []staging.Service{staging.ServiceParam, staging.ServiceSecret} {
		state, err := u.Source.ReadState(ctx, svc)
		if err != nil {
			return nil, err
		}

		result.Merge(state)
	}

	return result, nil
}

var (
	// ErrNothingToImport is returned when the source holds no staged changes.
	ErrNothingToImport = errors.New("no staged changes to import")
)

// ImportError represents an error during an import operation.
type ImportError struct {
	Op  ImportOp
	Err error
}

func (e *ImportError) Error() string {
	switch e.Op {
	case importOpLoad:
		return "failed to read export file: " + e.Err.Error()
	case importOpWrite:
		return "failed to write the working staging area: " + e.Err.Error()
	case importOpReadWorking:
		return "failed to read the working staging area: " + e.Err.Error()
	default:
		return e.Err.Error()
	}
}

func (e *ImportError) Unwrap() error {
	return e.Err
}
