# shrinkray

Generates plain Go structs from protobuf descriptors, with protojson-compatible JSON encoding and no
protobuf dependency.

Importing a generated protobuf message pulls in the protobuf runtime, and gRPC, `net/http` and much of
`crypto` when the package also holds service stubs. Code that only reads and writes the messages doesn't need
any of that.

## Output

| File | Contents | Imports |
| --- | --- | --- |
| `<pkg>.shrinkray.go` | Structs, oneof wrappers, enums, getters. Same identifiers as protoc-gen-go, so callers only change the import. | stdlib |
| `<pkg>_json.shrinkray.go` | `AppendJSON` / `MarshalJSON` per message, same JSON as `protojson.Marshal`, without reflection. | stdlib |
| `<adapter>.shrinkray.go` (optional) | `XToProto` / `XFromProto` per message. | proto package |
| `<adapter>_conformance.shrinkray_test.go` | Test and fuzz target that compare JSON with protojson and round-trip through the proto types on random messages. | protobuf (tests only) |

## Drift

- `shrinkray -check` / `shrinkray.Check` exits 1 if the files on disk differ from what the current schema
  generates, and reports the first changed line.
- Each file records a `// schema: sha256:…` fingerprint of the messages and enums it covers. Options and
  messages outside the roots are ignored.
- The generated conformance test catches behaviour changes, such as a protojson update, that a text diff
  can't.

## Usage

From compiled Go descriptors:

```go
files, err := shrinkray.GenerateFiles(shrinkray.Config{
    Package: "model", Dir: "internal/model", ImportPath: "example.com/x/internal/model",
    AdapterPackage: "adapter", AdapterDir: "internal/adapter", AdapterBuildConstraint: "!wasm",
}, (*examplepb.Order)(nil).ProtoReflect().Descriptor())
// shrinkray.Write(".", files) or shrinkray.Check(".", files)
```

From a descriptor set (`buf build -o set.binpb`):

```
shrinkray -desc set.binpb -root example.v1.Order -package model -dir internal/model \
  -import example.com/x/internal/model -adapter-package adapter -adapter-dir internal/adapter [-check]
```

As a protoc/buf plugin, `protoc-gen-shrinkray` takes the options `package`, `dir`, `import`,
`adapter_package`, `adapter_dir`, `adapter_build`, `roots` (`+`-separated) and `proto_names`.

## Scope

Supported:

- proto3 scalars, enums (including aliases and unknown values), nested and recursive messages
- `repeated`, maps with any key kind, oneofs, proto3 `optional`
- `json_name` and `UseProtoNames`

Only messages reachable from the roots are generated.

Rejected with an error: proto2, editions, groups, extensions, and `google.protobuf.*` well-known types.

Not generated: JSON decoding and binary wire encoding.

## Tests

`go test ./...` runs:

- **Kitchen sink:** a schema covering the supported features, generated alongside protoc-gen-go. The test
  builds it, runs vet, runs the conformance test against protojson, and checks that the structs build
  for `wasip1` with no protobuf imports.
- **Mutation:** six planted bugs in the generated code, each of which must make the conformance test fail.
- **Drift:** adding a field makes `Check` fail; changing a message outside the roots doesn't.
- **Unsupported input:** well-known types return an error.
