// Package secretsmanager implements the provider.Store and provider.Restorer
// contracts for AWS Secrets Manager. It confines all
// Secrets Manager SDK types to this package: version/label/shift resolution
// lives here, so AWS staging labels (AWSCURRENT etc.) never leak past this
// boundary. Spec PARSING stays generic via version.AWSSecretsManager.Parse.
package secretsmanager

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	secretsmanagersdk "github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"
	"github.com/samber/lo"

	"github.com/mpyw/suve/internal/debug"
	"github.com/mpyw/suve/internal/domain"
	"github.com/mpyw/suve/internal/provider"
	"github.com/mpyw/suve/internal/version"
)

// Client is the narrow Secrets Manager surface this adapter needs. The concrete
// *secretsmanager.Client satisfies it; tests provide their own mock.
//
//nolint:interfacebloat // mirrors the Secrets Manager operations this adapter uses; splitting adds no value
type Client interface {
	GetSecretValue(
		ctx context.Context, params *secretsmanagersdk.GetSecretValueInput, optFns ...func(*secretsmanagersdk.Options),
	) (*secretsmanagersdk.GetSecretValueOutput, error)
	ListSecretVersionIds(
		ctx context.Context, params *secretsmanagersdk.ListSecretVersionIdsInput, optFns ...func(*secretsmanagersdk.Options),
	) (*secretsmanagersdk.ListSecretVersionIdsOutput, error)
	DescribeSecret(
		ctx context.Context, params *secretsmanagersdk.DescribeSecretInput, optFns ...func(*secretsmanagersdk.Options),
	) (*secretsmanagersdk.DescribeSecretOutput, error)
	CreateSecret(
		ctx context.Context, params *secretsmanagersdk.CreateSecretInput, optFns ...func(*secretsmanagersdk.Options),
	) (*secretsmanagersdk.CreateSecretOutput, error)
	UpdateSecret(
		ctx context.Context, params *secretsmanagersdk.UpdateSecretInput, optFns ...func(*secretsmanagersdk.Options),
	) (*secretsmanagersdk.UpdateSecretOutput, error)
	RotateSecret(
		ctx context.Context, params *secretsmanagersdk.RotateSecretInput, optFns ...func(*secretsmanagersdk.Options),
	) (*secretsmanagersdk.RotateSecretOutput, error)
	DeleteSecret(
		ctx context.Context, params *secretsmanagersdk.DeleteSecretInput, optFns ...func(*secretsmanagersdk.Options),
	) (*secretsmanagersdk.DeleteSecretOutput, error)
	RestoreSecret(
		ctx context.Context, params *secretsmanagersdk.RestoreSecretInput, optFns ...func(*secretsmanagersdk.Options),
	) (*secretsmanagersdk.RestoreSecretOutput, error)
	TagResource(
		ctx context.Context, params *secretsmanagersdk.TagResourceInput, optFns ...func(*secretsmanagersdk.Options),
	) (*secretsmanagersdk.TagResourceOutput, error)
	UntagResource(
		ctx context.Context, params *secretsmanagersdk.UntagResourceInput, optFns ...func(*secretsmanagersdk.Options),
	) (*secretsmanagersdk.UntagResourceOutput, error)
	ListSecrets(
		ctx context.Context, params *secretsmanagersdk.ListSecretsInput, optFns ...func(*secretsmanagersdk.Options),
	) (*secretsmanagersdk.ListSecretsOutput, error)
}

// Store is the Secrets Manager implementation of provider.Store (+ Restorer).
type Store struct {
	client Client
}

// Compile-time assertions that Store implements the provider contracts.
var (
	_ provider.Store    = (*Store)(nil)
	_ provider.Restorer = (*Store)(nil)
)

// New builds a Store backed by the given Secrets Manager client.
func New(client Client) *Store {
	return &Store{client: client}
}

// Resolve parses the version spec (generic) and resolves it (AWS-specific) to
// an opaque VersionRef holding a concrete version ID. Staging labels
// (:AWSCURRENT etc.) and ~shift are resolved here against ListSecretVersionIds,
// so no AWS label escapes this package. An empty/latest spec resolves to the
// latest ref (empty id).
func (s *Store) Resolve(ctx context.Context, name, spec string) (provider.VersionRef, error) {
	parsed, err := version.AWSSecretsManager.Parse(name + spec)
	if err != nil {
		return provider.VersionRef{}, err
	}

	// Fast paths that need no listing.
	if !parsed.HasShift() {
		switch {
		case parsed.Absolute.ID != nil:
			return provider.NewVersionRef(*parsed.Absolute.ID), nil
		case parsed.Absolute.Label == nil:
			// No absolute spec at all: latest/current.
			return provider.NewVersionRef(""), nil
		}
	}

	// Label resolution and/or shift require the full version list.
	list, err := s.listAllVersions(ctx, name)
	if err != nil {
		return provider.VersionRef{}, fmt.Errorf("failed to list versions: %w", err)
	}

	if len(list) == 0 {
		return provider.VersionRef{}, fmt.Errorf("secret not found or has no versions: %s", name)
	}

	sortNewestFirst(list)

	baseIdx, err := baseIndex(list, parsed.Absolute)
	if err != nil {
		return provider.VersionRef{}, err
	}

	targetIdx := baseIdx + parsed.Shift
	if targetIdx < 0 || targetIdx >= len(list) {
		return provider.VersionRef{}, fmt.Errorf("version shift out of range: ~%d", parsed.Shift)
	}

	return provider.NewVersionRef(aws.ToString(list[targetIdx].VersionId)), nil
}

// listAllVersions returns every version of the secret, INCLUDING deprecated
// (unlabeled) versions, paging through ListSecretVersionIds.
//
// Without IncludeDeprecated the API returns only versions that still carry a
// staging label (typically AWSCURRENT/AWSPREVIOUS/AWSPENDING), hiding retained
// but unlabeled versions from history and from ~shift resolution even though
// they remain fetchable by version ID. Pagination is mandatory once deprecated
// versions are included, as the list can span multiple pages.
func (s *Store) listAllVersions(ctx context.Context, name string) ([]types.SecretVersionsListEntry, error) {
	var (
		all   []types.SecretVersionsListEntry
		token *string
	)

	for {
		out, err := s.client.ListSecretVersionIds(ctx, &secretsmanagersdk.ListSecretVersionIdsInput{
			SecretId:          aws.String(name),
			IncludeDeprecated: aws.Bool(true),
			NextToken:         token,
		})
		if err != nil {
			if _, ok := errors.AsType[*types.ResourceNotFoundException](err); ok {
				return nil, fmt.Errorf("%w: %s", provider.ErrNotFound, name)
			}

			return nil, err
		}

		all = append(all, out.Versions...)

		if aws.ToString(out.NextToken) == "" {
			break
		}

		token = out.NextToken
	}

	return all, nil
}

// baseIndex finds the starting index in a newest-first version list for the
// given absolute spec (version ID or staging label).
//
// With NO absolute spec, a bare `~N` counts back from whatever the bare name
// resolves to — the AWSCURRENT version (GetSecretValue with no VersionId) — NOT
// the newest-by-CreatedDate entry. During an in-progress rotation AWSPENDING is
// the newest-created version, so anchoring at index 0 would make `~1` skip past
// AWSCURRENT (and leave AWSPREVIOUS unreachable). Anchor at AWSCURRENT instead,
// falling back to index 0 only if no version carries that label.
func baseIndex(list []types.SecretVersionsListEntry, abs version.OpaqueAbsolute) (int, error) {
	switch {
	case abs.ID != nil:
		_, idx, found := lo.FindIndexOf(list, func(v types.SecretVersionsListEntry) bool {
			return aws.ToString(v.VersionId) == *abs.ID
		})
		if !found {
			return 0, fmt.Errorf("version ID not found: %s", *abs.ID)
		}

		return idx, nil
	case abs.Label != nil:
		_, idx, found := lo.FindIndexOf(list, func(v types.SecretVersionsListEntry) bool {
			return slices.Contains(v.VersionStages, *abs.Label)
		})
		if !found {
			return 0, fmt.Errorf("version label not found: %s", *abs.Label)
		}

		return idx, nil
	default:
		_, idx, found := lo.FindIndexOf(list, func(v types.SecretVersionsListEntry) bool {
			return slices.Contains(v.VersionStages, "AWSCURRENT")
		})
		if !found {
			return 0, nil
		}

		return idx, nil
	}
}

// sortNewestFirst sorts version entries by creation date, newest first.
func sortNewestFirst(list []types.SecretVersionsListEntry) {
	// Newest CreatedDate first, with a deterministic version-id tie-break.
	// CreatedDate has millisecond resolution and the API returns versions
	// unordered, so equal timestamps (e.g. a batched apply) would otherwise sort
	// randomly under the old non-stable sort.Slice — making ~N and log ordering
	// non-deterministic.
	sort.SliceStable(list, func(i, j int) bool {
		ci, cj := list[i].CreatedDate, list[j].CreatedDate

		switch {
		case ci == nil && cj == nil:
			return aws.ToString(list[i].VersionId) > aws.ToString(list[j].VersionId)
		case ci == nil:
			return false
		case cj == nil:
			return true
		case ci.Equal(*cj):
			return aws.ToString(list[i].VersionId) > aws.ToString(list[j].VersionId)
		default:
			return ci.After(*cj)
		}
	})
}

// Get retrieves the secret at the given ref (current when ref is latest) and
// maps it to a domain.Entry with description and tags. Type is always secret.
func (s *Store) Get(ctx context.Context, name string, ref provider.VersionRef) (*domain.Entry, error) {
	input := &secretsmanagersdk.GetSecretValueInput{
		SecretId: aws.String(name),
	}
	if !ref.IsLatest() {
		input.VersionId = aws.String(ref.ID())
	}

	out, err := s.client.GetSecretValue(ctx, input)
	if err != nil {
		if _, ok := errors.AsType[*types.ResourceNotFoundException](err); ok {
			return nil, fmt.Errorf("%w: %s", provider.ErrNotFound, name)
		}

		if isPendingDeletion(err) {
			return nil, pendingDeletionError(name, err)
		}

		return nil, fmt.Errorf("failed to get secret value: %w", err)
	}

	// A secret stored via SecretBinary (SecretString nil) has no text form. Mapping
	// it through aws.ToString would silently yield an empty value with no error,
	// which misrepresents a non-empty secret and lets a staged string edit clobber
	// it on apply. Reject it explicitly instead (#469).
	if out.SecretString == nil && len(out.SecretBinary) > 0 {
		return nil, fmt.Errorf("%w: %s", provider.ErrBinaryValue, name)
	}

	entry := &domain.Entry{
		Name:  aws.ToString(out.Name),
		Value: aws.ToString(out.SecretString),
		Type:  domain.ValueTypeSecret,
		Version: domain.Version{
			ID:      aws.ToString(out.VersionId),
			Labels:  out.VersionStages,
			Created: out.CreatedDate,
		},
		Modified: out.CreatedDate,
		Extra:    []domain.Field{{Label: "ARN", Value: aws.ToString(out.ARN)}},
	}

	// Description and tags are best-effort via DescribeSecret.
	desc, err := s.client.DescribeSecret(ctx, &secretsmanagersdk.DescribeSecretInput{
		SecretId: aws.String(name),
	})
	if err == nil && desc != nil {
		entry.Description = aws.ToString(desc.Description)
		entry.Tags = mapTags(desc.Tags)
		entry.TagsKnown = true
	}

	return entry, nil
}

// History returns the secret's version history, newest first, including
// deprecated (unlabeled) versions. The current version is the one carrying the
// AWSCURRENT staging label (membership, not position, so it stays correct even
// when the version carries extra custom labels, #317); a history without it
// falls back to the newest version.
func (s *Store) History(ctx context.Context, name string) ([]domain.Version, error) {
	list, err := s.listAllVersions(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("failed to list secret versions: %w", err)
	}

	sortNewestFirst(list)

	versions := lo.Map(list, func(v types.SecretVersionsListEntry, _ int) domain.Version {
		return domain.Version{
			ID:      aws.ToString(v.VersionId),
			Labels:  v.VersionStages,
			Current: slices.Contains(v.VersionStages, "AWSCURRENT"),
			Created: v.CreatedDate,
		}
	})

	if len(versions) > 0 && !slices.ContainsFunc(versions, func(v domain.Version) bool { return v.Current }) {
		versions[0].Current = true
	}

	return versions, nil
}

// List returns the names of all secrets, paging through ListSecrets.
func (s *Store) List(ctx context.Context) ([]string, error) {
	d := debug.From(ctx)

	var (
		names []string
		token *string
		pages int
	)

	for {
		out, err := s.client.ListSecrets(ctx, &secretsmanagersdk.ListSecretsInput{
			NextToken: token,
		})
		if err != nil {
			return nil, fmt.Errorf("failed to list secrets: %w", err)
		}

		pages++
		d.Logf("aws secretsmanager: ListSecrets page %d -> %d secrets\n", pages, len(out.SecretList))

		for _, sec := range out.SecretList {
			names = append(names, aws.ToString(sec.Name))
		}

		if aws.ToString(out.NextToken) == "" {
			break
		}

		token = out.NextToken
	}

	// The total makes a successful-but-empty result (wrong region/account)
	// visible at a glance, which a bodyless HTTP log cannot.
	d.Logf("aws secretsmanager: ListSecrets total %d secrets in %d page(s)\n", len(names), pages)

	return names, nil
}

// Create creates a new secret and returns the resulting version. It returns a
// wrapped provider.ErrAlreadyExists if the secret already exists (it never
// writes a new version of an existing secret). The valueType is ignored
// (Secrets Manager values are always secret).
func (s *Store) Create(
	ctx context.Context, name, value string, _ domain.ValueType, description string, opts ...provider.WriteOption,
) (domain.Version, error) {
	input := &secretsmanagersdk.CreateSecretInput{
		Name:         aws.String(name),
		SecretString: aws.String(value),
	}
	if description != "" {
		input.Description = aws.String(description)
	}

	applyCreateOptions(input, opts)

	created, err := s.client.CreateSecret(ctx, input)
	if err != nil {
		if _, ok := errors.AsType[*types.ResourceExistsException](err); ok {
			return domain.Version{}, fmt.Errorf("%w: %s", provider.ErrAlreadyExists, name)
		}

		if isPendingDeletion(err) {
			return domain.Version{}, pendingDeletionError(name, err)
		}

		return domain.Version{}, fmt.Errorf("failed to create secret: %w", err)
	}

	if err := s.applyRotation(ctx, name, opts); err != nil {
		return domain.Version{}, err
	}

	return domain.Version{ID: aws.ToString(created.VersionId)}, nil
}

// Put updates the secret (new version + metadata) if it exists, or creates it
// otherwise. The valueType is ignored (Secrets Manager values are always
// secret). On an existing secret the description is updated as well (via
// UpdateSecret), unlike Create which is create-only.
//
// UpdateSecret goes first so an update needs only secretsmanager:UpdateSecret:
// IAM checks CreateSecret before the service checks existence, so a
// create-first order would fail with AccessDenied for update-only principals.
func (s *Store) Put(
	ctx context.Context, name, value string, valueType domain.ValueType, description string, opts ...provider.WriteOption,
) (domain.Version, error) {
	updateInput := &secretsmanagersdk.UpdateSecretInput{
		SecretId:     aws.String(name),
		SecretString: aws.String(value),
	}
	if description != "" {
		updateInput.Description = aws.String(description)
	}

	applyUpdateOptions(updateInput, opts)

	updated, err := s.client.UpdateSecret(ctx, updateInput)
	if err != nil {
		// Not found: create it (Create applies rotation itself).
		if _, ok := errors.AsType[*types.ResourceNotFoundException](err); ok {
			return s.Create(ctx, name, value, valueType, description, opts...)
		}

		if isPendingDeletion(err) {
			return domain.Version{}, pendingDeletionError(name, err)
		}

		return domain.Version{}, fmt.Errorf("failed to update secret: %w", err)
	}

	if err := s.applyRotation(ctx, name, opts); err != nil {
		return domain.Version{}, err
	}

	return domain.Version{ID: aws.ToString(updated.VersionId)}, nil
}

// isPendingDeletion reports whether err is the InvalidRequestException Secrets
// Manager returns for a secret scheduled for deletion ("... marked for
// deletion" on reads and updates, "... already scheduled for deletion" on
// create; localstack says "... currently marked deleted"). The exception type
// alone also covers unrelated invalid requests, so the message decides.
func isPendingDeletion(err error) bool {
	e, ok := errors.AsType[*types.InvalidRequestException](err)
	if !ok {
		return false
	}

	msg := e.ErrorMessage()

	return strings.Contains(msg, "for deletion") || strings.Contains(msg, "marked deleted")
}

// pendingDeletionError wraps provider.ErrPendingDeletion with the name, a
// restore hint and the service error.
func pendingDeletionError(name string, err error) error {
	return fmt.Errorf("%w: %s (run `secret restore` to recover it): %w", provider.ErrPendingDeletion, name, err)
}

// Delete schedules a secret for deletion. DeleteOptions select immediate
// deletion (ForceDelete) or a custom recovery window (RecoveryWindow); with no
// options the AWS default recovery window applies.
func (s *Store) Delete(ctx context.Context, name string, opts ...provider.DeleteOption) error {
	input := &secretsmanagersdk.DeleteSecretInput{
		SecretId: aws.String(name),
	}

	applyDeleteOptions(input, opts)

	_, err := s.client.DeleteSecret(ctx, input)
	if err != nil {
		if _, ok := errors.AsType[*types.ResourceNotFoundException](err); ok {
			return fmt.Errorf("%w: %s", provider.ErrNotFound, name)
		}

		if isPendingDeletion(err) {
			return pendingDeletionError(name, err)
		}

		return fmt.Errorf("failed to delete secret: %w", err)
	}

	return nil
}

// Restore cancels a pending deletion for a secret.
func (s *Store) Restore(ctx context.Context, name string) error {
	_, err := s.client.RestoreSecret(ctx, &secretsmanagersdk.RestoreSecretInput{
		SecretId: aws.String(name),
	})
	if err != nil {
		if _, ok := errors.AsType[*types.ResourceNotFoundException](err); ok {
			return fmt.Errorf("%w: %s", provider.ErrNotFound, name)
		}

		return fmt.Errorf("failed to restore secret: %w", err)
	}

	return nil
}

// Tag adds or updates tags on a secret.
func (s *Store) Tag(ctx context.Context, name string, add map[string]string) error {
	if len(add) == 0 {
		return nil
	}

	tags := lo.MapToSlice(add, func(k, v string) types.Tag {
		return types.Tag{Key: aws.String(k), Value: aws.String(v)}
	})

	_, err := s.client.TagResource(ctx, &secretsmanagersdk.TagResourceInput{
		SecretId: aws.String(name),
		Tags:     tags,
	})
	if err != nil {
		return fmt.Errorf("failed to add tags: %w", err)
	}

	return nil
}

// Untag removes tags (by key) from a secret.
func (s *Store) Untag(ctx context.Context, name string, keys []string) error {
	if len(keys) == 0 {
		return nil
	}

	_, err := s.client.UntagResource(ctx, &secretsmanagersdk.UntagResourceInput{
		SecretId: aws.String(name),
		TagKeys:  keys,
	})
	if err != nil {
		return fmt.Errorf("failed to remove tags: %w", err)
	}

	return nil
}

// applyRotation issues a RotateSecret request when a RotationRules option with a
// non-zero interval was provided; otherwise it is a no-op.
func (s *Store) applyRotation(ctx context.Context, name string, opts []provider.WriteOption) error {
	rules, ok := rotationOption(opts)
	if !ok {
		return nil
	}

	if _, err := s.client.RotateSecret(ctx, rotationInput(name, rules)); err != nil {
		return fmt.Errorf("failed to configure secret rotation: %w", err)
	}

	return nil
}

// mapTags maps Secrets Manager tags to provider-neutral domain tags.
func mapTags(tags []types.Tag) []domain.Tag {
	if len(tags) == 0 {
		return nil
	}

	return lo.Map(tags, func(t types.Tag, _ int) domain.Tag {
		return domain.Tag{Key: aws.ToString(t.Key), Value: aws.ToString(t.Value)}
	})
}

// versionIDDisplayLength is the number of characters to display for version IDs.
const versionIDDisplayLength = 8

// TruncateVersionID truncates a version ID to a readable short form for
// display. Secrets Manager version IDs are UUIDs, which are long; this gives a
// short form similar to a git commit hash.
func TruncateVersionID(id string) string {
	if len(id) > versionIDDisplayLength {
		return id[:versionIDDisplayLength]
	}

	return id
}

// KMSKeyID sets the KMS key (ID or ARN) used to encrypt the secret value. It
// implements provider.WriteOption.
type KMSKeyID struct {
	provider.WriteOptionMarker

	Value string
}

// RotationRules configures automatic rotation for the secret. It is modeled
// minimally (rotation interval in days); it implements provider.WriteOption.
type RotationRules struct {
	provider.WriteOptionMarker

	// AutomaticallyAfterDays is the number of days between automatic rotations.
	// A zero value leaves rotation unconfigured.
	AutomaticallyAfterDays int64
}

// RecoveryWindow sets the number of days AWS retains the secret before
// permanent deletion. It implements provider.DeleteOption.
type RecoveryWindow struct {
	provider.DeleteOptionMarker

	Days int64
}

// Compile-time assertions that the secret options satisfy the markers.
var (
	_ provider.WriteOption  = KMSKeyID{}
	_ provider.WriteOption  = RotationRules{}
	_ provider.DeleteOption = RecoveryWindow{}
)

// applyCreateOptions folds recognized WriteOptions onto a CreateSecretInput.
func applyCreateOptions(input *secretsmanagersdk.CreateSecretInput, opts []provider.WriteOption) {
	for _, opt := range opts {
		if k, ok := opt.(KMSKeyID); ok && k.Value != "" {
			input.KmsKeyId = aws.String(k.Value)
		}
	}
}

// applyUpdateOptions folds recognized WriteOptions onto an UpdateSecretInput.
func applyUpdateOptions(input *secretsmanagersdk.UpdateSecretInput, opts []provider.WriteOption) {
	for _, opt := range opts {
		if k, ok := opt.(KMSKeyID); ok && k.Value != "" {
			input.KmsKeyId = aws.String(k.Value)
		}
	}
}

// rotationOption returns the RotationRules option if one with a non-zero
// interval was provided, so callers can issue a RotateSecret request.
func rotationOption(opts []provider.WriteOption) (RotationRules, bool) {
	for _, opt := range opts {
		if r, ok := opt.(RotationRules); ok && r.AutomaticallyAfterDays > 0 {
			return r, true
		}
	}

	return RotationRules{}, false
}

// applyDeleteOptions folds recognized DeleteOptions onto a DeleteSecretInput.
func applyDeleteOptions(input *secretsmanagersdk.DeleteSecretInput, opts []provider.DeleteOption) {
	for _, opt := range opts {
		switch o := opt.(type) {
		case provider.ForceDelete:
			input.ForceDeleteWithoutRecovery = aws.Bool(true)
		case RecoveryWindow:
			if o.Days > 0 {
				input.RecoveryWindowInDays = aws.Int64(o.Days)
			}
		}
	}
}

// rotationInput builds a RotateSecretInput for the given secret and rules.
func rotationInput(name string, rules RotationRules) *secretsmanagersdk.RotateSecretInput {
	return &secretsmanagersdk.RotateSecretInput{
		SecretId: aws.String(name),
		RotationRules: &types.RotationRulesType{
			AutomaticallyAfterDays: aws.Int64(rules.AutomaticallyAfterDays),
		},
	}
}
