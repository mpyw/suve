//go:build production || dev

package gui

import (
	"time"

	"github.com/samber/lo"

	"github.com/mpyw/suve/internal/domain"
	"github.com/mpyw/suve/internal/provider"
	"github.com/mpyw/suve/internal/timeutil"
	"github.com/mpyw/suve/internal/usecase/secret"
	"github.com/mpyw/suve/internal/usecase/tagging"
)

// errSecretRestoreUnsupported is returned when the active provider does not support
// restoring soft-deleted secrets.
var errSecretRestoreUnsupported = stringError("restore is not supported by this provider")

// =============================================================================
// Secret Types
// =============================================================================

// SecretListResult represents the result of listing secrets.
type SecretListResult struct {
	Entries []SecretListEntry `json:"entries"`
}

// SecretListEntry represents a single secret in the list.
type SecretListEntry struct {
	Name  string  `json:"name"`
	Value *string `json:"value,omitempty"`
}

// SecretShowTag represents a tag key-value pair.
type SecretShowTag struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// SecretExtraField is one provider-specific, display-only detail of a secret
// (domain.Entry.Extra, e.g. the AWS Secrets Manager ARN). The frontend renders
// it verbatim and never interprets it.
type SecretExtraField struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// SecretShowResult represents the result of showing a secret.
//
// Labels and State carry two independent concepts that must NOT be conflated
// (#419): Labels holds a version's movable labels (AWS Secrets Manager's
// AWSCURRENT/AWSPREVIOUS; empty for other providers), while State holds the
// per-version lifecycle state (enabled/disabled/destroyed) for Google Cloud +
// Azure Key Vault (empty for AWS). A version never has both.
type SecretShowResult struct {
	Name        string          `json:"name"`
	Version     string          `json:"version"`
	Labels      []string        `json:"labels"`
	State       string          `json:"state,omitempty"`
	Value       string          `json:"value"`
	Description string          `json:"description,omitempty"`
	CreatedDate string          `json:"createdDate,omitempty"`
	Tags        []SecretShowTag `json:"tags"`
	// Extra is the provider's display-only metadata, in order.
	Extra []SecretExtraField `json:"extra"`
	// BaseModifiedAt is the modified time in full precision, for StagingEdit.
	BaseModifiedAt string `json:"baseModifiedAt,omitempty"`
}

// SecretLogResult represents the result of showing secret history.
type SecretLogResult struct {
	Name    string           `json:"name"`
	Entries []SecretLogEntry `json:"entries"`
}

// SecretLogEntry represents a single version in the history. Labels and State
// are independent, as on SecretShowResult.
type SecretLogEntry struct {
	Version   string   `json:"version"`
	Labels    []string `json:"labels"`
	State     string   `json:"state,omitempty"`
	Value     string   `json:"value"`
	IsCurrent bool     `json:"isCurrent"`
	Created   string   `json:"created,omitempty"`
	// Tags attached to THIS version (Azure Key Vault only; empty otherwise).
	Tags []SecretShowTag `json:"tags"`
}

// SecretCreateResult represents the result of creating a secret.
type SecretCreateResult struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// SecretUpdateResult represents the result of updating a secret.
type SecretUpdateResult struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// SecretDeleteResult represents the result of deleting a secret.
type SecretDeleteResult struct {
	Name         string `json:"name"`
	DeletionDate string `json:"deletionDate,omitempty"`
}

// SecretDiffResult represents the result of comparing secrets.
type SecretDiffResult struct {
	OldName    string `json:"oldName"`
	OldVersion string `json:"oldVersion"`
	OldValue   string `json:"oldValue"`
	NewName    string `json:"newName"`
	NewVersion string `json:"newVersion"`
	NewValue   string `json:"newValue"`
}

// SecretRestoreResult represents the result of restoring a secret.
type SecretRestoreResult struct {
	Name string `json:"name"`
}

// =============================================================================
// Secret Methods
// =============================================================================

// SecretList lists the secrets of the current provider's secret service.
func (a *App) SecretList(prefix string, withValue bool, filter string) (*SecretListResult, error) {
	store, err := a.secretStore()
	if err != nil {
		return nil, err
	}

	uc := &secret.ListUseCase{Reader: store}

	result, err := uc.Execute(a.ctx, secret.ListInput{
		Prefix:    prefix,
		WithValue: withValue,
		Filter:    filter,
	})
	if err != nil {
		return nil, err
	}

	entries := lo.Map(result.Entries, func(e secret.ListEntry, _ int) SecretListEntry {
		return SecretListEntry{
			Name:  e.Name,
			Value: e.Value,
		}
	})

	return &SecretListResult{Entries: entries}, nil
}

// SecretShow shows a secret value.
func (a *App) SecretShow(specStr string) (*SecretShowResult, error) {
	name, suffix, err := a.parseSpec(provider.KindSecret, specStr)
	if err != nil {
		return nil, err
	}

	store, err := a.secretStore()
	if err != nil {
		return nil, err
	}

	uc := &secret.ShowUseCase{Reader: store}

	result, err := uc.Execute(a.ctx, secret.ShowInput{Name: name, Suffix: suffix})
	if err != nil {
		return nil, err
	}

	r := &SecretShowResult{
		Name:        result.Name,
		Version:     result.Version,
		Labels:      result.Labels,
		State:       result.State,
		Value:       result.Value,
		Description: result.Description,
		Tags: lo.Map(result.Tags, func(tag secret.ShowTag, _ int) SecretShowTag {
			return SecretShowTag{Key: tag.Key, Value: tag.Value}
		}),
		Extra: lo.Map(result.Extra, func(f domain.Field, _ int) SecretExtraField {
			return SecretExtraField{Label: f.Label, Value: f.Value}
		}),
	}
	if result.CreatedDate != nil {
		r.CreatedDate = timeutil.FormatRFC3339(*result.CreatedDate)
	}

	if result.Modified != nil {
		r.BaseModifiedAt = result.Modified.Format(time.RFC3339Nano)
	}

	return r, nil
}

// SecretLog shows secret version history.
func (a *App) SecretLog(name string, maxResults int32) (*SecretLogResult, error) {
	store, err := a.secretStore()
	if err != nil {
		return nil, err
	}

	uc := &secret.LogUseCase{Reader: store}

	result, err := uc.Execute(a.ctx, secret.LogInput{
		Name:       name,
		MaxResults: maxResults,
	})
	if err != nil {
		return nil, err
	}

	entries := lo.Map(result.Entries, func(e secret.LogEntry, _ int) SecretLogEntry {
		entry := SecretLogEntry{
			Version:   e.Version,
			Labels:    e.Labels,
			State:     e.State,
			Value:     e.Value,
			IsCurrent: e.IsCurrent,
			Tags: lo.Map(e.Tags, func(tag domain.Tag, _ int) SecretShowTag {
				return SecretShowTag{Key: tag.Key, Value: tag.Value}
			}),
		}
		if e.CreatedDate != nil {
			entry.Created = timeutil.FormatRFC3339(*e.CreatedDate)
		}

		return entry
	})

	return &SecretLogResult{Name: result.Name, Entries: entries}, nil
}

// SecretCreate creates a new secret. description is a human-readable description
// persisted by providers that support it (AWS Secrets Manager, Google Cloud
// Secret Manager); Azure Key Vault drops it server-side (#767).
func (a *App) SecretCreate(name, value, description string) (*SecretCreateResult, error) {
	store, err := a.secretStore()
	if err != nil {
		return nil, err
	}

	if !a.serviceCapability(provider.KindSecret).HasDescription {
		description = ""
	}

	uc := &secret.CreateUseCase{Writer: store}

	result, err := uc.Execute(a.ctx, secret.CreateInput{
		Name:        name,
		Value:       value,
		Description: description,
	})
	if err != nil {
		return nil, err
	}

	return &SecretCreateResult{
		Name:    result.Name,
		Version: result.Version,
	}, nil
}

// SecretUpdate updates an existing secret. An empty description preserves the
// existing one (a no-op), matching the CLI/adapter contract; Azure Key Vault
// drops it server-side (#767). With dropTags, a service with per-version tags does
// not copy the tags and the content type of the current version.
func (a *App) SecretUpdate(name, value, description string, dropTags bool) (*SecretUpdateResult, error) {
	store, err := a.secretStore()
	if err != nil {
		return nil, err
	}

	if !a.serviceCapability(provider.KindSecret).HasDescription {
		description = ""
	}

	uc := &secret.UpdateUseCase{Store: provider.CarryTags(store, dropTags)}

	result, err := uc.Execute(a.ctx, secret.UpdateInput{
		Name:        name,
		Value:       value,
		Description: description,
	})
	if err != nil {
		return nil, err
	}

	return &SecretUpdateResult{
		Name:    result.Name,
		Version: result.Version,
	}, nil
}

// SecretDelete deletes a secret (soft delete; a recovery-window date is
// surfaced only for AWS Secrets Manager — Google Cloud deletes immediately and
// Azure Key Vault retention is governed by vault policy).
func (a *App) SecretDelete(name string, force bool) (*SecretDeleteResult, error) {
	store, err := a.secretStore()
	if err != nil {
		return nil, err
	}

	uc := &secret.DeleteUseCase{Store: store}

	var options []provider.DeleteOption
	if force {
		// Force-delete is AWS Secrets Manager only (mapped to
		// ForceDeleteWithoutRecovery); the frontend hides the checkbox elsewhere
		// (hasForceDelete=false), so force is never set for Key Vault or Google
		// Cloud, which soft-delete/retain by policy instead.
		options = append(options, provider.ForceDelete{})
	}

	result, err := uc.Execute(a.ctx, secret.DeleteInput{
		Name:    name,
		Options: options,
	})
	if err != nil {
		return nil, err
	}

	r := &SecretDeleteResult{
		Name: result.Name,
	}
	// The provider Delete returns only an error; when not forcing, compute the
	// scheduled deletion date client-side (now + AWS default recovery window).
	// Only a service with HasRecoveryWindow (AWS Secrets Manager) has one:
	// Google Cloud deletes immediately and Key Vault retention is governed by
	// vault policy, so a synthetic "recoverable until" date there would be false.
	if !force && a.serviceCapability(provider.KindSecret).HasRecoveryWindow {
		const defaultRecoveryWindowDays = 30

		r.DeletionDate = timeutil.FormatRFC3339(time.Now().AddDate(0, 0, defaultRecoveryWindowDays))
	}

	return r, nil
}

// SecretAddTag adds or updates a tag on a secret.
func (a *App) SecretAddTag(name, key, value string) error {
	store, err := a.secretStore()
	if err != nil {
		return err
	}

	uc := &tagging.UseCase{Tagger: store}

	return uc.Execute(a.ctx, tagging.Input{
		Name: name,
		Add:  map[string]string{key: value},
	})
}

// SecretRemoveTag removes a tag from a secret.
func (a *App) SecretRemoveTag(name, key string) error {
	store, err := a.secretStore()
	if err != nil {
		return err
	}

	uc := &tagging.UseCase{Tagger: store}

	return uc.Execute(a.ctx, tagging.Input{
		Name:   name,
		Remove: []string{key},
	})
}

// SecretDiff compares two secret versions.
func (a *App) SecretDiff(spec1Str, spec2Str string) (*SecretDiffResult, error) {
	name1, suffix1, err := a.parseSpec(provider.KindSecret, spec1Str)
	if err != nil {
		return nil, err
	}

	name2, suffix2, err := a.parseSpec(provider.KindSecret, spec2Str)
	if err != nil {
		return nil, err
	}

	store, err := a.secretStore()
	if err != nil {
		return nil, err
	}

	uc := &secret.DiffUseCase{Reader: store}

	result, err := uc.Execute(a.ctx, secret.DiffInput{
		Name1: name1, Suffix1: suffix1,
		Name2: name2, Suffix2: suffix2,
	})
	if err != nil {
		return nil, err
	}

	return &SecretDiffResult{
		OldName:    result.OldName,
		OldVersion: result.OldVersion,
		OldValue:   result.OldValue,
		NewName:    result.NewName,
		NewVersion: result.NewVersion,
		NewValue:   result.NewValue,
	}, nil
}

// SecretRestore restores a deleted secret.
func (a *App) SecretRestore(name string) (*SecretRestoreResult, error) {
	store, err := a.secretStore()
	if err != nil {
		return nil, err
	}

	restorer, ok := store.(provider.Restorer)
	if !ok {
		return nil, errSecretRestoreUnsupported
	}

	uc := &secret.RestoreUseCase{Restorer: restorer}

	result, err := uc.Execute(a.ctx, secret.RestoreInput{Name: name})
	if err != nil {
		return nil, err
	}

	return &SecretRestoreResult{
		Name: result.Name,
	}, nil
}
