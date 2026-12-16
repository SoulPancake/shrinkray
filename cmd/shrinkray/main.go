// Command shrinkray generates protobuf-free Go structs, a protojson-compatible
// JSON encoder, a proto adapter and a conformance test from a protobuf
// FileDescriptorSet (`buf build -o set.binpb`, or protoc with
// --include_imports --descriptor_set_out).
//
//	shrinkray -desc set.binpb -root pkg.Msg -package light -dir light \
//	    -import example.com/x/light -adapter-dir lightpb -adapter-package lightpb
//
// With -check it writes nothing and exits 1 if the files on disk differ from
// what the descriptor set generates: run it in CI to enforce that the light
// structs match the proto schema.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/soulpancake/shrinkray"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

type rootsFlag []protoreflect.FullName

func (r *rootsFlag) String() string { return fmt.Sprint(*r) }
func (r *rootsFlag) Set(v string) error {
	for _, s := range strings.Split(v, ",") {
		*r = append(*r, protoreflect.FullName(strings.TrimSpace(s)))
	}
	return nil
}

func main() {
	var cfg shrinkray.Config
	var roots rootsFlag
	desc := flag.String("desc", "", "FileDescriptorSet file (binary)")
	out := flag.String("out", ".", "output root directory")
	check := flag.Bool("check", false, "write nothing; exit 1 if generated files are out of date")
	flag.Var(&roots, "root", "root message full name (repeatable, or comma-separated); default: all messages")
	flag.StringVar(&cfg.Package, "package", "", "Go package name of the light package")
	flag.StringVar(&cfg.Dir, "dir", "", "light package directory, relative to -out")
	flag.StringVar(&cfg.ImportPath, "import", "", "light package import path (needed with an adapter)")
	flag.StringVar(&cfg.AdapterPackage, "adapter-package", "", "adapter package name")
	flag.StringVar(&cfg.AdapterDir, "adapter-dir", "", "adapter directory, relative to -out; empty: no adapter")
	flag.StringVar(&cfg.AdapterBuildConstraint, "adapter-build", "", "//go:build constraint for adapter files, e.g. !wasm")
	flag.BoolVar(&cfg.UseProtoNames, "proto-names", false, "JSON keys are proto field names (protojson UseProtoNames)")
	flag.Parse()
	cfg.Roots = roots

	if *desc == "" || cfg.Package == "" {
		flag.Usage()
		os.Exit(2)
	}
	raw, err := os.ReadFile(*desc)
	if err != nil {
		fail(err)
	}
	set := new(descriptorpb.FileDescriptorSet)
	if err := proto.Unmarshal(raw, set); err != nil {
		fail(fmt.Errorf("%s: %w", *desc, err))
	}
	files, err := shrinkray.GenerateFromSet(cfg, set)
	if err != nil {
		fail(err)
	}
	if *check {
		if err := shrinkray.Check(*out, files); err != nil {
			fail(err)
		}
		fmt.Printf("shrinkray: %d files up to date\n", len(files))
		return
	}
	if err := shrinkray.Write(*out, files); err != nil {
		fail(err)
	}
}

func fail(err error) {
	var d *shrinkray.DriftError
	fmt.Fprintln(os.Stderr, err)
	if errors.As(err, &d) {
		os.Exit(1)
	}
	os.Exit(2)
}
