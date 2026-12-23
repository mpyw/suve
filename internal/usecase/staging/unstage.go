package staging

import (
	"context"
	"errors"

	"github.com/mpyw/suve/internal/staging"
	"github.com/mpyw/suve/internal/staging/store"
)

// UnstageUseCase takes back what is staged for one item. It never reads the
// provider.
type UnstageUseCase struct {
	Service staging.Service
	Store   store.ReadWriteOperator
}

// UnstageOutput tells what was staged before.
type UnstageOutput struct {
	Entry bool
	Tags  bool
}

// Execute drops the staged value change and the staged tag changes of key. It is
// not an error when nothing is staged.
func (u *UnstageUseCase) Execute(ctx context.Context, key staging.EntryKey) (*UnstageOutput, error) {
	entryErr := u.Store.UnstageEntry(ctx, u.Service, key)
	if entryErr != nil && !errors.Is(entryErr, staging.ErrNotStaged) {
		return nil, entryErr
	}

	tagErr := u.Store.UnstageTag(ctx, u.Service, key)
	if tagErr != nil && !errors.Is(tagErr, staging.ErrNotStaged) {
		return nil, tagErr
	}

	return &UnstageOutput{Entry: entryErr == nil, Tags: tagErr == nil}, nil
}

// CancelAddTag takes back the staged addition of one tag.
func (u *UnstageUseCase) CancelAddTag(ctx context.Context, key staging.EntryKey, tagKey string) error {
	return u.editTags(ctx, key, func(tags *staging.TagEntry) { delete(tags.Add, tagKey) })
}

// CancelRemoveTag takes back the staged removal of one tag.
func (u *UnstageUseCase) CancelRemoveTag(ctx context.Context, key staging.EntryKey, tagKey string) error {
	return u.editTags(ctx, key, func(tags *staging.TagEntry) { tags.Remove.Remove(tagKey) })
}

// editTags saves the staged tag changes of key after edit, or unstages them when
// none is left. It returns staging.ErrNotStaged when there are none to begin with.
func (u *UnstageUseCase) editTags(ctx context.Context, key staging.EntryKey, edit func(*staging.TagEntry)) error {
	tags, err := u.Store.GetTag(ctx, u.Service, key)
	if err != nil {
		return err
	}

	edit(tags)

	if len(tags.Add) == 0 && tags.Remove.Len() == 0 {
		return u.Store.UnstageTag(ctx, u.Service, key)
	}

	return u.Store.StageTag(ctx, u.Service, key, *tags)
}
