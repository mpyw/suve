package staging

import (
	"time"

	"github.com/samber/lo"

	"github.com/mpyw/suve/internal/domain"
)

// FetchResult holds the result of fetching a value from the remote store.
type FetchResult struct {
	// Value is the current remote value.
	Value string
	// Identifier is a display string for the version (e.g., "#3" for AWS Parameter Store, "#abc123" for Secrets Manager).
	Identifier string
	// LastModified is the last modification time of the resource; zero when the
	// provider reports none.
	LastModified time.Time
	// Secret reports whether the fetched value is secret material (a Secrets
	// Manager/Key Vault/Secret Manager value, or a SecureString param), so a
	// staged-diff consumer masks it. A SecureString param is a secret on the
	// value-type axis even though it lives on the param service (#677).
	Secret bool
	// Metadata is the current type and description.
	Metadata Metadata
}

// EditFetchResult holds the result of fetching a value for editing.
type EditFetchResult struct {
	// Value is the current remote value.
	Value string
	// LastModified is the last modification time of the resource.
	// Used for conflict detection when applying staged changes.
	LastModified time.Time
	// Tags are the current tags, empty when there are none and nil when the provider
	// did not say.
	Tags map[string]string
	// Metadata is the current type and description.
	Metadata Metadata
}

// fetchCurrentTags gives the tags of entry for EditFetchResult.
//
//declscope:shared // every strategy fills an EditFetchResult
func fetchCurrentTags(entry *domain.Entry) map[string]string {
	if !entry.TagsKnown {
		return nil
	}

	return lo.SliceToMap(entry.Tags, func(t domain.Tag) (string, string) { return t.Key, t.Value })
}
