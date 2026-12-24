// keyvault.go is this package's subject: the adapter Store and the Client port it
// drives. Core, so that keyvault.Store does not have to become keyvault.KeyvaultStore.
//declscope:core

// Package keyvault implements the provider.Store contract (Reader/Writer/Tagger)
// for Azure Key Vault secrets. It confines all Key Vault SDK types to this
// package: opaque version-id resolution and tag read-modify-write live here, so
// no Azure type escapes the provider seam. Spec PARSING stays generic via
// version.AzureKeyVault.Parse.
//
// Azure Key Vault differs from AWS Secrets Manager in ways that shape this
// adapter:
//
//   - Versions are opaque strings (32-character hex ids) or the empty "current"
//     alias; there are no staging labels (a ":LABEL" spec is rejected by
//     version.AzureKeyVault).
//   - There is no create-only API: SetSecret always creates a new version. To
//     honor Create's create-only contract this adapter probes with GetSecret
//     first and reports provider.ErrAlreadyExists when the secret exists. This
//     check-then-set is inherently racy; a concurrent create is not detected.
//   - Tags live on a secret version and are mutated via an UpdateSecretProperties
//     read-modify-write against the current version, read from the version
//     list so a disabled latest version can still be tagged.
//   - A new version starts without tags and content type, so Put copies those of the
//     current version. Other attributes (expiry, enabled) are not copied.
package keyvault

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/security/keyvault/azsecrets"
	"github.com/samber/lo"
	"github.com/samber/lo/it"

	"github.com/mpyw/suve/internal/debug"
	"github.com/mpyw/suve/internal/domain"
	"github.com/mpyw/suve/internal/maputil"
	"github.com/mpyw/suve/internal/provider"
	"github.com/mpyw/suve/internal/version"
)

// Client is the narrow Key Vault secrets surface this adapter needs. The list
// methods return drained slices rather than the SDK's pagers so tests can mock
// the interface trivially; the production adapter (see WrapClient) confines the pager
// draining and the concrete *azsecrets.Client to this package.
type Client interface {
	GetSecret(ctx context.Context, name, version string) (azsecrets.GetSecretResponse, error)
	SetSecret(
		ctx context.Context, name string, params azsecrets.SetSecretParameters,
	) (azsecrets.SetSecretResponse, error)
	DeleteSecret(ctx context.Context, name string) (azsecrets.DeleteSecretResponse, error)
	RecoverDeletedSecret(ctx context.Context, name string) (azsecrets.RecoverDeletedSecretResponse, error)
	UpdateSecretProperties(
		ctx context.Context, name, version string, params azsecrets.UpdateSecretPropertiesParameters,
	) (azsecrets.UpdateSecretPropertiesResponse, error)
	ListSecretProperties(ctx context.Context) ([]*azsecrets.SecretProperties, error)
	ListSecretPropertiesVersions(ctx context.Context, name string) ([]*azsecrets.SecretProperties, error)
}

// Store is the Key Vault implementation of provider.Store. It also implements
// the optional Restorer capability (soft-delete recovery).
type Store struct {
	client Client
	// dropTags makes Put write the value only (see WithoutTagCarry).
	dropTags bool
}

// Compile-time assertions that Store implements the provider contract and the
// optional Restorer capability (soft-delete recovery).
var (
	_ provider.Store      = (*Store)(nil)
	_ provider.Restorer   = (*Store)(nil)
	_ provider.TagUpdater = (*Store)(nil)
	_ provider.TagCarrier = (*Store)(nil)
)

// New builds a Store backed by the given client.
func New(client Client) *Store {
	return &Store{client: client}
}

// WithoutTagCarry returns the store with a Put that writes the value only.
func (s *Store) WithoutTagCarry() provider.Store {
	return &Store{client: s.client, dropTags: true}
}

// secretVersion is a provider-neutral snapshot of one Key Vault secret version,
// extracted from the SDK's SecretProperties so ordering and shifting logic never
// touch Azure types directly.
type secretVersion struct {
	id      string
	created *time.Time
	enabled bool
	tags    []domain.Tag
	// contentType is nil when the version has none.
	contentType *string
}

// Resolve parses the version spec (generic) and resolves it to an opaque
// VersionRef holding the version id (or "" for the current version). A ~shift is
// applied by walking the versions newest-first; a "#<id>" without a shift needs
// no listing. A ":LABEL" spec is rejected by version.AzureKeyVault.Parse.
func (s *Store) Resolve(ctx context.Context, name, spec string) (provider.VersionRef, error) {
	parsed, err := version.AzureKeyVault.Parse(name + spec)
	if err != nil {
		return provider.VersionRef{}, err
	}

	if !parsed.HasShift() {
		if parsed.Absolute.ID != nil {
			return provider.NewVersionRef(*parsed.Absolute.ID), nil
		}

		// No absolute spec: current version.
		return provider.NewVersionRef(""), nil
	}

	// A shift requires the version list, newest first.
	versions, err := s.versionsNewestFirst(ctx, name)
	if err != nil {
		return provider.VersionRef{}, err
	}

	if len(versions) == 0 {
		return provider.VersionRef{}, fmt.Errorf("secret has no versions: %s", name)
	}

	baseIdx := 0

	if parsed.Absolute.ID != nil {
		want := *parsed.Absolute.ID

		_, idx, found := lo.FindIndexOf(versions, func(v secretVersion) bool {
			return v.id == want
		})
		if !found {
			return provider.VersionRef{}, fmt.Errorf("version not found: %s", want)
		}

		baseIdx = idx
	}

	targetIdx := baseIdx + parsed.Shift
	if targetIdx < 0 || targetIdx >= len(versions) {
		return provider.VersionRef{}, fmt.Errorf("version shift out of range: ~%d", parsed.Shift)
	}

	return provider.NewVersionRef(versions[targetIdx].id), nil
}

// versionsNewestFirst lists the secret's versions sorted by creation time,
// newest first.
func (s *Store) versionsNewestFirst(ctx context.Context, name string) ([]secretVersion, error) {
	props, err := s.client.ListSecretPropertiesVersions(ctx, name)
	if err != nil {
		return nil, mapError(err, name, "list secret versions")
	}

	versions := lo.Map(props, func(p *azsecrets.SecretProperties, _ int) secretVersion {
		return toSecretVersion(p)
	})

	sortNewestFirst(versions)

	return s.servedFirst(ctx, name, versions), nil
}

// servedFirst moves the version Key Vault serves as current to index 0 when the
// newest versions share a creation time. Timestamps have only 1-second
// resolution, so sortNewestFirst's id tie-break is deterministic but may put a
// version first that the service does not serve. Only then does this ask the
// service (an unversioned GetSecret) which one it serves. If that call fails
// (for example 403 when the served version is disabled), the sort order stays.
// Ties deeper in the history stay ordered by id: the API gives no order there.
func (s *Store) servedFirst(ctx context.Context, name string, versions []secretVersion) []secretVersion {
	if len(versions) < 2 || !sameCreated(versions[0].created, versions[1].created) {
		return versions
	}

	resp, err := s.client.GetSecret(ctx, name, "")
	if err != nil {
		debug.From(ctx).Logf("azure keyvault: GetSecret %s for the tie-break failed, keeping id order: %v\n", name, err)

		return versions
	}

	served := versionID(resp.ID)

	_, idx, found := lo.FindIndexOf(versions, func(v secretVersion) bool {
		return v.id == served && sameCreated(v.created, versions[0].created)
	})
	if !found || idx == 0 {
		return versions
	}

	return slices.Concat([]secretVersion{versions[idx]}, versions[:idx], versions[idx+1:])
}

// sameCreated reports whether two creation times are equal (both nil counts as
// equal, since sortNewestFirst orders those by id too).
func sameCreated(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}

	return a.Equal(*b)
}

// Get retrieves the secret value at the given ref (current when ref is latest)
// and maps it to a domain.Entry. Type is always secret; the opaque version id
// and creation time populate Version; the secret's tags become Tags.
func (s *Store) Get(ctx context.Context, name string, ref provider.VersionRef) (*domain.Entry, error) {
	resp, err := s.client.GetSecret(ctx, name, ref.ID())
	if err != nil {
		return nil, mapError(err, name, "get secret")
	}

	entry := &domain.Entry{
		Name:  name,
		Value: lo.FromPtr(resp.Value),
		Type:  domain.ValueTypeSecret,
		Version: domain.Version{
			ID: versionID(resp.ID),
		},
		Tags:      mapTags(resp.Tags),
		TagsKnown: true,
	}

	if attr := resp.Attributes; attr != nil {
		entry.Version.Created = attr.Created
		entry.Version.State = enabledLabel(attr.Enabled)
		entry.Modified = attr.Updated
	}

	return entry, nil
}

// History returns the secret's version history, newest first. The per-version
// enabled/disabled state is surfaced in the neutral Version.State for display.
// The first version is the current one: the newest, and on a same-second tie
// the one an unversioned Get serves (see servedFirst).
func (s *Store) History(ctx context.Context, name string) ([]domain.Version, error) {
	versions, err := s.versionsNewestFirst(ctx, name)
	if err != nil {
		return nil, err
	}

	return lo.Map(versions, func(v secretVersion, i int) domain.Version {
		return domain.Version{
			ID:      v.id,
			State:   boolLabel(v.enabled),
			Current: i == 0,
			Created: v.created,
			Tags:    v.tags,
		}
	}), nil
}

// List returns the short names of all secrets in the vault.
func (s *Store) List(ctx context.Context) ([]string, error) {
	props, err := s.client.ListSecretProperties(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to list secrets: %w", err)
	}

	// The total makes a successful-but-empty result (wrong vault) visible at a
	// glance, which a bodyless HTTP log cannot.
	debug.From(ctx).Logf("azure keyvault: ListSecretProperties -> %d secrets\n", len(props))

	return lo.Map(props, func(p *azsecrets.SecretProperties, _ int) string {
		return secretName(p.ID)
	}), nil
}

// Create creates a new secret (create-only) and returns the resulting version.
// Key Vault has no create-only API, so this probes with GetSecret first and
// returns a wrapped provider.ErrAlreadyExists if the secret already exists (see
// the package doc for the inherent race). The valueType and description are
// ignored (Key Vault values are always secret and carry no description field).
func (s *Store) Create(
	ctx context.Context, name, value string, _ domain.ValueType, _ string, _ ...provider.WriteOption,
) (domain.Version, error) {
	_, err := s.client.GetSecret(ctx, name, "")

	switch {
	case err == nil:
		return domain.Version{}, fmt.Errorf("%w: %s", provider.ErrAlreadyExists, name)
	case !isNotFound(err):
		return domain.Version{}, fmt.Errorf("failed to check secret existence: %w", err)
	}

	return s.setSecret(ctx, name, azsecrets.SetSecretParameters{Value: lo.ToPtr(value)})
}

// Put adds a new version to the secret (upsert) and returns the resulting
// version. The new version gets the tags and the content type of the current one.
// When they cannot be read, Put writes nothing. The valueType and description are
// ignored.
func (s *Store) Put(
	ctx context.Context, name, value string, _ domain.ValueType, _ string, _ ...provider.WriteOption,
) (domain.Version, error) {
	params := azsecrets.SetSecretParameters{Value: lo.ToPtr(value)}

	if !s.dropTags {
		var err error
		if params.Tags, params.ContentType, err = s.carried(ctx, name); err != nil {
			return domain.Version{}, fmt.Errorf(
				"nothing was written: cannot read the tags of %s, and the new version would lose them "+
					"(--no-keep-tags, or turning off \"Keep tags and content type\" in the GUI or the TUI, "+
					"writes it without them): %w", name, err,
			)
		}
	}

	return s.setSecret(ctx, name, params)
}

// carried reads what Put copies to the new version. A secret that does not exist
// has nothing to copy. Without the permission to read values, or when the current
// version is disabled, only the version list has the tags.
func (s *Store) carried(ctx context.Context, name string) (map[string]*string, *string, error) {
	resp, err := s.client.GetSecret(ctx, name, "")
	if err == nil {
		return resp.Tags, resp.ContentType, nil
	}

	if isNotFound(err) {
		return nil, nil, nil
	}

	versions, listErr := s.versionsNewestFirst(ctx, name)
	if listErr != nil {
		return nil, nil, errors.Join(err, listErr)
	}

	// GetSecret failed, so nothing tells which of two versions of the same second is
	// the current one.
	if len(versions) == 0 || len(versions) > 1 && sameCreated(versions[0].created, versions[1].created) {
		return nil, nil, err
	}

	tags := lo.SliceToMap(versions[0].tags, func(t domain.Tag) (string, *string) { return t.Key, lo.ToPtr(t.Value) })

	return tags, versions[0].contentType, nil
}

// setSecret sets a new secret value (a new version) and returns the resulting
// domain.Version.
func (s *Store) setSecret(
	ctx context.Context, name string, params azsecrets.SetSecretParameters,
) (domain.Version, error) {
	resp, err := s.client.SetSecret(ctx, name, params)
	if err != nil {
		if isDeletedButRecoverable(err) {
			return domain.Version{}, fmt.Errorf(
				"%w: %s (run `secret restore` to recover it): %w", provider.ErrPendingDeletion, name, err,
			)
		}

		return domain.Version{}, fmt.Errorf("failed to set secret: %w", err)
	}

	return domain.Version{ID: versionID(resp.ID)}, nil
}

// Restore recovers a soft-deleted secret (RecoverDeletedSecret). It makes the
// store satisfy provider.Restorer, mirroring AWS Secrets Manager's restore.
func (s *Store) Restore(ctx context.Context, name string) error {
	if _, err := s.client.RecoverDeletedSecret(ctx, name); err != nil {
		return mapError(err, name, "restore secret")
	}

	return nil
}

// Delete soft-deletes a secret when the vault has soft-delete enabled (the
// default); use Restore to recover it within the vault's retention window. All
// delete options are ignored: Key Vault has no per-delete recovery window (that
// is a vault property), and force-delete/purge is intentionally unsupported.
func (s *Store) Delete(ctx context.Context, name string, _ ...provider.DeleteOption) error {
	if _, err := s.client.DeleteSecret(ctx, name); err != nil {
		return mapError(err, name, "delete secret")
	}

	return nil
}

// Tag adds or updates tags on the secret's current version.
func (s *Store) Tag(ctx context.Context, name string, add map[string]string) error {
	return s.UpdateTags(ctx, name, add, nil)
}

// Untag removes tags (by key) from the secret's current version.
func (s *Store) Untag(ctx context.Context, name string, keys []string) error {
	return s.UpdateTags(ctx, name, nil, keys)
}

// UpdateTags changes the tags of the secret's current version via one
// read-modify-write UpdateSecretProperties. It makes the store satisfy
// provider.TagUpdater: every tag write moves the secret's modified time.
func (s *Store) UpdateTags(ctx context.Context, name string, add map[string]string, remove []string) error {
	if len(add) == 0 && len(remove) == 0 {
		return nil
	}

	tags, version, err := s.currentTags(ctx, name)
	if err != nil {
		return err
	}

	maps.Copy(tags, add)

	for _, k := range remove {
		delete(tags, k)
	}

	return s.writeTags(ctx, name, version, tags)
}

// currentTags returns the current version's tags as a mutable map, along with
// that version's id. The version is required for the write-back: Key Vault's
// update is PATCH /secrets/{name}/{version}, and an empty version collapses the
// URL to /secrets/{name}/ which rejects PATCH with 405.
//
// The current version comes from the version list (the same one History marks
// Current), not from an unversioned GetSecret: that returns 403 when the latest
// version is disabled, while its properties can still be updated.
func (s *Store) currentTags(ctx context.Context, name string) (map[string]string, string, error) {
	versions, err := s.versionsNewestFirst(ctx, name)
	if err != nil {
		return nil, "", err
	}

	if len(versions) == 0 {
		return nil, "", fmt.Errorf("%w: %s", provider.ErrNotFound, name)
	}

	current := versions[0]

	return lo.SliceToMap(current.tags, func(t domain.Tag) (string, string) {
		return t.Key, t.Value
	}), current.id, nil
}

// writeTags writes the tags map back to the given secret version. version must
// be a concrete version id (see currentTags): PATCH against an empty version
// hits /secrets/{name}/ and returns 405 Method Not Allowed.
func (s *Store) writeTags(ctx context.Context, name, version string, tags map[string]string) error {
	azTags := make(map[string]*string, len(tags))
	for k, v := range tags {
		azTags[k] = lo.ToPtr(v)
	}

	_, err := s.client.UpdateSecretProperties(ctx, name, version, azsecrets.UpdateSecretPropertiesParameters{
		Tags: azTags,
	})
	if err != nil {
		return fmt.Errorf("failed to update secret tags: %w", err)
	}

	return nil
}

// toSecretVersion maps SDK SecretProperties to the neutral secretVersion.
func toSecretVersion(p *azsecrets.SecretProperties) secretVersion {
	v := secretVersion{id: versionID(p.ID), tags: mapTags(p.Tags), contentType: p.ContentType}

	if attr := p.Attributes; attr != nil {
		v.created = attr.Created
		v.enabled = lo.FromPtr(attr.Enabled)
	}

	return v
}

// sortNewestFirst sorts versions by creation time, newest first. Versions with
// no creation time sort last.
func sortNewestFirst(versions []secretVersion) {
	// Newest created first, with a deterministic version-id tie-break. Key Vault
	// timestamps have only 1-second resolution and the list-versions API returns
	// versions unordered, so two SetSecret calls within the same second would
	// otherwise keep their arbitrary API order — making ~N and log ordering
	// non-deterministic. The id order need not match the service's; servedFirst
	// corrects the top of the list.
	sort.SliceStable(versions, func(i, j int) bool {
		ci, cj := versions[i].created, versions[j].created

		switch {
		case ci == nil && cj == nil:
			return versions[i].id > versions[j].id
		case ci == nil:
			return false
		case cj == nil:
			return true
		case ci.Equal(*cj):
			return versions[i].id > versions[j].id
		default:
			return ci.After(*cj)
		}
	})
}

// versionID extracts the version segment from a secret ID (returns "" when the
// id is nil or carries no version).
func versionID(id *azsecrets.ID) string {
	if id == nil {
		return ""
	}

	return id.Version()
}

// secretName extracts the short name from a secret ID (returns "" when nil).
func secretName(id *azsecrets.ID) string {
	if id == nil {
		return ""
	}

	return id.Name()
}

// enabledLabel maps a nullable enabled flag to a display label; a nil flag
// yields "" (unknown).
func enabledLabel(enabled *bool) string {
	if enabled == nil {
		return ""
	}

	return boolLabel(*enabled)
}

// boolLabel maps an enabled flag to a lowercase display label.
func boolLabel(enabled bool) string {
	if enabled {
		return "enabled"
	}

	return "disabled"
}

// mapTags converts an Azure tags map to a sorted slice of neutral domain tags
// (sorted by key for deterministic display).
func mapTags(tags map[string]*string) []domain.Tag {
	if len(tags) == 0 {
		return nil
	}

	return slices.Collect(it.Map(maputil.SortedKeys(tags), func(k string) domain.Tag {
		return domain.Tag{Key: k, Value: lo.FromPtr(tags[k])}
	}))
}

// isNotFound reports whether err is an Azure 404 response error.
func isNotFound(err error) bool {
	var re *azcore.ResponseError

	return errors.As(err, &re) && re.StatusCode == http.StatusNotFound
}

// isDeletedButRecoverable reports whether a SetSecret error is Key Vault's 409
// for a name held by a soft-deleted secret: the secret is not readable
// (GetSecret returns 404) but its name is not free. SetSecret on a live secret
// just adds a version, so a 409 there means this state. The status code
// decides because the error code varies: Azure sends "Conflict" with the inner
// code ObjectIsDeletedButRecoverable, and emulators send their own codes.
func isDeletedButRecoverable(err error) bool {
	var re *azcore.ResponseError

	return errors.As(err, &re) && re.StatusCode == http.StatusConflict
}

// mapError maps an Azure 404 to provider.ErrNotFound and otherwise wraps the
// error with the given operation description.
func mapError(err error, name, op string) error {
	if isNotFound(err) {
		return fmt.Errorf("%w: %s", provider.ErrNotFound, name)
	}

	return fmt.Errorf("failed to %s: %w", op, err)
}
