//go:build e2e

package e2e_test

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// withOSStdin temporarily replaces os.Stdin with a pipe preloaded with input,
// runs fn, then restores the original os.Stdin. Used for the delete actions,
// whose confirmation prompter reads os.Stdin directly.
//
//declscope:shared // shared with the Google Cloud and Azure delete-prompt tests
func withOSStdin(t *testing.T, input string, fn func()) {
	t.Helper()

	r, w, err := os.Pipe()
	require.NoError(t, err)

	_, err = w.WriteString(input)
	require.NoError(t, err)
	require.NoError(t, w.Close())

	orig := os.Stdin
	os.Stdin = r

	defer func() {
		os.Stdin = orig
		_ = r.Close()
	}()

	fn()
}
