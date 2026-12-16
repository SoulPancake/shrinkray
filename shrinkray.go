// Package shrinkray generates protobuf-free Go code from protobuf descriptors.
//
// For a set of root messages and every message and enum they reach, it writes:
//
//   - a light package: plain structs with the same type, field, oneof-wrapper,
//     getter and enum names that protoc-gen-go produces, so code written
//     against the generated proto package compiles against the light package
//     with only its import line changed. It imports only the standard library.
//   - AppendJSON and MarshalJSON methods that produce what protojson.Marshal
//     produces for the same message (same names, omission rules, enum names,
//     int64 as strings, float formatting, string escaping), without reflection.
//   - optionally, an adapter package converting between the light structs and
//     the proto structs, with a generated conformance test that fills random
//     proto messages and checks JSON output and round trips against protojson.
//
// Drift between the proto schema and the light package is caught by
// regenerating and comparing (Check), and by the conformance test.
package shrinkray

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"google.golang.org/protobuf/compiler/protogen"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/pluginpb"
)

// Version is written into generated file headers.
const Version = "v0.1.0"

// Config says what to generate and where.
type Config struct {
	// Roots are the messages to generate, together with every message and
	// enum they reach. Empty means every message in the files to generate.
	Roots []protoreflect.FullName

	// Package is the Go package name of the light package. Required.
	Package string
	// Dir is the output directory of the light package, slash-separated and
	// relative to the output root.
	Dir string
	// ImportPath is the light package's Go import path. Required with an adapter.
	ImportPath string

	// AdapterPackage and AdapterDir name the adapter package and its directory.
	// Empty AdapterDir means no adapter and no conformance test.
	AdapterPackage string
	AdapterDir     string
	// AdapterBuildConstraint, if set, is written as a //go:build line on the
	// adapter files, for example "!wasm" to keep them out of WebAssembly builds.
	AdapterBuildConstraint string

	// UseProtoNames mirrors protojson.MarshalOptions.UseProtoNames: JSON keys
	// are proto field names instead of JSON names.
	UseProtoNames bool
}

// File is one generated file.
type File struct {
	Path    string // slash-separated, relative to the output root
	Content []byte
}

// GenerateFiles generates code for the given root messages, taking their
// descriptors from the compiled Go proto package, so no .proto files or
// protoc are needed. cfg.Roots is ignored.
func GenerateFiles(cfg Config, roots ...protoreflect.MessageDescriptor) ([]File, error) {
	if len(roots) == 0 {
		return nil, errors.New("shrinkray: no root messages")
	}
	req := &pluginpb.CodeGeneratorRequest{}
	seen := map[string]bool{}
	var add func(fd protoreflect.FileDescriptor)
	add = func(fd protoreflect.FileDescriptor) {
		if seen[fd.Path()] {
			return
		}
		seen[fd.Path()] = true
		imps := fd.Imports()
		for i := 0; i < imps.Len(); i++ {
			add(imps.Get(i).FileDescriptor)
		}
		req.ProtoFile = append(req.ProtoFile, protodesc.ToFileDescriptorProto(fd))
	}
	cfg.Roots = nil
	for _, r := range roots {
		add(r.ParentFile())
		if !slices.Contains(req.FileToGenerate, r.ParentFile().Path()) {
			req.FileToGenerate = append(req.FileToGenerate, r.ParentFile().Path())
		}
		cfg.Roots = append(cfg.Roots, r.FullName())
	}
	return run(req, cfg)
}

// GenerateFromSet generates code from a FileDescriptorSet, such as one written
// by `buf build -o set.binpb` or `protoc --include_imports --descriptor_set_out`.
// Files must be in dependency order, as both tools write them.
func GenerateFromSet(cfg Config, set *descriptorpb.FileDescriptorSet) ([]File, error) {
	files, err := protodesc.NewFiles(set)
	if err != nil {
		return nil, fmt.Errorf("shrinkray: descriptor set: %w", err)
	}
	req := &pluginpb.CodeGeneratorRequest{ProtoFile: set.File}
	for _, root := range cfg.Roots {
		d, err := files.FindDescriptorByName(root)
		if err != nil {
			return nil, fmt.Errorf("shrinkray: root %s: %w", root, err)
		}
		md, ok := d.(protoreflect.MessageDescriptor)
		if !ok {
			return nil, fmt.Errorf("shrinkray: root %s is not a message", root)
		}
		if p := md.ParentFile().Path(); !slices.Contains(req.FileToGenerate, p) {
			req.FileToGenerate = append(req.FileToGenerate, p)
		}
	}
	if len(cfg.Roots) == 0 {
		for _, f := range set.File {
			req.FileToGenerate = append(req.FileToGenerate, f.GetName())
		}
	}
	return run(req, cfg)
}

func run(req *pluginpb.CodeGeneratorRequest, cfg Config) ([]File, error) {
	gen, err := protogen.Options{}.New(req)
	if err != nil {
		return nil, fmt.Errorf("shrinkray: %w", err)
	}
	if err := Generate(gen, cfg); err != nil {
		return nil, err
	}
	resp := gen.Response()
	if resp.Error != nil {
		return nil, errors.New(resp.GetError())
	}
	var out []File
	for _, f := range resp.File {
		out = append(out, File{Path: f.GetName(), Content: []byte(f.GetContent())})
	}
	return out, nil
}

// Generate adds the generated files to gen. It is the entry point for the
// protoc plugin and for callers that run other generators in the same plugin.
func Generate(gen *protogen.Plugin, cfg Config) error {
	if cfg.Package == "" {
		return errors.New("shrinkray: Config.Package is required")
	}
	if cfg.AdapterDir != "" && (cfg.AdapterPackage == "" || cfg.ImportPath == "") {
		return errors.New("shrinkray: an adapter needs Config.AdapterPackage and Config.ImportPath")
	}
	s, err := collect(gen, cfg)
	if err != nil {
		return err
	}
	type job struct {
		name string
		gen  func(*schema, Config) ([]byte, error)
	}
	jobs := []job{
		{path.Join(cfg.Dir, cfg.Package+".shrinkray.go"), genModel},
		{path.Join(cfg.Dir, cfg.Package+"_json.shrinkray.go"), genJSON},
	}
	if cfg.AdapterDir != "" {
		jobs = append(jobs,
			job{path.Join(cfg.AdapterDir, cfg.AdapterPackage+".shrinkray.go"), genAdapter},
			job{path.Join(cfg.AdapterDir, cfg.AdapterPackage+"_conformance.shrinkray_test.go"), genConformance})
	}
	for _, j := range jobs {
		src, err := j.gen(s, cfg)
		if err != nil {
			return fmt.Errorf("shrinkray: %s: %w", j.name, err)
		}
		if _, err := gen.NewGeneratedFile(j.name, "").Write(src); err != nil {
			return err
		}
	}
	return nil
}

// schema is the closure of messages and enums to generate.
type schema struct {
	msgs        []*protogen.Message
	enums       []*protogen.Enum
	sources     []string
	fingerprint string
	fileOf      map[protoreflect.FullName]*protogen.File
}

func collect(gen *protogen.Plugin, cfg Config) (*schema, error) {
	msgByName := map[protoreflect.FullName]*protogen.Message{}
	fileOf := map[protoreflect.FullName]*protogen.File{}
	var allMsgs []*protogen.Message
	var allEnums []*protogen.Enum
	var walk func(f *protogen.File, ms []*protogen.Message)
	walk = func(f *protogen.File, ms []*protogen.Message) {
		for _, m := range ms {
			if m.Desc.IsMapEntry() {
				continue
			}
			msgByName[m.Desc.FullName()] = m
			fileOf[m.Desc.FullName()] = f
			allMsgs = append(allMsgs, m)
			for _, e := range m.Enums {
				fileOf[e.Desc.FullName()] = f
				allEnums = append(allEnums, e)
			}
			walk(f, m.Messages)
		}
	}
	for _, f := range gen.Files {
		for _, e := range f.Enums {
			fileOf[e.Desc.FullName()] = f
			allEnums = append(allEnums, e)
		}
		walk(f, f.Messages)
	}

	roots := cfg.Roots
	if len(roots) == 0 {
		for _, m := range allMsgs {
			if fileOf[m.Desc.FullName()].Generate {
				roots = append(roots, m.Desc.FullName())
			}
		}
	}

	needMsg := map[protoreflect.FullName]bool{}
	needEnum := map[protoreflect.FullName]bool{}
	var visit func(m *protogen.Message, via string) error
	visit = func(m *protogen.Message, via string) error {
		name := m.Desc.FullName()
		if needMsg[name] {
			return nil
		}
		if strings.HasPrefix(string(name), "google.protobuf.") {
			return fmt.Errorf("shrinkray: %s uses well-known type %s, whose JSON form is special; well-known types are not supported", via, name)
		}
		if syn := fileOf[name].Desc.Syntax(); syn != protoreflect.Proto3 {
			return fmt.Errorf("shrinkray: %s is %s; only proto3 is supported", name, syn)
		}
		if m.Desc.ExtensionRanges().Len() > 0 {
			return fmt.Errorf("shrinkray: %s declares extensions, which are not supported", name)
		}
		needMsg[name] = true
		for _, f := range m.Fields {
			where := string(f.Desc.FullName())
			if f.Desc.Kind() == protoreflect.GroupKind {
				return fmt.Errorf("shrinkray: %s is a group, which is not supported", where)
			}
			t := f
			if f.Desc.IsMap() {
				t = f.Message.Fields[1]
			}
			switch {
			case t.Message != nil:
				if err := visit(t.Message, where); err != nil {
					return err
				}
			case t.Enum != nil:
				if strings.HasPrefix(string(t.Enum.Desc.FullName()), "google.protobuf.") {
					return fmt.Errorf("shrinkray: %s uses well-known enum %s, which is not supported", where, t.Enum.Desc.FullName())
				}
				needEnum[t.Enum.Desc.FullName()] = true
			}
		}
		return nil
	}
	for _, r := range roots {
		m, ok := msgByName[r]
		if !ok {
			return nil, fmt.Errorf("shrinkray: root message %s not found", r)
		}
		if err := visit(m, string(r)); err != nil {
			return nil, err
		}
	}

	s := &schema{fileOf: fileOf}
	for _, m := range allMsgs {
		if needMsg[m.Desc.FullName()] {
			s.msgs = append(s.msgs, m)
		}
	}
	for _, e := range allEnums {
		if needEnum[e.Desc.FullName()] {
			s.enums = append(s.enums, e)
		}
	}

	// Source files, and a fingerprint of everything that shapes the code.
	h := sha256.New()
	for _, m := range s.msgs {
		if p := fileOf[m.Desc.FullName()].Desc.Path(); !slices.Contains(s.sources, p) {
			s.sources = append(s.sources, p)
		}
		dp := protodesc.ToDescriptorProto(m.Desc)
		dp.NestedType, dp.EnumType, dp.Options = nil, nil, nil
		for _, f := range dp.Field {
			f.Options = nil
		}
		b, _ := proto.MarshalOptions{Deterministic: true}.Marshal(dp)
		fmt.Fprintf(h, "%s\x00%d\x00", m.Desc.FullName(), len(b))
		h.Write(b)
	}
	for _, e := range s.enums {
		ep := protodesc.ToEnumDescriptorProto(e.Desc)
		ep.Options = nil
		for _, v := range ep.Value {
			v.Options = nil
		}
		b, _ := proto.MarshalOptions{Deterministic: true}.Marshal(ep)
		fmt.Fprintf(h, "%s\x00%d\x00", e.Desc.FullName(), len(b))
		h.Write(b)
	}
	s.fingerprint = fmt.Sprintf("sha256:%x", h.Sum(nil))[:23]

	return s, checkNames(s)
}

// checkNames reports Go identifiers the light package would declare twice,
// which happens when the closure spans proto packages with clashing names.
func checkNames(s *schema) error {
	seen := map[string]string{"AppendJSONString": "shrinkray runtime"}
	use := func(id, what string) error {
		if prev, ok := seen[id]; ok {
			return fmt.Errorf("shrinkray: Go name %s is declared by both %s and %s", id, prev, what)
		}
		seen[id] = what
		return nil
	}
	for _, m := range s.msgs {
		if err := use(m.GoIdent.GoName, string(m.Desc.FullName())); err != nil {
			return err
		}
		for _, o := range realOneofs(m) {
			for _, f := range o.Fields {
				if err := use(f.GoIdent.GoName, string(f.Desc.FullName())+" (oneof wrapper)"); err != nil {
					return err
				}
			}
		}
	}
	for _, e := range s.enums {
		n := e.GoIdent.GoName
		for _, id := range []string{n, n + "_name", n + "_value"} {
			if err := use(id, string(e.Desc.FullName())); err != nil {
				return err
			}
		}
		for _, v := range e.Values {
			if err := use(v.GoIdent.GoName, string(v.Desc.FullName())); err != nil {
				return err
			}
		}
	}
	return nil
}

// Write writes files under root.
func Write(root string, files []File) error {
	for _, f := range files {
		p := filepath.Join(root, filepath.FromSlash(f.Path))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, f.Content, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// DriftError lists generated files on disk that differ from what the
// current schema generates, or that are missing or stale.
type DriftError struct {
	Problems []string
}

func (e *DriftError) Error() string {
	return "shrinkray: generated code is out of date with the proto schema; regenerate:\n  " +
		strings.Join(e.Problems, "\n  ")
}

// Check compares files with what is on disk under root. It also reports
// generated files (*.shrinkray.go, *.shrinkray_test.go) in the output
// directories that the current schema no longer produces.
func Check(root string, files []File) error {
	var problems []string
	want := map[string]bool{}
	dirs := map[string]bool{}
	for _, f := range files {
		p := filepath.Join(root, filepath.FromSlash(f.Path))
		want[p] = true
		dirs[filepath.Dir(p)] = true
		cur, err := os.ReadFile(p)
		switch {
		case errors.Is(err, os.ErrNotExist):
			problems = append(problems, f.Path+": missing")
		case err != nil:
			return err
		case !bytes.Equal(cur, f.Content):
			problems = append(problems, f.Path+": "+firstDiff(cur, f.Content))
		}
	}
	for d := range dirs {
		ents, _ := os.ReadDir(d)
		for _, e := range ents {
			p := filepath.Join(d, e.Name())
			if (strings.HasSuffix(e.Name(), ".shrinkray.go") || strings.HasSuffix(e.Name(), ".shrinkray_test.go")) && !want[p] {
				problems = append(problems, filepath.ToSlash(p)+": stale (no longer generated)")
			}
		}
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return &DriftError{Problems: problems}
	}
	return nil
}

func firstDiff(have, want []byte) string {
	h, w := codeLines(have), codeLines(want)
	for i := 0; i < len(h) || i < len(w); i++ {
		var a, b string
		if i < len(h) {
			a = h[i]
		}
		if i < len(w) {
			b = w[i]
		}
		if a != b {
			return fmt.Sprintf("differs at line %d:\n      have: %s\n      want: %s", i+1, strings.TrimSpace(a), strings.TrimSpace(b))
		}
	}
	return "schema fingerprint differs"
}

// codeLines splits src into lines, blanking the schema fingerprint so that a
// diff points at the first changed line of code.
func codeLines(src []byte) []string {
	lines := strings.Split(string(src), "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, "// schema: ") {
			lines[i] = ""
		}
	}
	return lines
}
