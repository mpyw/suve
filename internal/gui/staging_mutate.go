//go:build production || dev

// The per-item staging bindings: add, edit, delete, unstage, and the tag
// changes.
//
// The staging*.go files are one set of App methods split by concern, so they
// share staging.go's namespace.
//declscope:namespace staging

package gui

import (
	"fmt"
	"time"

	"github.com/mpyw/suve/internal/capability"
	"github.com/mpyw/suve/internal/domain"
	"github.com/mpyw/suve/internal/maputil"
	"github.com/mpyw/suve/internal/provider"
	"github.com/mpyw/suve/internal/provider/aws/paramtype"
	"github.com/mpyw/suve/internal/staging"
	stagingusecase "github.com/mpyw/suve/internal/usecase/staging"
)

// StagingAdd stages a create operation for a new item.
//
// namespace selects the Azure App Configuration namespace to stage the create
// under (param service only); empty is the null/default namespace. Staging is
// per-(store, namespace), so aligning the scope here keeps the staged create in
// the same namespace it is applied to (#431). It must name a single concrete
// namespace — a filter value (`*` / `,`-list) is rejected. It is ignored for the
// secret service and for non-App-Configuration providers. paramType and
// description are those of ParamSet; empty means none.
func (a *App) StagingAdd(service, name, value, namespace, paramType, description string) (*StagingAddResult, error) {
	sc := a.currentScope()
	valueType, description := stagingMetadata(sc, service, paramType, description)

	store, err := a.getStagingStoreScoped(sc, kindForService(service))
	if err != nil {
		return nil, err
	}

	// For App Configuration the existence check must run under the target
	// namespace, and the staged entry records that namespace as part of its
	// identity; other providers ignore it.
	strategy, namespace, err := a.stagingEditStrategyForNamespace(sc, service, namespace)
	if err != nil {
		return nil, err
	}

	uc := &stagingusecase.AddUseCase{
		Strategy: strategy,
		Store:    store,
	}

	result, err := uc.Execute(a.ctx, stagingusecase.AddInput{
		Key:         staging.EntryKey{Name: name, Namespace: namespace},
		Value:       value,
		ValueType:   valueType,
		Description: description,
	})
	if err != nil {
		return nil, err
	}

	return &StagingAddResult{Name: result.Name}, nil
}

// StagingEdit stages an update operation for an existing item. namespace selects
// the Azure App Configuration namespace of the setting (empty for the
// null/default namespace and every other provider). baseModifiedAt is the
// BaseModifiedAt of the show result the user edited, or empty when the form showed
// a staged value; a write made after it is a conflict on apply. An empty paramType
// or description keeps the staged one, or else the current one.
func (a *App) StagingEdit(
	service, name, value, namespace, baseModifiedAt, paramType, description string,
) (*StagingEditResult, error) {
	var base *time.Time

	if baseModifiedAt != "" {
		parsed, err := time.Parse(time.RFC3339Nano, baseModifiedAt)
		if err != nil {
			return nil, fmt.Errorf("invalid base modified time: %w", err)
		}

		base = &parsed
	}

	sc := a.currentScope()
	valueType, description := stagingMetadata(sc, service, paramType, description)

	store, err := a.getStagingStoreScoped(sc, kindForService(service))
	if err != nil {
		return nil, err
	}

	strategy, namespace, err := a.stagingEditStrategyForNamespace(sc, service, namespace)
	if err != nil {
		return nil, err
	}

	uc := &stagingusecase.EditUseCase{
		Strategy: strategy,
		Store:    store,
	}

	result, err := uc.Execute(a.ctx, stagingusecase.EditInput{
		Key:            staging.EntryKey{Name: name, Namespace: namespace},
		Value:          value,
		ValueType:      valueType,
		Description:    description,
		BaseModifiedAt: base,
	})
	if err != nil {
		return nil, err
	}

	return &StagingEditResult{Name: result.Name, Skipped: result.Skipped, Unstaged: result.Unstaged}, nil
}

// stagingMetadata drops the type and the description where the service has none,
// so that a stale call cannot stage a change that apply never makes.
func stagingMetadata(sc provider.Scope, service, paramType, description string) (domain.ValueType, string) {
	svcCap, _ := capability.Service(sc.Provider, service)

	if !svcCap.HasDescription {
		description = ""
	}

	if paramType == "" || !svcCap.HasValueType {
		return "", description
	}

	return paramtype.Parse(paramType), description
}

// StagingDelete stages a delete operation for an existing item. namespace
// selects the Azure App Configuration namespace of the setting (empty for the
// null/default namespace and every other provider).
func (a *App) StagingDelete(service, name string, force bool, recoveryWindow int, namespace string) (*StagingDeleteResult, error) {
	sc := a.currentScope()

	store, err := a.getStagingStoreScoped(sc, kindForService(service))
	if err != nil {
		return nil, err
	}

	var strategy staging.DeleteStrategy

	if service == string(staging.ServiceParam) && hasParamNamespaces(sc) {
		namespace, err = a.validateParamNamespaceScoped(sc, namespace)
		if err != nil {
			return nil, err
		}

		strategy, err = a.paramStrategyForNamespaceScoped(sc, namespace)
	} else {
		namespace = ""
		strategy, err = a.strategyAsScoped[staging.DeleteStrategy](sc, service)
	}

	if err != nil {
		return nil, err
	}

	uc := &stagingusecase.DeleteUseCase{
		Strategy: strategy,
		Store:    store,
	}

	result, err := uc.Execute(a.ctx, stagingusecase.DeleteInput{
		Key:            staging.EntryKey{Name: name, Namespace: namespace},
		Force:          force,
		RecoveryWindow: recoveryWindow,
	})
	if err != nil {
		return nil, err
	}

	return &StagingDeleteResult{Name: result.Name, Unstaged: result.Unstaged}, nil
}

// StagingUnstage removes an item from staging (both entry and tags). namespace
// selects the Azure App Configuration namespace of the entry (empty for the
// null/default namespace and every other provider).
func (a *App) StagingUnstage(service, name, namespace string) (*StagingUnstageResult, error) {
	uc, err := a.stagingUnstageUseCase(service)
	if err != nil {
		return nil, err
	}

	if _, err := uc.Execute(a.ctx, staging.EntryKey{Name: name, Namespace: namespace}); err != nil {
		return nil, err
	}

	return &StagingUnstageResult{Name: name}, nil
}

// StagingAddTag stages adding a tag to an item. namespace selects the Azure App
// Configuration namespace of the tagged setting (empty for the null/default
// namespace and every other provider); it scopes both the strategy and the
// staged tag's (name, namespace) key.
func (a *App) StagingAddTag(service, name, key, value, namespace string) (*StagingAddTagResult, error) {
	sc := a.currentScope()

	store, err := a.getStagingStoreScoped(sc, kindForService(service))
	if err != nil {
		return nil, err
	}

	strategy, ns, err := a.stagingEditStrategyForNamespace(sc, service, namespace)
	if err != nil {
		return nil, err
	}

	uc := &stagingusecase.TagUseCase{
		Strategy: strategy,
		Store:    store,
	}

	result, err := uc.Tag(a.ctx, stagingusecase.TagInput{
		Key:  staging.EntryKey{Name: name, Namespace: ns},
		Tags: map[string]string{key: value},
	})
	if err != nil {
		return nil, err
	}

	return &StagingAddTagResult{Name: result.Name, Skipped: result.Skipped, Unstaged: result.Unstaged}, nil
}

// StagingRemoveTag stages removing a tag from an item. namespace selects the
// Azure App Configuration namespace of the tagged setting (empty for the
// null/default namespace and every other provider).
func (a *App) StagingRemoveTag(service, name, key, namespace string) (*StagingRemoveTagResult, error) {
	sc := a.currentScope()

	store, err := a.getStagingStoreScoped(sc, kindForService(service))
	if err != nil {
		return nil, err
	}

	strategy, ns, err := a.stagingEditStrategyForNamespace(sc, service, namespace)
	if err != nil {
		return nil, err
	}

	uc := &stagingusecase.TagUseCase{
		Strategy: strategy,
		Store:    store,
	}

	result, err := uc.Untag(a.ctx, stagingusecase.UntagInput{
		Key:     staging.EntryKey{Name: name, Namespace: ns},
		TagKeys: maputil.NewSet(key),
	})
	if err != nil {
		return nil, err
	}

	return &StagingRemoveTagResult{Name: result.Name, Skipped: result.Skipped, Unstaged: result.Unstaged}, nil
}

// StagingCancelAddTag cancels a staged tag addition (removes from Add only).
// namespace selects the Azure App Configuration namespace of the tagged setting.
func (a *App) StagingCancelAddTag(service, name, key, namespace string) (*StagingCancelAddTagResult, error) {
	uc, err := a.stagingUnstageUseCase(service)
	if err != nil {
		return nil, err
	}

	if err := uc.CancelAddTag(a.ctx, staging.EntryKey{Name: name, Namespace: namespace}, key); err != nil {
		return nil, err
	}

	return &StagingCancelAddTagResult{Name: name}, nil
}

// StagingCancelRemoveTag cancels a staged tag removal (removes from Remove only).
// namespace selects the Azure App Configuration namespace of the tagged setting.
func (a *App) StagingCancelRemoveTag(service, name, key, namespace string) (*StagingCancelRemoveTagResult, error) {
	uc, err := a.stagingUnstageUseCase(service)
	if err != nil {
		return nil, err
	}

	if err := uc.CancelRemoveTag(a.ctx, staging.EntryKey{Name: name, Namespace: namespace}, key); err != nil {
		return nil, err
	}

	return &StagingCancelRemoveTagResult{Name: name}, nil
}

// stagingUnstageUseCase returns the use case that takes back staged changes of a
// service.
func (a *App) stagingUnstageUseCase(service string) (*stagingusecase.UnstageUseCase, error) {
	store, err := a.getStagingStore(kindForService(service))
	if err != nil {
		return nil, err
	}

	svc, err := a.getService(service)
	if err != nil {
		return nil, err
	}

	return &stagingusecase.UnstageUseCase{Service: svc, Store: store}, nil
}

// stagingEditStrategyForNamespace returns the edit strategy for a staged entry and the
// validated namespace. For the App Configuration param service the strategy is
// scoped to the target namespace (rejecting a `*`/`,` filter value); for every
// other service the base strategy is returned and the namespace is empty.
func (a *App) stagingEditStrategyForNamespace(sc provider.Scope, service, namespace string) (staging.EditStrategy, string, error) {
	if service == string(staging.ServiceParam) && hasParamNamespaces(sc) {
		literal, err := a.validateParamNamespaceScoped(sc, namespace)
		if err != nil {
			return nil, "", err
		}

		strategy, err := a.paramStrategyForNamespaceScoped(sc, literal)
		if err != nil {
			return nil, "", err
		}

		return strategy, literal, nil
	}

	strategy, err := a.strategyAsScoped[staging.EditStrategy](sc, service)
	if err != nil {
		return nil, "", err
	}

	return strategy, "", nil
}
