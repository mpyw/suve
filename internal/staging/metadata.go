package staging

import (
	"github.com/samber/lo"

	"github.com/mpyw/suve/internal/domain"
	"github.com/mpyw/suve/internal/provider/aws/paramtype"
)

// Metadata is what a staged entry can change besides the value.
type Metadata struct {
	// Type is empty when the service has no value types.
	Type domain.ValueType
	// Description is empty when there is none, or when it could not be read.
	Description string
}

// MetadataChange is one difference between a staged entry and the remote.
type MetadataChange struct {
	Name string // "Type" or "Description"
	From string // Empty when the remote has none
	To   string
}

// MetadataChanges lists what entry changes in current besides the value. A type or
// description that the entry does not have stays as it is.
func (e Entry) MetadataChanges(current Metadata) []MetadataChange {
	var changes []MetadataChange

	if e.ValueType != "" && e.ValueType != current.Type {
		change := MetadataChange{Name: "Type", To: paramtype.Display(e.ValueType)}
		if current.Type != "" {
			change.From = paramtype.Display(current.Type)
		}

		changes = append(changes, change)
	}

	if description := lo.FromPtr(e.Description); description != "" && description != current.Description {
		changes = append(changes, MetadataChange{Name: "Description", From: current.Description, To: description})
	}

	return changes
}
