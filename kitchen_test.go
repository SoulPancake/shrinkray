package shrinkray

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	gengo "google.golang.org/protobuf/cmd/protoc-gen-go/internal_gengo"
	"google.golang.org/protobuf/compiler/protogen"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/pluginpb"
)

// The kitchen-sink schema, written as a descriptor because no protoc is needed:
//
//	syntax = "proto3";
//	package shrinkray.kitchen;
//	enum Color { option allow_alias = true; COLOR_UNSPECIFIED = 0; RED = 1; GREEN = 2; VERDE = 2; }
//	message Empty {}
//	message Scalars { bool b = 1; int32 i32 = 2; sint32 s32 = 3; sfixed32 sf32 = 4; uint32 u32 = 5;
//	  fixed32 f32 = 6; int64 i64 = 7; sint64 s64 = 8; sfixed64 sf64 = 9; uint64 u64 = 10; fixed64 f64 = 11;
//	  float fl = 12; double db = 13; string str = 14; bytes by = 15; Color color = 16;
//	  string json_named = 17 [json_name = "customName"]; string snake_case_field = 18; }
//	message Optionals { optional bool b = 1; optional int64 i64 = 2; optional double d = 3;
//	  optional string s = 4; optional bytes by = 5; optional Color c = 6; optional Scalars m = 7; }
//	message Repeated { repeated bool b = 1; repeated int32 i32 = 2; repeated int64 i64 = 3;
//	  repeated uint64 u64 = 4; repeated float fl = 5; repeated double db = 6; repeated string s = 7;
//	  repeated bytes by = 8; repeated Color c = 9; repeated Scalars m = 10; }
//	message Maps { map<string,int32> s_i32 = 1; map<int64,string> i64_s = 2; map<uint32,Color> u32_c = 3;
//	  map<bool,Scalars> b_m = 4; map<sint64,bytes> s64_by = 5; map<int32,double> i32_d = 6;
//	  map<fixed64,string> f64_s = 7; }
//	message Choice { oneof pick { string s = 1; int64 i = 2; Scalars m = 3; Color c = 4; bytes by = 5;
//	  Empty e = 6; double d = 7; } oneof other { bool flag = 8; Tree tree = 9; } string after = 10; }
//	message Tree { message Leaf { int32 weight = 1; } enum Kind { KIND_UNSPECIFIED = 0; KIND_A = 1; }
//	  string name = 1; repeated Tree children = 2; map<string,Tree> by_name = 3; Leaf leaf = 4; Kind kind = 5; }
//	message Root { Scalars scalars = 1; Optionals optionals = 2; Repeated repeated = 3; Maps maps = 4;
//	  Choice choice = 5; Tree tree = 6; }
//	message Unused { string x = 1; }
func kitchen() *descriptorpb.FileDescriptorProto {
	type T = descriptorpb.FieldDescriptorProto_Type
	const (
		opt = descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL
		rep = descriptorpb.FieldDescriptorProto_LABEL_REPEATED
	)
	f := func(name string, num int32, t T, typeName string) *descriptorpb.FieldDescriptorProto {
		fd := &descriptorpb.FieldDescriptorProto{Name: proto.String(name), Number: proto.Int32(num), Type: t.Enum(), Label: opt.Enum()}
		if typeName != "" {
			fd.TypeName = proto.String(".shrinkray.kitchen." + typeName)
		}
		return fd
	}
	r := func(fd *descriptorpb.FieldDescriptorProto) *descriptorpb.FieldDescriptorProto {
		fd.Label = rep.Enum()
		return fd
	}
	const (
		BOOL, I32, S32, SF32 = descriptorpb.FieldDescriptorProto_TYPE_BOOL, descriptorpb.FieldDescriptorProto_TYPE_INT32, descriptorpb.FieldDescriptorProto_TYPE_SINT32, descriptorpb.FieldDescriptorProto_TYPE_SFIXED32
		U32, F32, I64, S64   = descriptorpb.FieldDescriptorProto_TYPE_UINT32, descriptorpb.FieldDescriptorProto_TYPE_FIXED32, descriptorpb.FieldDescriptorProto_TYPE_INT64, descriptorpb.FieldDescriptorProto_TYPE_SINT64
		SF64, U64, F64, FL   = descriptorpb.FieldDescriptorProto_TYPE_SFIXED64, descriptorpb.FieldDescriptorProto_TYPE_UINT64, descriptorpb.FieldDescriptorProto_TYPE_FIXED64, descriptorpb.FieldDescriptorProto_TYPE_FLOAT
		DB, STR, BY          = descriptorpb.FieldDescriptorProto_TYPE_DOUBLE, descriptorpb.FieldDescriptorProto_TYPE_STRING, descriptorpb.FieldDescriptorProto_TYPE_BYTES
		EN, MSG              = descriptorpb.FieldDescriptorProto_TYPE_ENUM, descriptorpb.FieldDescriptorProto_TYPE_MESSAGE
	)
	// mapField adds a map entry type to parent and returns the field.
	mapField := func(parent *descriptorpb.DescriptorProto, parentName, name string, num int32, k T, v T, vType string) *descriptorpb.FieldDescriptorProto {
		var entry string
		for _, part := range strings.Split(name, "_") {
			entry += strings.ToUpper(part[:1]) + part[1:]
		}
		entry += "Entry"
		parent.NestedType = append(parent.NestedType, &descriptorpb.DescriptorProto{
			Name:    proto.String(entry),
			Field:   []*descriptorpb.FieldDescriptorProto{f("key", 1, k, ""), f("value", 2, v, vType)},
			Options: &descriptorpb.MessageOptions{MapEntry: proto.Bool(true)},
		})
		return r(f(name, num, MSG, parentName+"."+entry))
	}
	optional := func(fd *descriptorpb.FieldDescriptorProto, idx int32) *descriptorpb.FieldDescriptorProto {
		fd.Proto3Optional = proto.Bool(true)
		fd.OneofIndex = proto.Int32(idx)
		return fd
	}
	inOneof := func(fd *descriptorpb.FieldDescriptorProto, idx int32) *descriptorpb.FieldDescriptorProto {
		fd.OneofIndex = proto.Int32(idx)
		return fd
	}
	named := f("json_named", 17, STR, "")
	named.JsonName = proto.String("customName")

	maps := &descriptorpb.DescriptorProto{Name: proto.String("Maps")}
	maps.Field = []*descriptorpb.FieldDescriptorProto{
		mapField(maps, "Maps", "s_i32", 1, STR, I32, ""),
		mapField(maps, "Maps", "i64_s", 2, I64, STR, ""),
		mapField(maps, "Maps", "u32_c", 3, U32, EN, "Color"),
		mapField(maps, "Maps", "b_m", 4, BOOL, MSG, "Scalars"),
		mapField(maps, "Maps", "s64_by", 5, S64, BY, ""),
		mapField(maps, "Maps", "i32_d", 6, I32, DB, ""),
		mapField(maps, "Maps", "f64_s", 7, F64, STR, ""),
	}
	tree := &descriptorpb.DescriptorProto{
		Name:       proto.String("Tree"),
		NestedType: []*descriptorpb.DescriptorProto{{Name: proto.String("Leaf"), Field: []*descriptorpb.FieldDescriptorProto{f("weight", 1, I32, "")}}},
		EnumType: []*descriptorpb.EnumDescriptorProto{{Name: proto.String("Kind"), Value: []*descriptorpb.EnumValueDescriptorProto{
			{Name: proto.String("KIND_UNSPECIFIED"), Number: proto.Int32(0)}, {Name: proto.String("KIND_A"), Number: proto.Int32(1)}}}},
	}
	tree.Field = []*descriptorpb.FieldDescriptorProto{
		f("name", 1, STR, ""), r(f("children", 2, MSG, "Tree")), mapField(tree, "Tree", "by_name", 3, STR, MSG, "Tree"),
		f("leaf", 4, MSG, "Tree.Leaf"), f("kind", 5, EN, "Tree.Kind"),
	}
	oneofs := func(names ...string) []*descriptorpb.OneofDescriptorProto {
		var out []*descriptorpb.OneofDescriptorProto
		for _, n := range names {
			out = append(out, &descriptorpb.OneofDescriptorProto{Name: proto.String(n)})
		}
		return out
	}

	return &descriptorpb.FileDescriptorProto{
		Name:    proto.String("kitchen/kitchen.proto"),
		Package: proto.String("shrinkray.kitchen"),
		Syntax:  proto.String("proto3"),
		Options: &descriptorpb.FileOptions{GoPackage: proto.String("shrinkray.test/kitchen/kitchenpb;kitchenpb")},
		EnumType: []*descriptorpb.EnumDescriptorProto{{
			Name:    proto.String("Color"),
			Options: &descriptorpb.EnumOptions{AllowAlias: proto.Bool(true)},
			Value: []*descriptorpb.EnumValueDescriptorProto{
				{Name: proto.String("COLOR_UNSPECIFIED"), Number: proto.Int32(0)}, {Name: proto.String("RED"), Number: proto.Int32(1)},
				{Name: proto.String("GREEN"), Number: proto.Int32(2)}, {Name: proto.String("VERDE"), Number: proto.Int32(2)}},
		}},
		MessageType: []*descriptorpb.DescriptorProto{
			{Name: proto.String("Empty")},
			{Name: proto.String("Scalars"), Field: []*descriptorpb.FieldDescriptorProto{
				f("b", 1, BOOL, ""), f("i32", 2, I32, ""), f("s32", 3, S32, ""), f("sf32", 4, SF32, ""), f("u32", 5, U32, ""),
				f("f32", 6, F32, ""), f("i64", 7, I64, ""), f("s64", 8, S64, ""), f("sf64", 9, SF64, ""), f("u64", 10, U64, ""),
				f("f64", 11, F64, ""), f("fl", 12, FL, ""), f("db", 13, DB, ""), f("str", 14, STR, ""), f("by", 15, BY, ""),
				f("color", 16, EN, "Color"), named, f("snake_case_field", 18, STR, "")}},
			{Name: proto.String("Optionals"), OneofDecl: oneofs("_b", "_i64", "_d", "_s", "_by", "_c", "_m"), Field: []*descriptorpb.FieldDescriptorProto{
				optional(f("b", 1, BOOL, ""), 0), optional(f("i64", 2, I64, ""), 1), optional(f("d", 3, DB, ""), 2), optional(f("s", 4, STR, ""), 3),
				optional(f("by", 5, BY, ""), 4), optional(f("c", 6, EN, "Color"), 5), optional(f("m", 7, MSG, "Scalars"), 6)}},
			{Name: proto.String("Repeated"), Field: []*descriptorpb.FieldDescriptorProto{
				r(f("b", 1, BOOL, "")), r(f("i32", 2, I32, "")), r(f("i64", 3, I64, "")), r(f("u64", 4, U64, "")), r(f("fl", 5, FL, "")),
				r(f("db", 6, DB, "")), r(f("s", 7, STR, "")), r(f("by", 8, BY, "")), r(f("c", 9, EN, "Color")), r(f("m", 10, MSG, "Scalars"))}},
			maps,
			{Name: proto.String("Choice"), OneofDecl: oneofs("pick", "other"), Field: []*descriptorpb.FieldDescriptorProto{
				inOneof(f("s", 1, STR, ""), 0), inOneof(f("i", 2, I64, ""), 0), inOneof(f("m", 3, MSG, "Scalars"), 0), inOneof(f("c", 4, EN, "Color"), 0),
				inOneof(f("by", 5, BY, ""), 0), inOneof(f("e", 6, MSG, "Empty"), 0), inOneof(f("d", 7, DB, ""), 0),
				inOneof(f("flag", 8, BOOL, ""), 1), inOneof(f("tree", 9, MSG, "Tree"), 1), f("after", 10, STR, "")}},
			tree,
			{Name: proto.String("Root"), Field: []*descriptorpb.FieldDescriptorProto{
				f("scalars", 1, MSG, "Scalars"), f("optionals", 2, MSG, "Optionals"), f("repeated", 3, MSG, "Repeated"),
				f("maps", 4, MSG, "Maps"), f("choice", 5, MSG, "Choice"), f("tree", 6, MSG, "Tree")}},
			{Name: proto.String("Unused"), Field: []*descriptorpb.FieldDescriptorProto{f("x", 1, STR, "")}},
		},
	}
}

var kitchenCfg = Config{
	Roots:                  []protoreflect.FullName{"shrinkray.kitchen.Root"},
	Package:                "light",
	Dir:                    "light",
	ImportPath:             "shrinkray.test/kitchen/light",
	AdapterPackage:         "lightpb",
	AdapterDir:             "lightpb",
	AdapterBuildConstraint: "!wasm",
}

// generateKitchen runs protoc-gen-go and shrinkray in one plugin run.
func generateKitchen(t *testing.T, fd *descriptorpb.FileDescriptorProto, cfg Config) map[string]string {
	t.Helper()
	req := &pluginpb.CodeGeneratorRequest{
		FileToGenerate: []string{fd.GetName()},
		ProtoFile:      []*descriptorpb.FileDescriptorProto{fd},
		Parameter:      proto.String("paths=source_relative"),
	}
	gen, err := protogen.Options{}.New(req)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range gen.Files {
		if f.Generate {
			gengo.GenerateFile(gen, f)
		}
	}
	if err := Generate(gen, cfg); err != nil {
		t.Fatal(err)
	}
	resp := gen.Response()
	if resp.Error != nil {
		t.Fatal(resp.GetError())
	}
	out := map[string]string{}
	for _, f := range resp.File {
		name := f.GetName()
		if name == "kitchen/kitchen.pb.go" {
			name = "kitchenpb/kitchen.pb.go"
		}
		out[name] = f.GetContent()
	}
	return out
}

// TestKitchenSink generates code for the kitchen-sink schema into a scratch
// module and runs the generated conformance test against protojson there.
func TestKitchenSink(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and tests a generated module")
	}
	files := generateKitchen(t, kitchen(), kitchenCfg)
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gomod := "module shrinkray.test/kitchen\n\ngo 1.26.0\n\nrequire google.golang.org/protobuf v1.36.12\n"
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte(gomod), 0o644)
	sum, _ := os.ReadFile("go.sum")
	os.WriteFile(filepath.Join(dir, "go.sum"), sum, 0o644)

	if light := files["light/light.shrinkray.go"]; strings.Contains(light, "google.golang.org/protobuf") {
		t.Fatal("light package imports protobuf")
	}
	if strings.Contains(files["light/light.shrinkray.go"], "Unused") {
		t.Fatal("message outside the closure of the roots was generated")
	}
	run := func(env []string, args ...string) {
		t.Helper()
		cmd := exec.Command("go", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), append([]string{"GOFLAGS=-mod=mod", "GOPROXY=off"}, env...)...)
		out, err := cmd.CombinedOutput()
		t.Logf("go %s\n%s", strings.Join(args, " "), out)
		if err != nil {
			t.Fatalf("go %s: %v", strings.Join(args, " "), err)
		}
	}
	run(nil, "vet", "./...")
	run(nil, "test", "-count=1", "./lightpb")
	run([]string{"GOOS=wasip1", "GOARCH=wasm"}, "build", "./light")
	cmd := exec.Command("go", "list", "-deps", "./light")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "GOFLAGS=-mod=mod", "GOPROXY=off")
	deps, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(deps), "protobuf") {
		t.Fatalf("light package depends on protobuf:\n%s", deps)
	}
}

// TestDrift shows the enforcement: a field added to the schema makes Check
// fail until the code is regenerated.
func TestDrift(t *testing.T) {
	dir := t.TempDir()
	cfg := kitchenCfg
	before := generateLight(t, kitchen(), cfg)
	if err := Write(dir, before); err != nil {
		t.Fatal(err)
	}
	if err := Check(dir, before); err != nil {
		t.Fatalf("fresh output reported as drifted: %v", err)
	}

	changed := kitchen()
	for _, m := range changed.MessageType {
		if m.GetName() == "Scalars" {
			m.Field = append(m.Field, &descriptorpb.FieldDescriptorProto{
				Name: proto.String("added_upstream"), Number: proto.Int32(99), JsonName: proto.String("addedUpstream"),
				Type:  descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
				Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
			})
		}
	}
	err := Check(dir, generateLight(t, changed, cfg))
	var d *DriftError
	if !errors.As(err, &d) {
		t.Fatalf("schema change not detected: %v", err)
	}
	t.Logf("%v", err)
	if !strings.Contains(err.Error(), "AddedUpstream") {
		t.Errorf("drift report does not point at the new field:\n%v", err)
	}

	// An unrelated message changing does not count as drift.
	unrelated := kitchen()
	for _, m := range unrelated.MessageType {
		if m.GetName() == "Unused" {
			m.Field = append(m.Field, &descriptorpb.FieldDescriptorProto{
				Name: proto.String("y"), Number: proto.Int32(2), Type: descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
				Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
			})
		}
	}
	if err := Check(dir, generateLight(t, unrelated, cfg)); err != nil {
		t.Fatalf("change outside the roots' closure reported as drift: %v", err)
	}
}

func generateLight(t *testing.T, fd *descriptorpb.FileDescriptorProto, cfg Config) []File {
	t.Helper()
	files, err := GenerateFromSet(cfg, &descriptorpb.FileDescriptorSet{File: []*descriptorpb.FileDescriptorProto{fd}})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestUnsupported(t *testing.T) {
	fd := kitchen()
	fd.Dependency = []string{"google/protobuf/timestamp.proto"}
	for _, m := range fd.MessageType {
		if m.GetName() == "Scalars" {
			m.Field = append(m.Field, &descriptorpb.FieldDescriptorProto{
				Name: proto.String("at"), Number: proto.Int32(98), TypeName: proto.String(".google.protobuf.Timestamp"),
				Type:  descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
				Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
			})
		}
	}
	ts := protodesc.ToFileDescriptorProto(timestamppb.File_google_protobuf_timestamp_proto)
	_, err := GenerateFromSet(kitchenCfg, &descriptorpb.FileDescriptorSet{File: []*descriptorpb.FileDescriptorProto{ts, fd}})
	if err == nil || !strings.Contains(err.Error(), "well-known type google.protobuf.Timestamp") {
		t.Fatalf("want a clear error for a well-known type, got %v", err)
	}
}

// TestConformanceCatchesBugs plants typical encoder and adapter bugs in the
// generated code, one at a time, and requires the generated conformance test
// to fail on each: it shows the test has teeth.
func TestConformanceCatchesBugs(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and tests a generated module per mutant")
	}
	files := generateKitchen(t, kitchen(), kitchenCfg)
	mutants := []struct {
		name, file, old, new string
	}{
		{"float exponent threshold", "light/light_json.shrinkray.go", "abs >= 1e21", "abs >= 1e20"},
		{"int64 written unquoted", "light/light_json.shrinkray.go",
			`b = append(strconv.AppendInt(append(b, '"'), x.I64, 10), '"')`, `b = strconv.AppendInt(b, x.I64, 10)`},
		{"quote left unescaped", "light/light_json.shrinkray.go", "if c >= ' ' && c != '\"' && c != '\\\\' {", "if c >= ' ' && c != '\\\\' {"},
		{"zero-valued oneof member omitted", "light/light_json.shrinkray.go",
			"case *Choice_Flag:\n\t\tif v != nil {", "case *Choice_Flag:\n\t\tif v != nil && v.Flag {"},
		{"enum alias name", "light/light.shrinkray.go", `2: "GREEN",`, `2: "VERDE",`},
		{"adapter drops a field", "lightpb/lightpb.shrinkray.go", "\tout.After = x.After\n", "\n"},
	}
	for _, m := range mutants {
		t.Run(m.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, content := range files {
				if name == m.file {
					if strings.Count(content, m.old) == 0 {
						t.Fatalf("mutation target not found in %s: %q", name, m.old)
					}
					content = strings.Replace(content, m.old, m.new, 1)
				}
				p := filepath.Join(dir, name)
				os.MkdirAll(filepath.Dir(p), 0o755)
				os.WriteFile(p, []byte(content), 0o644)
			}
			os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module shrinkray.test/kitchen\n\ngo 1.26.0\n\nrequire google.golang.org/protobuf v1.36.12\n"), 0o644)
			sum, _ := os.ReadFile("go.sum")
			os.WriteFile(filepath.Join(dir, "go.sum"), sum, 0o644)
			cmd := exec.Command("go", "test", "-count=1", "-run", "TestShrinkrayConformance", "./lightpb")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off")
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("conformance test passed with the bug planted:\n%s", out)
			}
			if !strings.Contains(string(out), "--- FAIL: TestShrinkrayConformance") {
				t.Fatalf("failed for another reason (build?):\n%s", out)
			}
			for _, l := range strings.Split(string(out), "\n") {
				if strings.Contains(l, "differs") || strings.Contains(l, "changed the message") || strings.Contains(l, "invalid JSON") {
					t.Logf("caught: %s", strings.TrimSpace(l))
					break
				}
			}
		})
	}
}
