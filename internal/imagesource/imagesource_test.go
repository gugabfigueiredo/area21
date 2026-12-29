package imagesource

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestModules_SameAsArea21(t *testing.T) {
	for name, output := range map[string][]byte{"go.mod": areaMod, "go.sum": areaSum} {
		expected, err := os.ReadFile("../../" + name)
		require.NoError(t, err)
		assert.Equal(t, string(expected), string(output), "copy %s to internal/imagesource/%s.txt", name, name)
	}
}
