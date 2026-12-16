// Command protoc-gen-shrinkray is shrinkray as a protoc / buf plugin.
//
//	protoc --shrinkray_out=. --shrinkray_opt=package=light,dir=light,roots=pkg.Msg ...
//
// Options: package, dir, import, adapter_package, adapter_dir, adapter_build,
// roots (plus-separated full names), proto_names=true.
package main

import (
	"flag"
	"strings"

	"github.com/soulpancake/shrinkray"
	"google.golang.org/protobuf/compiler/protogen"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/pluginpb"
)

func main() {
	var cfg shrinkray.Config
	var flags flag.FlagSet
	roots := flags.String("roots", "", "")
	flags.StringVar(&cfg.Package, "package", "", "")
	flags.StringVar(&cfg.Dir, "dir", "", "")
	flags.StringVar(&cfg.ImportPath, "import", "", "")
	flags.StringVar(&cfg.AdapterPackage, "adapter_package", "", "")
	flags.StringVar(&cfg.AdapterDir, "adapter_dir", "", "")
	flags.StringVar(&cfg.AdapterBuildConstraint, "adapter_build", "", "")
	flags.BoolVar(&cfg.UseProtoNames, "proto_names", false, "")
	protogen.Options{ParamFunc: flags.Set}.Run(func(gen *protogen.Plugin) error {
		gen.SupportedFeatures = uint64(pluginpb.CodeGeneratorResponse_FEATURE_PROTO3_OPTIONAL)
		for _, r := range strings.Split(*roots, "+") {
			if r != "" {
				cfg.Roots = append(cfg.Roots, protoreflect.FullName(r))
			}
		}
		return shrinkray.Generate(gen, cfg)
	})
}
