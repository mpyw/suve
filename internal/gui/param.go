//go:build production || dev

package gui

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"time"

	"github.com/samber/lo"

	"github.com/mpyw/suve/internal/domain"
	"github.com/mpyw/suve/internal/provider"
	"github.com/mpyw/suve/internal/provider/aws/paramtype"
	"github.com/mpyw/suve/internal/provider/azure/appconfig"
	"github.com/mpyw/suve/internal/timeutil"
	"github.com/mpyw/suve/internal/usecase/param"
	"github.com/mpyw/suve/internal/usecase/tagging"
)

// paramNamespaceLister is the App-Config-specific extension the GUI type-
// asserts on the resolved param store to load entries across ALL namespaces
// (#425). Only the Azure App Configuration store implements it; the neutral
// provider.Reader.List contract is untouched, so other providers never match.
type paramNamespaceLister interface {
	ListWithNamespaces(ctx context.Context) ([]appconfig.KeyNamespace, error)
}

// =============================================================================
// Param Types
// =============================================================================

// ParamListResult represents the result of listing parameters.
type ParamListResult struct {
	Entries []ParamListEntry `json:"entries"`
}

// ParamListEntry represents a single parameter in the list.
type ParamListEntry struct {
	Name string `json:"name"`
	Type string `json:"type"`
	// Secret reports whether the value is a secret (masked in the UI),
	// provider-neutrally derived from the domain value type.
	Secret bool    `json:"secret"`
	Value  *string `json:"value,omitempty"`
	// Namespace carries each entry's namespace for Azure App Configuration (the
	// axis Azure calls a "label"); empty is the null/default namespace. It is
	// populated only when the current scope is Azure App Configuration (the list
	// is then loaded across ALL namespaces so the GUI can filter client-side,
	// #425); for every other provider it stays empty.
	Namespace string `json:"namespace"`
}

// ParamShowTag represents a tag key-value pair.
type ParamShowTag struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// ParamShowResult represents the result of showing a parameter.
type ParamShowResult struct {
	Name    string `json:"name"`
	Value   string `json:"value"`
	Version int64  `json:"version"`
	Type    string `json:"type"`
	// Secret reports whether the value is a secret (masked in the UI),
	// provider-neutrally derived from the domain value type.
	Secret       bool           `json:"secret"`
	Description  string         `json:"description,omitempty"`
	LastModified string         `json:"lastModified,omitempty"`
	Tags         []ParamShowTag `json:"tags"`
	// BaseModifiedAt is the modified time in full precision, for StagingEdit.
	BaseModifiedAt string `json:"baseModifiedAt,omitempty"`
}

// ParamLogResult represents the result of showing parameter history.
type ParamLogResult struct {
	Name    string          `json:"name"`
	Entries []ParamLogEntry `json:"entries"`
}

// ParamLogEntry represents a single version in the history.
type ParamLogEntry struct {
	Version int64  `json:"version"`
	Value   string `json:"value"`
	Type    string `json:"type"`
	// Secret reports whether the value is a secret (masked in the UI),
	// provider-neutrally derived from the domain value type.
	Secret       bool   `json:"secret"`
	IsCurrent    bool   `json:"isCurrent"`
	LastModified string `json:"lastModified,omitempty"`
}

// ParamDiffResult represents the result of comparing parameters.
type ParamDiffResult struct {
	OldName  string `json:"oldName"`
	NewName  string `json:"newName"`
	OldValue string `json:"oldValue"`
	NewValue string `json:"newValue"`
	// Secret reports whether either version is a SecureString (secret) value, so
	// the diff view masks both sides. A SecureString param is a secret on the
	// value-type axis even though it lives on the param service (#702).
	Secret bool `json:"secret"`
}

// ParamSetResult represents the result of setting a parameter.
type ParamSetResult struct {
	Name      string `json:"name"`
	Version   int64  `json:"version"`
	IsCreated bool   `json:"isCreated"`
}

// ParamDeleteResult represents the result of deleting a parameter.
type ParamDeleteResult struct {
	Name string `json:"name"`
}

// =============================================================================
// Param Methods
// =============================================================================

// ParamList lists parameters. For Azure App Configuration it loads entries
// across ALL namespaces (each carrying its namespace) so the GUI can filter by
// namespace client-side (#425); every other provider uses the neutral
// param.ListUseCase path and leaves Namespace empty.
func (a *App) ParamList(prefix string, recursive bool, withValue bool, filter string) (*ParamListResult, error) {
	store, err := a.paramStore()
	if err != nil {
		return nil, err
	}

	// Azure App Configuration: if the store exposes the cross-namespace lister,
	// list every namespace so each entry carries its own namespace.
	if lister, ok := store.(paramNamespaceLister); ok {
		return a.paramListWithNamespaces(lister, prefix, recursive, withValue, filter)
	}

	uc := &param.ListUseCase{Reader: store}

	result, err := uc.Execute(a.ctx, param.ListInput{
		Prefix:    prefix,
		Recursive: recursive,
		WithValue: withValue,
		Filter:    filter,
	})
	if err != nil {
		return nil, err
	}

	entries := lo.Map(result.Entries, func(e param.ListEntry, _ int) ParamListEntry {
		return ParamListEntry{
			Name:   e.Name,
			Type:   paramtype.Display(e.Type),
			Secret: e.Type == domain.ValueTypeSecret,
			Value:  e.Value,
		}
	})

	return &ParamListResult{Entries: entries}, nil
}

// paramListWithNamespaces builds the list for Azure App Configuration from the
// all-namespaces load, so each entry carries its namespace. The same
// prefix/recursive/regex client-side filtering as param.ListUseCase is applied
// (via param.MatchPrefix); namespace filtering itself is done in the frontend.
func (a *App) paramListWithNamespaces(
	lister paramNamespaceLister, prefix string, recursive, withValue bool, filter string,
) (*ParamListResult, error) {
	var filterRegex *regexp.Regexp

	if filter != "" {
		re, err := regexp.Compile(filter)
		if err != nil {
			return nil, err
		}

		filterRegex = re
	}

	items, err := lister.ListWithNamespaces(a.ctx)
	if err != nil {
		return nil, err
	}

	entries := lo.FilterMap(items, func(item appconfig.KeyNamespace, _ int) (ParamListEntry, bool) {
		if !param.MatchPrefix(item.Key, prefix, recursive) {
			return ParamListEntry{}, false
		}

		if filterRegex != nil && !filterRegex.MatchString(item.Key) {
			return ParamListEntry{}, false
		}

		// App Configuration values are always plaintext (never a secret), so the
		// domain value type is fixed; mirror it into Type/Secret like the SSM path.
		entry := ParamListEntry{
			Name:      item.Key,
			Type:      paramtype.Display(domain.ValueTypePlaintext),
			Secret:    false,
			Namespace: item.Namespace,
		}
		if withValue {
			entry.Value = lo.ToPtr(item.Value)
		}

		return entry, true
	})

	return &ParamListResult{Entries: entries}, nil
}

// ParamShow shows a parameter value. namespace selects the Azure App
// Configuration namespace of the setting (the label axis); empty is the
// null/default namespace and is ignored by every other provider. It must be the
// entry's own namespace so a namespaced setting is read under its own label
// rather than the shared read scope's (which the footer filter never changes).
func (a *App) ParamShow(specStr, namespace string) (*ParamShowResult, error) {
	name, suffix, err := a.parseSpec(provider.KindParam, specStr)
	if err != nil {
		return nil, err
	}

	store, err := a.paramStoreForNamespace(namespace)
	if err != nil {
		return nil, err
	}

	uc := &param.ShowUseCase{Reader: store}

	result, err := uc.Execute(a.ctx, param.ShowInput{Name: name, Suffix: suffix})
	if err != nil {
		return nil, err
	}

	r := &ParamShowResult{
		Name:        result.Name,
		Value:       result.Value,
		Version:     paramVersionNumber(result.Version),
		Type:        paramtype.Display(result.Type),
		Secret:      result.Type == domain.ValueTypeSecret,
		Description: result.Description,
		Tags: lo.Map(result.Tags, func(tag param.ShowTag, _ int) ParamShowTag {
			return ParamShowTag{Key: tag.Key, Value: tag.Value}
		}),
	}
	if result.LastModified != nil {
		r.LastModified = timeutil.FormatRFC3339(*result.LastModified)
		r.BaseModifiedAt = result.LastModified.Format(time.RFC3339Nano)
	}

	return r, nil
}

// ParamLog shows parameter version history. namespace selects the entry's Azure
// App Configuration namespace (empty for the null/default namespace and every
// other provider).
func (a *App) ParamLog(name string, maxResults int32, namespace string) (*ParamLogResult, error) {
	store, err := a.paramStoreForNamespace(namespace)
	if err != nil {
		return nil, err
	}

	uc := &param.LogUseCase{Reader: store}

	result, err := uc.Execute(a.ctx, param.LogInput{
		Name:       name,
		MaxResults: maxResults,
	})
	if err != nil {
		return nil, err
	}

	entries := lo.Map(result.Entries, func(e param.LogEntry, _ int) ParamLogEntry {
		entry := ParamLogEntry{
			Version:   paramVersionNumber(e.Version),
			Value:     e.Value,
			Type:      paramtype.Display(e.Type),
			Secret:    e.Type == domain.ValueTypeSecret,
			IsCurrent: e.IsCurrent,
		}
		if e.LastModified != nil {
			entry.LastModified = timeutil.FormatRFC3339(*e.LastModified)
		}

		return entry
	})

	return &ParamLogResult{Name: result.Name, Entries: entries}, nil
}

// ParamDiff compares two parameter versions. namespace selects the entry's Azure
// App Configuration namespace (empty for the null/default namespace and every
// other provider).
func (a *App) ParamDiff(spec1Str, spec2Str, namespace string) (*ParamDiffResult, error) {
	name1, suffix1, err := a.parseSpec(provider.KindParam, spec1Str)
	if err != nil {
		return nil, err
	}

	name2, suffix2, err := a.parseSpec(provider.KindParam, spec2Str)
	if err != nil {
		return nil, err
	}

	store, err := a.paramStoreForNamespace(namespace)
	if err != nil {
		return nil, err
	}

	uc := &param.DiffUseCase{Reader: store}

	result, err := uc.Execute(a.ctx, param.DiffInput{
		Name1: name1, Suffix1: suffix1,
		Name2: name2, Suffix2: suffix2,
	})
	if err != nil {
		return nil, err
	}

	return &ParamDiffResult{
		OldName:  result.OldName,
		NewName:  result.NewName,
		OldValue: result.OldValue,
		NewValue: result.NewValue,
		Secret:   result.Secret,
	}, nil
}

// ParamSet creates or updates a parameter.
// It first tries to create the parameter; if it already exists, it updates instead.
//
// namespace selects the Azure App Configuration namespace to write under (the
// label axis); empty is the null/default namespace and it is ignored by every
// other provider. It must name a single concrete namespace — a filter value
// (`*` or a `,`-list) is rejected, since a write targets exactly one
// (key, namespace).
//
// description is a human-readable description persisted by providers that
// support it (AWS Param). An empty description preserves the existing one on
// update (a no-op), matching the CLI/adapter contract. Providers without the
// capability (Azure App Configuration) drop it server-side (#767).
func (a *App) ParamSet(name, value, paramType, namespace, description string) (*ParamSetResult, error) {
	namespace, err := a.validateParamNamespace(namespace)
	if err != nil {
		return nil, err
	}

	// Defense in depth: only honor a description where the service persists it.
	// The frontend hides the input without HasDescription, but drop it here too
	// so a stale or forged call cannot smuggle one past the capability gate.
	if !a.serviceCapability(provider.KindParam).HasDescription {
		description = ""
	}

	store, err := a.paramStoreForNamespace(namespace)
	if err != nil {
		return nil, err
	}

	valueType := paramtype.Parse(paramType)

	// Try to create first; if the parameter already exists, update it instead.
	createUC := &param.CreateUseCase{Writer: store, ItemNoun: a.serviceCapability(provider.KindParam).ItemNoun}

	createResult, err := createUC.Execute(a.ctx, param.CreateInput{
		Name:        name,
		Value:       value,
		Type:        valueType,
		Description: description,
	})
	if err == nil {
		return &ParamSetResult{
			Name:      createResult.Name,
			Version:   paramVersionNumber(createResult.Version),
			IsCreated: true,
		}, nil
	}

	if !errors.Is(err, provider.ErrAlreadyExists) {
		return nil, err
	}

	return a.updateParam(store, name, value, paramType, description)
}

// ParamUpdate updates an existing parameter. Unlike ParamSet it reports an error
// when the parameter does not exist, so an edit never creates one again that was
// deleted meanwhile. The arguments are those of ParamSet.
func (a *App) ParamUpdate(name, value, paramType, namespace, description string) (*ParamSetResult, error) {
	namespace, err := a.validateParamNamespace(namespace)
	if err != nil {
		return nil, err
	}

	if !a.serviceCapability(provider.KindParam).HasDescription {
		description = ""
	}

	store, err := a.paramStoreForNamespace(namespace)
	if err != nil {
		return nil, err
	}

	return a.updateParam(store, name, value, paramType, description)
}

// updateParam writes through the store its caller resolved, so that a scope
// switch during a call cannot redirect the write.
func (a *App) updateParam(store provider.Store, name, value, paramType, description string) (*ParamSetResult, error) {
	uc := &param.UpdateUseCase{Store: store, ItemNoun: a.serviceCapability(provider.KindParam).ItemNoun}

	result, err := uc.Execute(a.ctx, param.UpdateInput{
		Name:        name,
		Value:       value,
		Type:        paramtype.Parse(paramType),
		Description: description,
	})
	if err != nil {
		return nil, err
	}

	return &ParamSetResult{
		Name:    result.Name,
		Version: paramVersionNumber(result.Version),
	}, nil
}

// ParamDelete deletes a parameter. namespace selects the entry's Azure App
// Configuration namespace (empty for the null/default namespace and every other
// provider) so a namespaced setting is deleted under its own label, not the
// shared read scope's.
func (a *App) ParamDelete(name, namespace string) (*ParamDeleteResult, error) {
	store, err := a.paramStoreForNamespace(namespace)
	if err != nil {
		return nil, err
	}

	uc := &param.DeleteUseCase{Store: store, ItemNoun: a.serviceCapability(provider.KindParam).ItemNoun}

	result, err := uc.Execute(a.ctx, param.DeleteInput{Name: name})
	if err != nil {
		return nil, err
	}

	return &ParamDeleteResult{Name: result.Name}, nil
}

// ParamAddTag adds or updates a tag on a parameter. namespace selects the entry's
// Azure App Configuration namespace (empty for the null/default namespace and
// every other provider).
func (a *App) ParamAddTag(name, key, value, namespace string) error {
	store, err := a.paramStoreForNamespace(namespace)
	if err != nil {
		return err
	}

	uc := &tagging.UseCase{Tagger: store}

	return uc.Execute(a.ctx, tagging.Input{
		Name: name,
		Add:  map[string]string{key: value},
	})
}

// ParamRemoveTag removes a tag from a parameter. namespace selects the entry's
// Azure App Configuration namespace (empty for the null/default namespace and
// every other provider).
func (a *App) ParamRemoveTag(name, key, namespace string) error {
	store, err := a.paramStoreForNamespace(namespace)
	if err != nil {
		return err
	}

	uc := &tagging.UseCase{Tagger: store}

	return uc.Execute(a.ctx, tagging.Input{
		Name:   name,
		Remove: []string{key},
	})
}

// ParamTypeOptions returns the selectable parameter type display names for the
// current provider (AWS: "String", "SecureString", "StringList"). The frontend
// renders its type dropdown from this list instead of hardcoding SSM strings.
// Only a service with HasValueType has one (AWS SSM); elsewhere values are
// untyped, so the list is empty and the frontend hides the Type dropdown.
func (a *App) ParamTypeOptions() []string {
	if !a.serviceCapability(provider.KindParam).HasValueType {
		return []string{}
	}

	return paramtype.Options()
}

// paramVersionNumber converts a param version id to the integer the bindings
// carry (AWS SSM versions are integers). A non-numeric or empty id — e.g. an
// unversioned Azure App Configuration setting — yields 0.
func paramVersionNumber(id string) int64 {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return 0
	}

	return n
}
