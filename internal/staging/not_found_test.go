package staging_test

import (
	"fmt"

	"github.com/mpyw/suve/internal/provider"
)

//declscope:shared // the aws, azure and google cloud strategy tests stub missing entries with it
func notFoundError(name string) error {
	return fmt.Errorf("%w: %s", provider.ErrNotFound, name)
}
