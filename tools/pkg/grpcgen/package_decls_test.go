package grpcgen

import (
	"testing"

	"github.com/AndroidGoLab/jni-proxy/tools/pkg/protogen"
	"github.com/AndroidGoLab/jni/tools/pkg/javagen"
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

func TestLoadConstructibleTypesSeesCgoOnlyDeclarations(t *testing.T) {
	// Widget and NewWidget live only in a cgo file; the generator must see
	// them even when it runs with CGO_ENABLED=0.
	types, err := loadConstructibleTypes("github.com/AndroidGoLab/jni-proxy/tools/pkg/grpcgen/testdata/cgoctor")

	require.NoError(t, err)
	assert.Contains(t, types, "Widget")
}

func TestBuildServerDataFailsWhenAConstructorPackageDoesNotResolve(t *testing.T) {
	merged := &javagen.MergedSpec{
		Package:  "nosuch",
		GoImport: "github.com/AndroidGoLab/jni/no/such/package",
		Classes: []javagen.MergedClass{{
			GoType:  "Widget",
			Obtain:  "constructor",
			Methods: []javagen.MergedMethod{{GoName: "Ping", Returns: "void"}},
		}},
	}
	protoData := &protogen.ProtoData{Services: []protogen.ProtoService{{
		Name: "WidgetService",
		RPCs: []protogen.ProtoRPC{{Name: "NewWidget", InputType: "NewWidgetRequest", OutputType: "NewWidgetResponse"}},
	}}}

	_, err := buildServerData(merged, "example.com/proxy", "example.com/jni", protoData, emptyGoNames())

	assert.Error(t, err, "an unresolvable package must fail, not silently drop its constructor servers")
}
