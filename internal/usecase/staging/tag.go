package staging

import (
	"context"
	"errors"
	"time"

	"github.com/samber/lo"

	"github.com/mpyw/suve/internal/maputil"
	"github.com/mpyw/suve/internal/staging"
	"github.com/mpyw/suve/internal/staging/store"
	"github.com/mpyw/suve/internal/staging/transition"
)

// TagInput holds input for the tag staging use case. Key identifies the resource
// by name and (Azure App Configuration) namespace; staged tags are keyed by
// (name, namespace) so the same name under two namespaces holds independent tag
// changes. The namespace is empty for the null/default namespace and every other
// provider.
type TagInput struct {
	Key  staging.EntryKey
	Tags map[string]string
}

// TagOutput holds the result of the tag staging use case.
type TagOutput struct {
	Name string
	// Skipped is true when the resource already has every given tag, so none of
	// them is staged.
	Skipped bool
	// Unstaged is true when that took back a staged change of one of them.
	Unstaged bool
}

// TagUseCase executes tag staging operations.
type TagUseCase struct {
	Strategy staging.EditStrategy
	Store    store.ReadWriteOperator
}

// tagContext holds common context for tag operations.
type tagContext struct {
	service        staging.Service
	key            staging.EntryKey
	entryState     transition.EntryState
	stagedTags     transition.StagedTags
	baseModifiedAt *time.Time
	// remoteTags are the tags at the provider, nil when they are not known.
	remoteTags map[string]string
}

// Tag adds or updates tags on a staged resource.
func (u *TagUseCase) Tag(ctx context.Context, input TagInput) (*TagOutput, error) {
	if len(input.Tags) == 0 {
		return nil, errors.New("no tags specified")
	}

	tc, err := u.loadTagContext(ctx, input.Key.Name, input.Key.Namespace)
	if err != nil {
		return nil, err
	}

	action := transition.TagActionTag{
		Tags:              input.Tags,
		CurrentRemoteTags: tc.remoteTags,
	}

	// The tags of a staged create are for a resource that does not exist yet.
	if _, isCreate := tc.entryState.StagedState.(transition.EntryStagedStateCreate); isCreate {
		action.CurrentRemoteTags = nil
	}

	// Execute the transition
	executor := transition.NewExecutor(u.Store)

	result, err := executor.ExecuteTag(ctx, tc.service, tc.key, tc.entryState, tc.stagedTags, action, tc.baseModifiedAt)
	if err != nil {
		return nil, err
	}

	skipped := lo.NoneBy(lo.Keys(input.Tags), result.NewStagedTags.Has)

	return &TagOutput{
		Name:     tc.key.Name,
		Skipped:  skipped,
		Unstaged: skipped && lo.SomeBy(lo.Keys(input.Tags), tc.stagedTags.Has),
	}, nil
}

// Untag removes tags from a staged resource.
func (u *TagUseCase) Untag(ctx context.Context, input UntagInput) (*UntagOutput, error) {
	if input.TagKeys.Len() == 0 {
		return nil, errors.New("no tag keys specified")
	}

	tc, err := u.loadTagContext(ctx, input.Key.Name, input.Key.Namespace)
	if err != nil {
		return nil, err
	}

	// nil when the tags are not known: then the removal is staged.
	var currentRemoteTagKeys maputil.Set[string]
	if tc.remoteTags != nil {
		currentRemoteTagKeys = maputil.NewSet(lo.Keys(tc.remoteTags)...)
	}

	// A resource that does not exist yet has no tags.
	if _, isCreate := tc.entryState.StagedState.(transition.EntryStagedStateCreate); isCreate {
		currentRemoteTagKeys = maputil.NewSet[string]()
	}

	// Build untag action
	action := transition.TagActionUntag{
		Keys:                 input.TagKeys,
		CurrentRemoteTagKeys: currentRemoteTagKeys,
	}

	// Execute the transition
	executor := transition.NewExecutor(u.Store)

	result, err := executor.ExecuteTag(ctx, tc.service, tc.key, tc.entryState, tc.stagedTags, action, tc.baseModifiedAt)
	if err != nil {
		return nil, err
	}

	keys := input.TagKeys.Values()
	skipped := lo.NoneBy(keys, result.NewStagedTags.Has)

	return &UntagOutput{
		Name:     tc.key.Name,
		Skipped:  skipped,
		Unstaged: skipped && lo.SomeBy(keys, tc.stagedTags.Has),
	}, nil
}

// loadTagContext loads common context needed for both Tag and Untag operations.
func (u *TagUseCase) loadTagContext(ctx context.Context, inputName, namespace string) (*tagContext, error) {
	service := u.Strategy.Service()

	// Parse and validate name
	name, err := u.Strategy.ParseName(inputName)
	if err != nil {
		return nil, err
	}

	key := staging.EntryKey{Name: name, Namespace: namespace}

	// Fetch the remote resource to check existence and get base modified time
	remote, err := u.fetchRemote(ctx, name)
	if err != nil {
		return nil, err
	}

	// Load current entry state with CurrentValue for existence check in reducer.
	entryState, err := transition.LoadEntryState(ctx, u.Store, service, key, remote.value)
	if err != nil {
		return nil, err
	}

	// Load current staged tags
	stagedTags, baseModifiedAt, err := transition.LoadStagedTags(ctx, u.Store, service, key)
	if err != nil {
		return nil, err
	}

	// Use the remote base modified time if we don't have one yet
	if baseModifiedAt == nil {
		baseModifiedAt = remote.modified
	}

	return &tagContext{
		service:        service,
		key:            key,
		entryState:     entryState,
		stagedTags:     stagedTags,
		baseModifiedAt: baseModifiedAt,
		remoteTags:     remote.tags,
	}, nil
}

// tagRemote is the resource at the provider. Every field is nil when it does not
// exist.
type tagRemote struct {
	value    *string
	modified *time.Time
	tags     map[string]string // nil also when they are not known
}

func (u *TagUseCase) fetchRemote(ctx context.Context, name string) (tagRemote, error) {
	result, err := u.Strategy.FetchCurrentValue(ctx, name)
	if err != nil {
		if notFoundErr := (*staging.ResourceNotFoundError)(nil); errors.As(err, &notFoundErr) {
			return tagRemote{}, nil
		}

		return tagRemote{}, err
	}

	remote := tagRemote{value: &result.Value, tags: result.Tags}
	if !result.LastModified.IsZero() {
		remote.modified = &result.LastModified
	}

	return remote, nil
}
