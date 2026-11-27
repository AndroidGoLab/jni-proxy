package grpcgen

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AndroidGoLab/jni-proxy/tools/pkg/protogen"
	"github.com/AndroidGoLab/jni/spec"
	"github.com/AndroidGoLab/jni/tools/pkg/javagen"
)

// loadSpec reads a spec YAML from the embedded spec.Java filesystem.
func loadSpec(t *testing.T, name string) *javagen.Spec {
	t.Helper()
	data, err := spec.Java.ReadFile("java/" + name)
	if err != nil {
		t.Fatalf("reading embedded spec %s: %v", name, err)
	}
	s, err := javagen.ParseSpec(data)
	if err != nil {
		t.Fatalf("parsing spec %s: %v", name, err)
	}
	return s
}

// loadOverlay reads an overlay YAML from the embedded spec.Overlays filesystem.
// Returns an empty overlay if the file does not exist.
func loadOverlay(t *testing.T, name string) *javagen.Overlay {
	t.Helper()
	data, err := spec.Overlays.ReadFile("overlays/java/" + name)
	if err != nil {
		return &javagen.Overlay{}
	}
	ov, err := javagen.ParseOverlay(data)
	if err != nil {
		t.Fatalf("parsing overlay %s: %v", name, err)
	}
	return ov
}

func TestBuildServerData_Location(t *testing.T) {
	sp := loadSpec(t, "location.yaml")
	overlay := loadOverlay(t, "location.yaml")
	merged, err := javagen.Merge(sp, overlay)
	if err != nil {
		t.Fatalf("merge: %v", err)
	}

	goModule := "github.com/AndroidGoLab/jni"
	protoData := protogen.BuildProtoData(merged, goModule)
	data, err := buildServerData(merged, goModule, goModule, protoData, emptyGoNames())
	if err != nil {
		t.Fatalf("buildServerData: %v", err)
	}

	if data.Package != "location" {
		t.Errorf("Package = %q, want %q", data.Package, "location")
	}
	if data.GoModule != "github.com/AndroidGoLab/jni" {
		t.Errorf("GoModule = %q, want %q", data.GoModule, "github.com/AndroidGoLab/jni")
	}
	if len(data.Services) == 0 {
		t.Fatal("Services count = 0, want at least 1")
	}

	var svc *ServerService
	for i := range data.Services {
		if data.Services[i].GoType == "Manager" {
			svc = &data.Services[i]
			break
		}
	}
	if svc == nil {
		t.Fatal("Manager service not found among services")
	}
	if svc.ServiceName != "ManagerService" {
		t.Errorf("Service ServiceName = %q, want %q", svc.ServiceName, "ManagerService")
	}
	if !svc.Close {
		t.Error("Service Close should be true")
	}

	// Check that methods include GetLastKnownLocation and IsProviderEnabled.
	// Note: unexported spec methods like getProvidersRaw are skipped.
	methodNames := make(map[string]bool)
	for _, m := range svc.Methods {
		methodNames[m.GoName] = true
	}
	for _, want := range []string{"GetLastKnownLocation", "IsProviderEnabled"} {
		if !methodNames[want] {
			t.Errorf("missing method %q in service", want)
		}
	}
	// Verify unexported spec methods are excluded.
	for _, unwanted := range []string{"GetProvidersRaw"} {
		if methodNames[unwanted] {
			t.Errorf("unexported spec method %q should not be in service", unwanted)
		}
	}
}

func TestBuildServerData_LocationMethod_Object(t *testing.T) {
	sp := loadSpec(t, "location.yaml")
	overlay := loadOverlay(t, "location.yaml")
	merged, err := javagen.Merge(sp, overlay)
	if err != nil {
		t.Fatalf("merge: %v", err)
	}

	goModule := "github.com/AndroidGoLab/jni"
	protoData := protogen.BuildProtoData(merged, goModule)
	data, err := buildServerData(merged, goModule, goModule, protoData, emptyGoNames())
	if err != nil {
		t.Fatalf("buildServerData: %v", err)
	}

	// Find the Manager service.
	var managerSvc *ServerService
	for i := range data.Services {
		if data.Services[i].GoType == "Manager" {
			managerSvc = &data.Services[i]
			break
		}
	}
	if managerSvc == nil {
		t.Fatal("Manager service not found among services")
	}

	// Find GetLastKnownLocation method.
	var m *ServerMethod
	for i := range managerSvc.Methods {
		if managerSvc.Methods[i].GoName == "GetLastKnownLocation" {
			m = &managerSvc.Methods[i]
			break
		}
	}
	if m == nil {
		t.Fatal("GetLastKnownLocation method not found")
	}

	// The new spec has no data_class kind; GetLastKnownLocation returns an
	// android.location.Location object, which is treated as a plain object.
	if m.ReturnKind != "object" {
		t.Errorf("ReturnKind = %q, want %q", m.ReturnKind, "object")
	}
	if m.DataClass != "" {
		t.Errorf("DataClass = %q, want %q", m.DataClass, "")
	}
	if !m.HasResult {
		t.Error("HasResult should be true")
	}
	if !m.HasError {
		t.Error("HasError should be true")
	}
}

func TestRenderServerToString_Location(t *testing.T) {
	sp := loadSpec(t, "location.yaml")
	overlay := loadOverlay(t, "location.yaml")
	merged, err := javagen.Merge(sp, overlay)
	if err != nil {
		t.Fatalf("merge: %v", err)
	}

	goModule := "github.com/AndroidGoLab/jni"
	protoData := protogen.BuildProtoData(merged, goModule)
	data, err := buildServerData(merged, goModule, goModule, protoData, emptyGoNames())
	if err != nil {
		t.Fatalf("buildServerData: %v", err)
	}
	output, err := renderServerToString(data)
	if err != nil {
		t.Fatalf("renderServerToString: %v", err)
	}

	// Verify key patterns.
	checks := []struct {
		name    string
		pattern string
	}{
		{"generated header", "Code generated by grpcgen. DO NOT EDIT."},
		{"package", "package location"},
		{"jni import", `"github.com/AndroidGoLab/jni"`},
		{"jnipkg import", `jnipkg "github.com/AndroidGoLab/jni/location"`},
		{"pb import", `pb "github.com/AndroidGoLab/jni/proto/location"`},
		{"struct type", "type ManagerServer struct"},
		{"unimplemented embed", "pb.UnimplementedManagerServiceServer"},
		{"method sig", "func (s *ManagerServer) GetLastKnownLocation"},
		{"new manager", "jnipkg.NewManager(s.Ctx)"},
		{"defer close", "defer mgr.Close()"},
		{"proto response", "&pb.GetLastKnownLocationResponse{"},
		{"bool method", "func (s *ManagerServer) IsProviderEnabled"},
		{"bool result", "Result: result"},
		{"error return", "jnistatus.FromError("},
		{"jnistatus import", `"github.com/AndroidGoLab/jni/jnistatus"`},
		{"named ctx", "GetLastKnownLocation(ctx context.Context,"},
	}
	for _, c := range checks {
		if !strings.Contains(output, c.pattern) {
			t.Errorf("%s: output missing pattern %q", c.name, c.pattern)
		}
	}
}

func TestGenerateServer_AllRealSpecs(t *testing.T) {
	entries, err := spec.Java.ReadDir("java")
	if err != nil {
		t.Fatalf("reading embedded spec dir: %v", err)
	}
	if len(entries) < 40 {
		t.Fatalf("expected at least 40 spec files, found %d", len(entries))
	}

	tmpDir := t.TempDir()
	outputDir := t.TempDir()
	goModule := "github.com/AndroidGoLab/jni"

	var generated, skipped, adopting int
	var failed []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".yaml") {
			continue
		}
		baseName := strings.TrimSuffix(entry.Name(), ".yaml")

		// Write embedded spec data to temp file.
		specData, err := spec.Java.ReadFile("java/" + entry.Name())
		if err != nil {
			t.Errorf("%s: read embedded spec: %v", baseName, err)
			failed = append(failed, baseName)
			continue
		}
		specFile := filepath.Join(tmpDir, entry.Name())
		if err := os.WriteFile(specFile, specData, 0644); err != nil {
			t.Fatalf("write temp spec %s: %v", baseName, err)
		}

		// Write embedded overlay data to temp file (may not exist).
		overlayFile := filepath.Join(tmpDir, "overlay_"+entry.Name())
		overlayData, overlayErr := spec.Overlays.ReadFile("overlays/java/" + entry.Name())
		if overlayErr != nil {
			// No overlay — write an empty file so LoadOverlay returns empty.
			if err := os.WriteFile(overlayFile, []byte("{}"), 0644); err != nil {
				t.Fatalf("write temp overlay %s: %v", baseName, err)
			}
		} else {
			if err := os.WriteFile(overlayFile, overlayData, 0644); err != nil {
				t.Fatalf("write temp overlay %s: %v", baseName, err)
			}
		}

		if _, err := GenerateServer(specFile, overlayFile, outputDir, goModule, goModule, ""); err != nil {
			t.Errorf("GenerateServer %s: %v", baseName, err)
			failed = append(failed, baseName)
			continue
		}

		// Load spec to determine package name.
		sp, loadErr := javagen.ParseSpec(specData)
		if loadErr != nil {
			t.Errorf("%s: parse spec: %v", baseName, loadErr)
			failed = append(failed, baseName)
			continue
		}

		serverPath := filepath.Join(outputDir, "grpc", "server", sp.Package, "server.go")
		if _, err := os.Stat(serverPath); err != nil {
			// Some packages don't generate servers (no system_service/context_method).
			skipped++
			continue
		}

		data, err := os.ReadFile(serverPath)
		if err != nil {
			t.Errorf("%s: read server.go: %v", baseName, err)
			failed = append(failed, baseName)
			continue
		}

		content := string(data)
		if !strings.Contains(content, "Code generated by grpcgen. DO NOT EDIT.") {
			t.Errorf("%s: missing generated header", baseName)
			failed = append(failed, baseName)
		}
		if !strings.Contains(content, "pb.Unimplemented") {
			t.Errorf("%s: missing Unimplemented embed", baseName)
			failed = append(failed, baseName)
		}
		// Typed wrappers return global references; Put would copy them
		// and leak the original.
		if strings.Contains(content, "s.Handles.Put(") {
			t.Errorf("%s: stores a wrapper result with Put instead of Adopt", baseName)
			failed = append(failed, baseName)
		}
		if strings.Contains(content, "s.Handles.Adopt(") {
			adopting++
		}
		generated++
	}

	t.Logf("processed %d specs: %d generated, %d skipped (no service), %d failures",
		len(entries), generated, skipped, len(failed))
	if len(failed) > 0 {
		t.Errorf("failed specs: %s", strings.Join(failed, ", "))
	}
	if generated < 8 {
		t.Errorf("expected at least 8 generated servers, got %d", generated)
	}
	if adopting == 0 {
		t.Errorf("no generated server stores an object result with Adopt")
	}
}

func TestRenderServerToString_SeparateModules(t *testing.T) {
	sp := loadSpec(t, "location.yaml")
	overlay := loadOverlay(t, "location.yaml")
	merged, err := javagen.Merge(sp, overlay)
	if err != nil {
		t.Fatalf("merge: %v", err)
	}

	goModule := "github.com/AndroidGoLab/jni-proxy"
	jniModule := "github.com/AndroidGoLab/jni"
	protoData := protogen.BuildProtoData(merged, goModule)
	data, err := buildServerData(merged, goModule, jniModule, protoData, emptyGoNames())
	if err != nil {
		t.Fatalf("buildServerData: %v", err)
	}
	output, err := renderServerToString(data)
	if err != nil {
		t.Fatalf("renderServerToString: %v", err)
	}

	// app must import from jni module, not proxy module.
	if strings.Contains(output, `"github.com/AndroidGoLab/jni-proxy/app"`) {
		t.Error("app import incorrectly uses proxy module")
	}
	if !strings.Contains(output, `"github.com/AndroidGoLab/jni/app"`) {
		t.Error("app import missing from jni module")
	}

	// proto and handlestore must import from proxy module.
	if !strings.Contains(output, `"github.com/AndroidGoLab/jni-proxy/proto/location"`) {
		t.Error("proto import should use proxy module")
	}
	if !strings.Contains(output, `"github.com/AndroidGoLab/jni-proxy/handlestore"`) {
		t.Error("handlestore import should use proxy module")
	}

	// jnipkg must import from jni module (via GoImport).
	if !strings.Contains(output, `jnipkg "github.com/AndroidGoLab/jni/location"`) {
		t.Error("jnipkg import should use jni module")
	}
}

func TestExportName(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"getProviders", "GetProviders"},
		{"GetLastKnown", "GetLastKnown"},
		{"", ""},
		{"a", "A"},
	}
	for _, tt := range tests {
		got := exportName(tt.input)
		if got != tt.want {
			t.Errorf("exportName(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestIsServiceEligible(t *testing.T) {
	oneMethod := []javagen.MergedMethod{{GoName: "Foo"}}
	tests := []struct {
		name          string
		cls           javagen.MergedClass
		expectService bool // IsServiceEligible (proto + client)
		expectServer  bool // IsServerEligible (server impl)
	}{
		{
			name:          "system_service with methods",
			cls:           javagen.MergedClass{Obtain: "system_service", Methods: oneMethod},
			expectService: true,
			expectServer:  true,
		},
		{
			name:          "system_service without methods",
			cls:           javagen.MergedClass{Obtain: "system_service"},
			expectService: false,
			expectServer:  false,
		},
		{
			name:          "context_method with methods",
			cls:           javagen.MergedClass{Obtain: "context_method", Methods: oneMethod},
			expectService: true,
			expectServer:  false,
		},
		{
			name:          "constructor with methods",
			cls:           javagen.MergedClass{Obtain: "constructor", Methods: oneMethod},
			expectService: true,
			expectServer:  true,
		},
		{
			name:          "static with methods",
			cls:           javagen.MergedClass{Obtain: "static", Methods: oneMethod},
			expectService: true,
			expectServer:  false,
		},
		{
			name:          "no obtain with methods",
			cls:           javagen.MergedClass{Obtain: "", Methods: oneMethod},
			expectService: true,
			expectServer:  false,
		},
		{
			name:          "data_class",
			cls:           javagen.MergedClass{Kind: "data_class", Obtain: "system_service", Methods: oneMethod},
			expectService: false,
			expectServer:  false,
		},
		{
			name:          "builder",
			cls:           javagen.MergedClass{Kind: "builder", Methods: oneMethod},
			expectService: false,
			expectServer:  false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := protogen.IsServiceEligible(tt.cls)
			if got != tt.expectService {
				t.Errorf("IsServiceEligible() = %v, want %v", got, tt.expectService)
			}
			got = protogen.IsServerEligible(tt.cls)
			if got != tt.expectServer {
				t.Errorf("IsServerEligible() = %v, want %v", got, tt.expectServer)
			}
		})
	}
}

func TestBuildCallArgs(t *testing.T) {
	tests := []struct {
		name        string
		params      []javagen.MergedParam
		want        string
		wantHandles bool
	}{
		{
			name:   "empty",
			params: nil,
			want:   "",
		},
		{
			name: "string param",
			params: []javagen.MergedParam{
				{GoName: "provider", GoType: "string", IsString: true},
			},
			want: "req.GetProvider()",
		},
		{
			name: "bool param",
			params: []javagen.MergedParam{
				{GoName: "enabledOnly", GoType: "bool", IsBool: true},
			},
			want: "req.GetEnabledOnly()",
		},
		{
			name: "object param",
			params: []javagen.MergedParam{
				{GoName: "listener", GoType: "*jni.Object", IsObject: true},
			},
			want:        "s.Handles.Borrow(req.GetListener(), handlestore.ScopeFrom(ctx))",
			wantHandles: true,
		},
		{
			name: "mixed params",
			params: []javagen.MergedParam{
				{GoName: "provider", GoType: "string", IsString: true},
				{GoName: "minTimeMs", GoType: "int64"},
				{GoName: "listener", GoType: "*jni.Object", IsObject: true},
			},
			want:        "req.GetProvider(), req.GetMinTimeMs(), s.Handles.Borrow(req.GetListener(), handlestore.ScopeFrom(ctx))",
			wantHandles: true,
		},
		{
			name: "android.content.Context auto-substituted",
			params: []javagen.MergedParam{
				{GoName: "arg0", GoType: "*jni.Object", IsObject: true, JavaType: "android.content.Context"},
			},
			want:        "s.Ctx.Obj",
			wantHandles: false,
		},
		{
			name: "context with other params",
			params: []javagen.MergedParam{
				{GoName: "arg0", GoType: "*jni.Object", IsObject: true, JavaType: "android.content.Context"},
				{GoName: "arg1", GoType: "string", IsString: true},
			},
			want:        "s.Ctx.Obj, req.GetArg1()",
			wantHandles: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, gotHandles := buildCallArgs(tt.params)
			if got != tt.want {
				t.Errorf("buildCallArgs() = %q, want %q", got, tt.want)
			}
			if gotHandles != tt.wantHandles {
				t.Errorf("buildCallArgs() needsHandles = %v, want %v", gotHandles, tt.wantHandles)
			}
		})
	}
}

func TestIsExported(t *testing.T) {
	tests := []struct {
		name   string
		input  string
		expect bool
	}{
		{"exported", "Manager", true},
		{"unexported", "manager", false},
		{"empty", "", false},
		{"uppercase single", "A", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := isExported(tt.input)
			if got != tt.expect {
				t.Errorf("isExported(%q) = %v, want %v", tt.input, got, tt.expect)
			}
		})
	}
}

func TestProtoGoFieldName(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"SSID", "Ssid"},
		{"BSSID", "Bssid"},
		{"RSSI", "Rssi"},
		{"IPAddress", "IpAddress"},
		{"Latitude", "Latitude"},
		{"Longitude", "Longitude"},
		{"LinkSpeed", "LinkSpeed"},
		{"Provider", "Provider"},
		{"Time", "Time"},
		{"Cn0DbHz", "Cn0dbHz"},
		{"UsedInFix", "UsedInFix"},
	}
	for _, tt := range tests {
		got := protoGoFieldName(tt.input)
		if got != tt.want {
			t.Errorf("protoGoFieldName(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestBuildServerMethod_ObjectNoError(t *testing.T) {
	// When a method returns an object (not a data class) and has no error,
	// the template uses the {{else if $m.HasResult}} branch which emits
	// Result: {{$m.ResultExpr}}. ResultExpr must be set to "result".
	m := javagen.MergedMethod{
		GoName:     "GetHandle",
		ReturnKind: javagen.ReturnObject,
		GoReturn:   "*jni.Object",
		Returns:    "android.some.Unknown",
		HasError:   false,
	}
	sm := buildServerMethod(
		m,
		map[string]bool{},                  // no data classes
		map[string]string{},                // no java->data class mapping
		map[string][]javagen.MergedField{}, // no data class fields
		map[string]rpcInfo{},               // no proto RPC lookup
		"TestService",
		emptyGoNames(),
	)
	if sm.ReturnKind != "object" {
		t.Errorf("ReturnKind = %q, want %q", sm.ReturnKind, "object")
	}
	if !sm.HasResult {
		t.Error("HasResult should be true")
	}
	if sm.HasError {
		t.Error("HasError should be false")
	}
	if sm.ResultExpr != "result" {
		t.Errorf("ResultExpr = %q, want %q", sm.ResultExpr, "result")
	}
}

func TestConvertPrimitiveExpr(t *testing.T) {
	tests := []struct {
		goType string
		want   string
	}{
		{"int32", "result"},
		{"int64", "result"},
		{"float32", "result"},
		{"bool", "result"},
		{"int16", "int32(result)"},
		{"byte", "uint32(result)"},
	}
	for _, tt := range tests {
		got := convertPrimitiveExpr(tt.goType, "result")
		if got != tt.want {
			t.Errorf("convertPrimitiveExpr(%q, result) = %q, want %q", tt.goType, got, tt.want)
		}
	}
}
