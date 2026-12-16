package shrinkray

import (
	"fmt"
	"strings"

	"google.golang.org/protobuf/compiler/protogen"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// adapterCtx knows how to name light and proto types in the adapter package.
type adapterCtx struct {
	p      *printer
	s      *schema
	light  string                          // qualifier of the light package, with dot
	protoQ map[protoreflect.FullName]string // qualifier of each type's proto package, with dot
}

func newAdapterCtx(p *printer, s *schema, cfg Config) *adapterCtx {
	a := &adapterCtx{p: p, s: s, protoQ: map[protoreflect.FullName]string{}}
	a.light = p.useAs(cfg.ImportPath, cfg.Package) + "."
	names := map[string]string{} // package name -> import path, to keep aliases unique
	names[cfg.Package] = cfg.ImportPath
	alias := func(f *protogen.File) string {
		ip, name := string(f.GoImportPath), string(f.GoPackageName)
		for i := 2; names[name] != "" && names[name] != ip; i++ {
			name = fmt.Sprintf("%s%d", f.GoPackageName, i)
		}
		names[name] = ip
		return p.useAs(ip, name) + "."
	}
	for _, m := range s.msgs {
		a.protoQ[m.Desc.FullName()] = alias(s.fileOf[m.Desc.FullName()])
	}
	for _, e := range s.enums {
		a.protoQ[e.Desc.FullName()] = alias(s.fileOf[e.Desc.FullName()])
	}
	return a
}

func (a *adapterCtx) protoName(m *protogen.Message) string {
	return a.protoQ[m.Desc.FullName()] + m.GoIdent.GoName
}

func (a *adapterCtx) protoEnum(e *protogen.Enum) string {
	return a.protoQ[e.Desc.FullName()] + e.GoIdent.GoName
}

// conv converts one value of f held in expr, in direction toProto.
func (a *adapterCtx) conv(f *protogen.Field, expr string, toProto bool) string {
	switch {
	case f.Message != nil:
		if toProto {
			return f.Message.GoIdent.GoName + "ToProto(" + expr + ")"
		}
		return f.Message.GoIdent.GoName + "FromProto(" + expr + ")"
	case f.Enum != nil:
		if toProto {
			return a.protoEnum(f.Enum) + "(" + expr + ")"
		}
		return a.light + f.Enum.GoIdent.GoName + "(" + expr + ")"
	}
	return expr
}

// elem is the Go type of one value of f on the target side.
func (a *adapterCtx) elem(f *protogen.Field, toProto bool) string {
	switch {
	case f.Message != nil:
		if toProto {
			return "*" + a.protoName(f.Message)
		}
		return "*" + a.light + f.Message.GoIdent.GoName
	case f.Enum != nil:
		if toProto {
			return a.protoEnum(f.Enum)
		}
		return a.light + f.Enum.GoIdent.GoName
	}
	return scalarGoType(f.Desc.Kind())
}

func (a *adapterCtx) genFunc(m *protogen.Message, toProto bool) {
	p := a.p
	lightT := "*" + a.light + m.GoIdent.GoName
	protoT := "*" + a.protoName(m)
	in, out, fn := lightT, protoT, m.GoIdent.GoName+"ToProto"
	if !toProto {
		in, out, fn = protoT, lightT, m.GoIdent.GoName+"FromProto"
	}
	dst := strings.TrimPrefix(out, "*")
	if toProto {
		p.P("// ", fn, " converts x to the proto message. It returns nil for nil.")
	} else {
		p.P("// ", fn, " converts the proto message x to the light struct. It returns nil for nil.")
	}
	p.P("func ", fn, "(x ", in, ") ", out, " {")
	p.P("if x == nil {")
	p.P("return nil")
	p.P("}")
	p.P("out := &", dst, "{}")
	wrapQ := a.light
	if toProto {
		wrapQ = a.protoQ[m.Desc.FullName()]
	}
	for _, f := range m.Fields {
		fx, ox := "x."+f.GoName, "out."+f.GoName
		switch {
		case inRealOneof(f):
			if f != f.Oneof.Fields[0] {
				continue
			}
			srcQ := a.protoQ[m.Desc.FullName()]
			if toProto {
				srcQ = a.light
			}
			p.P("switch v := x.", f.Oneof.GoName, ".(type) {")
			for _, of := range f.Oneof.Fields {
				p.P("case *", srcQ, of.GoIdent.GoName, ":")
				p.P("if v != nil {")
				p.P("out.", f.Oneof.GoName, " = &", wrapQ, of.GoIdent.GoName, "{", of.GoName, ": ", a.conv(of, "v."+of.GoName, toProto), "}")
				p.P("}")
			}
			p.P("}")
		case f.Desc.IsMap():
			kf, vf := f.Message.Fields[0], f.Message.Fields[1]
			p.P("if ", fx, " != nil {")
			p.P(ox, " = make(map[", scalarGoType(kf.Desc.Kind()), "]", a.elem(vf, toProto), ", len(", fx, "))")
			p.P("for k, v := range ", fx, " {")
			p.P(ox, "[k] = ", a.conv(vf, "v", toProto))
			p.P("}")
			p.P("}")
		case f.Desc.IsList():
			p.P("if ", fx, " != nil {")
			p.P(ox, " = make([]", a.elem(f, toProto), ", len(", fx, "))")
			p.P("for i, v := range ", fx, " {")
			p.P(ox, "[i] = ", a.conv(f, "v", toProto))
			p.P("}")
			p.P("}")
		case isOptionalScalar(f):
			p.P("if ", fx, " != nil {")
			p.P("v := ", a.conv(f, "*"+fx, toProto))
			p.P(ox, " = &v")
			p.P("}")
		default:
			p.P(ox, " = ", a.conv(f, fx, toProto))
		}
	}
	p.P("return out")
	p.P("}")
	p.P()
}

func genAdapter(s *schema, cfg Config) ([]byte, error) {
	p := newPrinter()
	a := newAdapterCtx(p, s, cfg)
	for _, m := range s.msgs {
		a.genFunc(m, true)
		a.genFunc(m, false)
	}
	doc := fmt.Sprintf("// Package %s converts between the light structs in %s and the proto\n"+
		"// messages. Bytes fields share their backing arrays; everything else is copied.\n",
		cfg.AdapterPackage, cfg.ImportPath)
	return p.bytes(s, cfg.AdapterBuildConstraint, cfg.AdapterPackage, doc)
}

func genConformance(s *schema, cfg Config) ([]byte, error) {
	p := newPrinter()
	a := newAdapterCtx(p, s, cfg)
	delete(p.imports, cfg.ImportPath) // the test only names proto types and adapter functions
	for _, pkg := range []string{"bytes", "encoding/json", "math", "math/rand/v2", "reflect", "strings", "testing",
		"google.golang.org/protobuf/encoding/protojson", "google.golang.org/protobuf/proto",
		"google.golang.org/protobuf/reflect/protoreflect"} {
		p.use(pkg)
	}
	p.P("// shrinkrayCases lists every generated message: a constructor for the proto")
	p.P("// message and a function converting it to the light struct and back, which")
	p.P("// also returns the light struct's JSON.")
	p.P("var shrinkrayCases = []struct {")
	p.P("name  string")
	p.P("new   func() proto.Message")
	p.P("round func(proto.Message) ([]byte, []byte, proto.Message)")
	p.P("}{")
	for _, m := range s.msgs {
		n := m.GoIdent.GoName
		p.P("{", fmt.Sprintf("%q", m.Desc.FullName()), ", func() proto.Message { return new(", a.protoName(m), ") },")
		p.P("func(pm proto.Message) ([]byte, []byte, proto.Message) {")
		p.P("l := ", n, "FromProto(pm.(*", a.protoName(m), "))")
		p.P("strict, err := l.MarshalJSON()")
		p.P("if err != nil {")
		p.P("strict = nil")
		p.P("}")
		p.P("return l.AppendJSON(nil), strict, ", n, "ToProto(l)")
		p.P("}},")
	}
	p.P("}")
	p.P()
	p.P("var shrinkrayProtoJSON = protojson.MarshalOptions{UseProtoNames: ", cfg.UseProtoNames, "}")
	p.P(strings.TrimSpace(conformanceSrc))
	return p.bytes(s, cfg.AdapterBuildConstraint, cfg.AdapterPackage, "")
}

const conformanceSrc = `
// TestShrinkrayConformance fills random proto messages of every generated
// type and checks that the light struct's JSON equals protojson's output (key
// order aside; number literals compared exactly) and that converting to the
// light struct and back loses nothing.
func TestShrinkrayConformance(t *testing.T) {
	n := uint64(300)
	if testing.Short() {
		n = 30
	}
	for i, c := range shrinkrayCases {
		t.Run(c.name, func(t *testing.T) {
			shrinkrayCheck(t, c.new(), c.round)
			for seed := uint64(0); seed < n; seed++ {
				m := c.new()
				shrinkrayFill(m.ProtoReflect(), rand.New(rand.NewPCG(seed, uint64(i))), 0)
				shrinkrayCheck(t, m, c.round)
			}
		})
	}
}

// FuzzShrinkrayConformance runs the same check from fuzzer-chosen seeds.
func FuzzShrinkrayConformance(f *testing.F) {
	f.Add(uint64(0), uint64(0), uint64(0))
	f.Fuzz(func(t *testing.T, which, s1, s2 uint64) {
		c := shrinkrayCases[which%uint64(len(shrinkrayCases))]
		m := c.new()
		shrinkrayFill(m.ProtoReflect(), rand.New(rand.NewPCG(s1, s2)), 0)
		shrinkrayCheck(t, m, c.round)
	})
}

func shrinkrayCheck(t *testing.T, m proto.Message, round func(proto.Message) ([]byte, []byte, proto.Message)) {
	t.Helper()
	got, strict, back := round(m)
	want, err := shrinkrayProtoJSON.Marshal(m)
	if err != nil {
		t.Fatalf("protojson: %v", err)
	}
	if !shrinkrayJSONEqual(t, want, got) {
		t.Fatalf("JSON differs from protojson\nprotojson: %s\nshrinkray: %s", want, got)
	}
	if !bytes.Equal(strict, got) {
		t.Fatalf("MarshalJSON differs from AppendJSON\nMarshalJSON: %s\nAppendJSON:  %s", strict, got)
	}
	a, err1 := proto.MarshalOptions{Deterministic: true}.Marshal(m)
	b, err2 := proto.MarshalOptions{Deterministic: true}.Marshal(back)
	if err1 != nil || err2 != nil || !bytes.Equal(a, b) {
		t.Fatalf("round trip through the light struct changed the message\nbefore: %v\nafter:  %v", m, back)
	}
}

func shrinkrayJSONEqual(t *testing.T, want, got []byte) bool {
	t.Helper()
	parse := func(b []byte) any {
		d := json.NewDecoder(bytes.NewReader(b))
		d.UseNumber()
		var v any
		if err := d.Decode(&v); err != nil {
			t.Fatalf("invalid JSON %v: %s", err, b)
		}
		return v
	}
	return reflect.DeepEqual(parse(want), parse(got))
}

var shrinkrayStrings = []string{"", "a", "type", "\"", "\\", "\n", "\r\t", "\b\f", "\x00", "\x1f", "\x7f",
	"<&>", "  ", "é", "日本", "😀", "{\"k\":1}", " ", "/"}

func shrinkrayFill(m protoreflect.Message, r *rand.Rand, depth int) {
	fields := m.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		f := fields.Get(i)
		if r.IntN(3) == 0 {
			continue
		}
		switch {
		case f.IsMap():
			if depth > 3 {
				continue
			}
			mp := m.Mutable(f).Map()
			for n := r.IntN(4); n > 0; n-- {
				k := shrinkrayScalar(f.MapKey(), r).MapKey()
				if f.MapValue().Message() != nil {
					v := mp.NewValue()
					shrinkrayFill(v.Message(), r, depth+1)
					mp.Set(k, v)
				} else {
					mp.Set(k, shrinkrayScalar(f.MapValue(), r))
				}
			}
		case f.IsList():
			if f.Message() != nil && depth > 3 {
				continue
			}
			l := m.Mutable(f).List()
			for n := r.IntN(4); n > 0; n-- {
				if f.Message() != nil {
					v := l.NewElement()
					shrinkrayFill(v.Message(), r, depth+1)
					l.Append(v)
				} else {
					l.Append(shrinkrayScalar(f, r))
				}
			}
		case f.Message() != nil:
			if depth > 3 {
				continue
			}
			shrinkrayFill(m.Mutable(f).Message(), r, depth+1)
		default:
			m.Set(f, shrinkrayScalar(f, r))
		}
	}
}

func shrinkrayScalar(f protoreflect.FieldDescriptor, r *rand.Rand) protoreflect.Value {
	pick := func(n int) int { return r.IntN(n) }
	switch f.Kind() {
	case protoreflect.BoolKind:
		return protoreflect.ValueOfBool(pick(2) == 0)
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind:
		return protoreflect.ValueOfInt32([]int32{0, 1, -1, math.MaxInt32, math.MinInt32, r.Int32(), -r.Int32()}[pick(7)])
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind:
		return protoreflect.ValueOfUint32([]uint32{0, 1, math.MaxUint32, r.Uint32()}[pick(4)])
	case protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		return protoreflect.ValueOfInt64([]int64{0, 1, -1, math.MaxInt64, math.MinInt64, r.Int64(), -r.Int64(), 1 << 53}[pick(8)])
	case protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		return protoreflect.ValueOfUint64([]uint64{0, 1, math.MaxUint64, r.Uint64()}[pick(4)])
	case protoreflect.FloatKind:
		// Includes both sides of protojson's switch to exponent form (1e-6, 1e21).
		v := []float32{0, float32(math.Copysign(0, -1)), 1.5, -2.25, float32(math.NaN()), float32(math.Inf(1)), float32(math.Inf(-1)),
			1e-7, 1e-6, 9.99e-7, 1e20, 5e20, 1e21, math.MaxFloat32, math.SmallestNonzeroFloat32, 0.1, r.Float32() * 1e6}[pick(17)]
		return protoreflect.ValueOfFloat32(v)
	case protoreflect.DoubleKind:
		v := []float64{0, math.Copysign(0, -1), 1.5, -2.25, math.NaN(), math.Inf(1), math.Inf(-1),
			1e-7, 1e-6, 9.99e-7, 1e20, 5e20, 1e21, math.MaxFloat64, math.SmallestNonzeroFloat64, 0.1, 123456789.125,
			r.NormFloat64() * 1e10, math.Float64frombits(r.Uint64())}[pick(19)]
		return protoreflect.ValueOfFloat64(v)
	case protoreflect.StringKind:
		var sb strings.Builder
		for n := pick(4); n > 0; n-- {
			sb.WriteString(shrinkrayStrings[pick(len(shrinkrayStrings))])
		}
		return protoreflect.ValueOfString(sb.String())
	case protoreflect.BytesKind:
		b := make([]byte, pick(9))
		for i := range b {
			b[i] = byte(r.Uint32())
		}
		return protoreflect.ValueOfBytes(b)
	case protoreflect.EnumKind:
		vals := f.Enum().Values()
		if pick(8) == 0 {
			return protoreflect.ValueOfEnum(protoreflect.EnumNumber(1000 + r.Int32N(1000)))
		}
		return protoreflect.ValueOfEnum(vals.Get(pick(vals.Len())).Number())
	}
	panic("unexpected kind " + f.Kind().String())
}
`
