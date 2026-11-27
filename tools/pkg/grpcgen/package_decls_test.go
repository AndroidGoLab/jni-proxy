package grpcgen

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadConstructibleTypesResolvesThroughTheModuleGraph(t *testing.T) {
	types, err := loadConstructibleTypes("github.com/AndroidGoLab/jni/provider/settings")

	require.NoError(t, err)
	assert.Contains(t, types, "Settings", "Settings has type Settings struct and func NewSettings")
	assert.NotContains(t, types, "Global", "Global has no NewGlobal")
}

func TestLoadConstructibleTypesFailsForAnUnknownPackage(t *testing.T) {
	_, err := loadConstructibleTypes("github.com/AndroidGoLab/jni/no/such/package")

	assert.Error(t, err)
}
