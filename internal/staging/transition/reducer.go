// The pure reducers ARE the transitions this package is named for:
// transition.EntryTransitionResult and the ErrCannot* sentinels are its public
// vocabulary, and a "reducer" prefix would only stutter at every call site.
//declscope:core

package transition

import "errors"

// Error definitions for transition failures.
//
//declscope:ignore overexported // a sentinel error stays exported with the rest of its family, for errors.Is
var (
	ErrCannotAddToUpdate    = errors.New("cannot add: already staged for update")
	ErrCannotAddToDelete    = errors.New("cannot add: already staged for deletion, reset first")
	ErrCannotAddToExisting  = errors.New("cannot add: resource already exists, use edit instead")
	ErrCannotEditDelete     = errors.New("cannot edit: staged for deletion, reset first")
	ErrCannotDeleteNotFound = errors.New("cannot delete: resource not found")
	// ErrCannotDeleteStagedUpdateNotFound is returned when a staged Update points
	// at a remote that was deleted out-of-band. The Update can never apply and
	// delete cannot help, so the message names reset as the way out instead of a
	// generic not-found that dead-ends the user.
	ErrCannotDeleteStagedUpdateNotFound = errors.New("cannot delete: staged update targets a resource that no longer exists; use reset to discard it")
	ErrCannotTagNotFound                = errors.New("cannot tag: resource not found")
	ErrCannotTagDelete                  = errors.New("cannot tag: resource staged for deletion")
	ErrCannotUntagNotFound              = errors.New("cannot untag: resource not found")
	ErrCannotUntagDelete                = errors.New("cannot untag: resource staged for deletion")
)

// EntryTransitionResult holds the result of an entry state transition.
type EntryTransitionResult struct {
	NewState    EntryState
	DiscardTags bool // True if tags should also be unstaged (e.g., when deleting a CREATE)
	Error       error
}

// TagTransitionResult holds the result of a tag state transition.
type TagTransitionResult struct {
	NewStagedTags StagedTags
	Error         error
}

// ReduceEntry applies an entry action to produce a new state.
func ReduceEntry(state EntryState, action EntryAction) EntryTransitionResult {
	var result EntryTransitionResult

	switch a := action.(type) {
	case EntryActionAdd:
		result = reduceAdd(state, a)
	case EntryActionEdit:
		result = reduceEdit(state, a)
	case EntryActionDelete:
		result = reduceDelete(state)
	case EntryActionReset:
		result = reduceReset(state)
	}

	return result
}

// reduceTagAction applies a tag action to produce new staged tags.
//
//declscope:shared // executor.go applies tag actions with it
func reduceTagAction(entryState EntryState, stagedTags StagedTags, action TagAction) TagTransitionResult {
	var result TagTransitionResult

	switch a := action.(type) {
	case TagActionTag:
		result = reduceTag(entryState, stagedTags, a)
	case TagActionUntag:
		result = reduceUntag(entryState, stagedTags, a)
	}

	return result
}

// reduceAdd handles the ADD action.
//
// Transition rules:
//   - Delete (any CurrentValue)    → ERROR      (staged for deletion; reset first)
//   - CurrentValue!=nil            → ERROR      (resource already exists)
//   - CurrentValue=nil + NotStaged → Create     (stage as create)
//   - CurrentValue=nil + Create    → Create     (update draft value)
//   - CurrentValue=nil + Update    → ERROR      (cannot add to update)
func reduceAdd(state EntryState, action EntryActionAdd) EntryTransitionResult {
	var err error

	// A staged Delete is checked before the CurrentValue guard: an existing
	// remote would otherwise make add report "already exists, use edit instead",
	// but editing a staged delete is refused too. Surface the accurate remedy
	// (reset first) regardless of whether the remote still exists.
	if _, isDelete := state.StagedState.(EntryStagedStateDelete); isDelete {
		return EntryTransitionResult{NewState: state, Error: ErrCannotAddToDelete}
	}

	// Check if resource already exists remotely
	if state.CurrentValue != nil {
		return EntryTransitionResult{NewState: state, Error: ErrCannotAddToExisting}
	}

	switch state.StagedState.(type) {
	case EntryStagedStateNotStaged, EntryStagedStateCreate:
		state.StagedState = EntryStagedStateCreate{DraftValue: action.Value}
	case EntryStagedStateUpdate:
		err = ErrCannotAddToUpdate
	case EntryStagedStateDelete:
		err = ErrCannotAddToDelete
	}

	return EntryTransitionResult{NewState: state, Error: err}
}

// reduceEdit handles the EDIT action.
//
// Transition rules:
//   - NotStaged → Update     (if value != remote)
//   - NotStaged → NotStaged  (if value == remote, auto-skip)
//   - Create    → Create     (update draft value)
//   - Update    → Update     (if value != remote)
//   - Update    → NotStaged  (if value == remote, auto-unstage)
//   - Delete    → ERROR      (must reset first to edit)
func reduceEdit(state EntryState, action EntryActionEdit) EntryTransitionResult {
	var err error

	switch state.StagedState.(type) {
	case EntryStagedStateNotStaged:
		// Auto-skip if value matches the current remote value
		if state.CurrentValue == nil || *state.CurrentValue != action.Value {
			state.StagedState = EntryStagedStateUpdate{DraftValue: action.Value}
		}
	case EntryStagedStateCreate:
		state.StagedState = EntryStagedStateCreate{DraftValue: action.Value}
	case EntryStagedStateUpdate:
		// Auto-unstage if value matches the current remote value
		if state.CurrentValue != nil && *state.CurrentValue == action.Value {
			state.StagedState = EntryStagedStateNotStaged{}
		} else {
			state.StagedState = EntryStagedStateUpdate{DraftValue: action.Value}
		}
	case EntryStagedStateDelete:
		err = ErrCannotEditDelete
	}

	return EntryTransitionResult{NewState: state, Error: err}
}

// reduceDelete handles the DELETE action.
//
// Transition rules:
//   - CurrentValue=nil + NotStaged → ERROR      (resource not found)
//   - CurrentValue=nil + Create    → NotStaged  (unstage, also unstage tags)
//   - CurrentValue=nil + Update    → ERROR      (remote vanished out-of-band; names reset)
//   - CurrentValue=nil + Delete    → ERROR      (should not happen)
//   - CurrentValue!=nil + NotStaged → Delete    (stage for deletion, also unstage tags)
//   - CurrentValue!=nil + Create    → NotStaged (unstage, also unstage tags) - should not happen
//   - CurrentValue!=nil + Update    → Delete    (convert to delete, also unstage tags)
//   - CurrentValue!=nil + Delete    → Delete    (no-op)
//
// Tags are always discarded when the resource ends up gone (Create unstaged, or
// staged for deletion): a staged tag change against an absent resource would
// orphan and permanently wedge apply.
func reduceDelete(state EntryState) EntryTransitionResult {
	var discardTags bool

	// Check if resource exists remotely or is staged for CREATE
	_, isCreate := state.StagedState.(EntryStagedStateCreate)
	if state.CurrentValue == nil && !isCreate {
		// A staged Update whose remote was deleted out-of-band can never apply;
		// point the user at reset rather than a generic not-found so they aren't
		// dead-ended (delete refuses, apply keeps failing).
		if _, isUpdate := state.StagedState.(EntryStagedStateUpdate); isUpdate {
			return EntryTransitionResult{NewState: state, Error: ErrCannotDeleteStagedUpdateNotFound}
		}

		return EntryTransitionResult{NewState: state, Error: ErrCannotDeleteNotFound}
	}

	switch state.StagedState.(type) {
	case EntryStagedStateNotStaged, EntryStagedStateUpdate:
		// Discard tags too - the resource is being deleted, so staged tags would
		// orphan and fail at apply time.
		state.StagedState = EntryStagedStateDelete{}
		discardTags = true
	case EntryStagedStateCreate:
		// Discard tags too - resource was never created
		state.StagedState = EntryStagedStateNotStaged{}
		discardTags = true
	case EntryStagedStateDelete:
		// no-op
	}

	return EntryTransitionResult{NewState: state, DiscardTags: discardTags}
}

// reduceReset handles the RESET action.
//
// Transition rules:
//   - Create → NotStaged  (unstage entry, also unstage tags - resource was never created)
//   - Any    → NotStaged  (unstage entry only, tags preserved)
func reduceReset(state EntryState) EntryTransitionResult {
	// Discard tags when resetting a staged CREATE: the resource never existed, so
	// any staged tag change would orphan and wedge apply.
	_, isCreate := state.StagedState.(EntryStagedStateCreate)

	state.StagedState = EntryStagedStateNotStaged{}

	return EntryTransitionResult{NewState: state, DiscardTags: isCreate}
}

// reduceTag handles the TAG action.
//
// Transition rules:
//   - Entry=Delete                        → ERROR  (cannot tag resource staged for deletion)
//   - CurrentValue=nil + Entry!=Create     → ERROR  (resource not found)
//   - Same as remote                      → skip   (auto-skip tags matching remote, unless CurrentRemoteTags is nil)
//   - Otherwise                           → ToSet  (add to staged tags)
func reduceTag(entryState EntryState, stagedTags StagedTags, action TagActionTag) TagTransitionResult {
	// Block tagging if entry is staged for deletion
	if _, isDelete := entryState.StagedState.(EntryStagedStateDelete); isDelete {
		return TagTransitionResult{
			NewStagedTags: stagedTags,
			Error:         ErrCannotTagDelete,
		}
	}

	// Block tagging unless the resource exists or a staged create will make it. A staged
	// update of a resource that is gone cannot be applied, and neither can its tags.
	_, isCreate := entryState.StagedState.(EntryStagedStateCreate)
	if entryState.CurrentValue == nil && !isCreate {
		return TagTransitionResult{
			NewStagedTags: stagedTags,
			Error:         ErrCannotTagNotFound,
		}
	}

	// Clone existing staged tags
	cloned := stagedTags.Clone()

	// Process tags with auto-skip for matching remote values
	for key, value := range action.Tags {
		// Always clear from ToUnset (user wants to set this key)
		cloned.ToUnset.Remove(key)

		// Auto-skip if value matches the current remote value (unless CurrentRemoteTags is nil)
		if action.CurrentRemoteTags != nil {
			if remoteValue, exists := action.CurrentRemoteTags[key]; exists && remoteValue == value {
				delete(cloned.ToSet, key)

				continue
			}
		}

		cloned.ToSet[key] = value
	}

	return TagTransitionResult{NewStagedTags: cloned}
}

// reduceUntag handles the UNTAG action.
//
// Transition rules:
//   - Entry=Delete                        → ERROR  (cannot untag resource staged for deletion)
//   - CurrentValue=nil + Entry!=Create     → ERROR  (resource not found)
//   - Not present remotely                → skip   (auto-skip non-existent tags, unless CurrentRemoteTagKeys is nil)
//   - Otherwise                           → ToUnset (add to staged untags)
func reduceUntag(entryState EntryState, stagedTags StagedTags, action TagActionUntag) TagTransitionResult {
	// Block untagging if entry is staged for deletion
	if _, isDelete := entryState.StagedState.(EntryStagedStateDelete); isDelete {
		return TagTransitionResult{
			NewStagedTags: stagedTags,
			Error:         ErrCannotUntagDelete,
		}
	}

	// Block untagging unless the resource exists or a staged create will make it. A staged
	// update of a resource that is gone cannot be applied, and neither can its tags.
	_, isCreate := entryState.StagedState.(EntryStagedStateCreate)
	if entryState.CurrentValue == nil && !isCreate {
		return TagTransitionResult{
			NewStagedTags: stagedTags,
			Error:         ErrCannotUntagNotFound,
		}
	}

	// Clone existing staged tags
	cloned := stagedTags.Clone()

	// Process untag keys with auto-skip for non-existent remote tags
	for key := range action.Keys {
		// Always clear from ToSet (user wants to remove this key)
		delete(cloned.ToSet, key)

		// Auto-skip if tag does not exist remotely (unless CurrentRemoteTagKeys is nil)
		if action.CurrentRemoteTagKeys != nil && !action.CurrentRemoteTagKeys.Contains(key) {
			cloned.ToUnset.Remove(key)

			continue
		}

		cloned.ToUnset.Add(key)
	}

	return TagTransitionResult{NewStagedTags: cloned}
}
