package shrinkray

import (
	"encoding/json"
	"fmt"
	"strings"

	"google.golang.org/protobuf/compiler/protogen"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// jsonKey is the Go string literal of `"name":` for f.
func jsonKey(f *protogen.Field, cfg Config) string {
	name := f.Desc.JSONName()
	if cfg.UseProtoNames {
		name = f.Desc.TextName()
	}
	q, _ := json.Marshal(name)
	return fmt.Sprintf("%q", string(q)+":")
}

// appendValue returns statements appending the JSON form of one value of f,
// held in expr, to b. Message values may be nil and are written as {}.
func appendValue(p *printer, f *protogen.Field, expr string) string {
	switch {
	case f.Message != nil:
		return fmt.Sprintf("b = %s.appendJSON(b, e)", expr)
	case f.Enum != nil:
		return fmt.Sprintf("b = shrinkrayEnum(b, int32(%s), %s_name)", expr, f.Enum.GoIdent.GoName)
	}
	sc := p.use("strconv")
	switch f.Desc.Kind() {
	case protoreflect.BoolKind:
		return fmt.Sprintf("b = %s.AppendBool(b, %s)", sc, expr)
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind:
		return fmt.Sprintf("b = %s.AppendInt(b, int64(%s), 10)", sc, expr)
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind:
		return fmt.Sprintf("b = %s.AppendUint(b, uint64(%s), 10)", sc, expr)
	case protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		return fmt.Sprintf("b = append(%s.AppendInt(append(b, '\"'), %s, 10), '\"')", sc, expr)
	case protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		return fmt.Sprintf("b = append(%s.AppendUint(append(b, '\"'), %s, 10), '\"')", sc, expr)
	case protoreflect.FloatKind:
		return fmt.Sprintf("b = shrinkrayFloat(b, float64(%s), 32)", expr)
	case protoreflect.DoubleKind:
		return fmt.Sprintf("b = shrinkrayFloat(b, %s, 64)", expr)
	case protoreflect.StringKind:
		return fmt.Sprintf("b = shrinkrayString(b, e, %s)", expr)
	case protoreflect.BytesKind:
		return fmt.Sprintf("b = shrinkrayBytes(b, %s)", expr)
	}
	panic("shrinkray: unexpected kind " + f.Desc.Kind().String())
}

// present is the condition under which protojson writes a singular field
// with implicit presence.
func present(p *printer, f *protogen.Field, expr string) string {
	switch {
	case f.Message != nil:
		return expr + " != nil"
	case f.Enum != nil:
		return expr + " != 0"
	}
	switch f.Desc.Kind() {
	case protoreflect.BoolKind:
		return expr
	case protoreflect.StringKind, protoreflect.BytesKind:
		return "len(" + expr + ") > 0"
	case protoreflect.FloatKind:
		return p.use("math") + ".Float32bits(" + expr + ") != 0"
	case protoreflect.DoubleKind:
		return p.use("math") + ".Float64bits(" + expr + ") != 0"
	}
	return expr + " != 0"
}

func genJSON(s *schema, cfg Config) ([]byte, error) {
	p := newPrinter()
	for _, m := range s.msgs {
		name := m.GoIdent.GoName
		p.P("// AppendJSON appends x as JSON, in the form protojson.Marshal writes for the")
		p.P("// proto message (key order and whitespace aside), without reflection.")
		p.P("// Invalid UTF-8 in strings is written as U+FFFD; MarshalJSON reports it instead.")
		p.P("func (x *", name, ") AppendJSON(b []byte) []byte {")
		p.P("var e shrinkrayEncoder")
		p.P("return x.appendJSON(b, &e)")
		p.P("}")
		p.P()
		p.P("// MarshalJSON returns x as JSON, as protojson.Marshal does, failing on invalid UTF-8.")
		p.P("func (x *", name, ") MarshalJSON() ([]byte, error) {")
		p.P("var e shrinkrayEncoder")
		p.P("b := x.appendJSON(nil, &e)")
		p.P("if e.err != nil {")
		p.P("return nil, e.err")
		p.P("}")
		p.P("return b, nil")
		p.P("}")
		p.P()
		p.P("func (x *", name, ") appendJSON(b []byte, e *shrinkrayEncoder) []byte {")
		p.P("if x == nil {")
		p.P(`return append(b, "{}"...)`)
		p.P("}")
		if len(m.Fields) == 0 {
			p.P(`return append(b, "{}"...)`)
			p.P("}")
			p.P()
			continue
		}
		p.P("b = append(b, '{')")
		p.P("n := 0")
		for _, f := range m.Fields {
			fx := "x." + f.GoName
			key := jsonKey(f, cfg)
			switch {
			case inRealOneof(f):
				if f != f.Oneof.Fields[0] {
					continue
				}
				p.P("switch v := x.", f.Oneof.GoName, ".(type) {")
				for _, of := range f.Oneof.Fields {
					p.P("case *", of.GoIdent.GoName, ":")
					p.P("if v != nil {")
					p.P("b = shrinkrayKey(b, &n, ", jsonKey(of, cfg), ")")
					p.P(appendValue(p, of, "v."+of.GoName))
					p.P("}")
				}
				p.P("}")
			case f.Desc.IsMap():
				kf, vf := f.Message.Fields[0], f.Message.Fields[1]
				p.P("if len(", fx, ") > 0 {")
				p.P("b = shrinkrayKey(b, &n, ", key, ")")
				p.P("keys := make([]", scalarGoType(kf.Desc.Kind()), ", 0, len(", fx, "))")
				p.P("for k := range ", fx, " {")
				p.P("keys = append(keys, k)")
				p.P("}")
				if kf.Desc.Kind() == protoreflect.BoolKind {
					p.P(p.use("slices"), ".SortFunc(keys, func(a, b bool) int {")
					p.P("if a == b {")
					p.P("return 0")
					p.P("}")
					p.P("if b {")
					p.P("return -1")
					p.P("}")
					p.P("return 1")
					p.P("})")
				} else {
					p.P(p.use("slices"), ".Sort(keys)")
				}
				p.P("b = append(b, '{')")
				p.P("for i, k := range keys {")
				p.P("if i > 0 {")
				p.P("b = append(b, ',')")
				p.P("}")
				switch kf.Desc.Kind() {
				case protoreflect.StringKind:
					p.P("b = shrinkrayString(b, e, k)")
				case protoreflect.BoolKind:
					p.P("b = append(", p.use("strconv"), ".AppendBool(append(b, '\"'), k), '\"')")
				case protoreflect.Uint32Kind, protoreflect.Fixed32Kind, protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
					p.P("b = append(", p.use("strconv"), ".AppendUint(append(b, '\"'), uint64(k), 10), '\"')")
				default:
					p.P("b = append(", p.use("strconv"), ".AppendInt(append(b, '\"'), int64(k), 10), '\"')")
				}
				p.P("b = append(b, ':')")
				p.P(appendValue(p, vf, fx+"[k]"))
				p.P("}")
				p.P("b = append(b, '}')")
				p.P("}")
			case f.Desc.IsList():
				p.P("if len(", fx, ") > 0 {")
				p.P("b = shrinkrayKey(b, &n, ", key, ")")
				p.P("b = append(b, '[')")
				p.P("for i, v := range ", fx, " {")
				p.P("if i > 0 {")
				p.P("b = append(b, ',')")
				p.P("}")
				p.P(appendValue(p, f, "v"))
				p.P("}")
				p.P("b = append(b, ']')")
				p.P("}")
			case isOptionalScalar(f), isOptionalBytes(f):
				deref := "*" + fx
				if isOptionalBytes(f) {
					deref = fx
				}
				p.P("if ", fx, " != nil {")
				p.P("b = shrinkrayKey(b, &n, ", key, ")")
				p.P(appendValue(p, f, deref))
				p.P("}")
			default:
				p.P("if ", present(p, f, fx), " {")
				p.P("b = shrinkrayKey(b, &n, ", key, ")")
				p.P(appendValue(p, f, fx))
				p.P("}")
			}
		}
		p.P("return append(b, '}')")
		p.P("}")
		p.P()
	}

	// Runtime helpers, written into every light package so it needs no
	// shrinkray import. They follow google.golang.org/protobuf's
	// internal/encoding/json, which protojson uses.
	for _, pkg := range []string{"strconv", "math", "unicode/utf8", "encoding/base64", "errors"} {
		p.use(pkg)
	}
	p.P(strings.TrimSpace(runtimeSrc))
	return p.bytes(s, "", cfg.Package, "")
}

const runtimeSrc = `
type shrinkrayEncoder struct{ err error }

var errShrinkrayInvalidUTF8 = errors.New("invalid UTF-8 in string")

func shrinkrayKey(b []byte, n *int, key string) []byte {
	if *n > 0 {
		b = append(b, ',')
	}
	*n++
	return append(b, key...)
}

// AppendJSONString appends s as a JSON string, escaped as protojson escapes
// it. Invalid UTF-8 is written as U+FFFD.
func AppendJSONString(b []byte, s string) []byte {
	var e shrinkrayEncoder
	return shrinkrayString(b, &e, s)
}

func shrinkrayString(b []byte, e *shrinkrayEncoder, s string) []byte {
	const hex = "0123456789abcdef"
	b = append(b, '"')
	start := 0
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			if c >= ' ' && c != '"' && c != '\\' {
				i++
				continue
			}
			b = append(b, s[start:i]...)
			b = append(b, '\\')
			switch c {
			case '"', '\\':
				b = append(b, c)
			case '\b':
				b = append(b, 'b')
			case '\f':
				b = append(b, 'f')
			case '\n':
				b = append(b, 'n')
			case '\r':
				b = append(b, 'r')
			case '\t':
				b = append(b, 't')
			default:
				b = append(b, 'u', '0', '0', hex[c>>4], hex[c&0xf])
			}
			i++
			start = i
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			if e.err == nil {
				e.err = errShrinkrayInvalidUTF8
			}
			b = append(b, s[start:i]...)
			b = append(b, "�"...)
			i++
			start = i
			continue
		}
		i += size
	}
	b = append(b, s[start:]...)
	return append(b, '"')
}

func shrinkrayFloat(b []byte, f float64, bitSize int) []byte {
	switch {
	case math.IsNaN(f):
		return append(b, "\"NaN\""...)
	case math.IsInf(f, 1):
		return append(b, "\"Infinity\""...)
	case math.IsInf(f, -1):
		return append(b, "\"-Infinity\""...)
	}
	fmt := byte('f')
	if abs := math.Abs(f); abs != 0 {
		if bitSize == 64 && (abs < 1e-6 || abs >= 1e21) ||
			bitSize == 32 && (float32(abs) < 1e-6 || float32(abs) >= 1e21) {
			fmt = 'e'
		}
	}
	b = strconv.AppendFloat(b, f, fmt, -1, bitSize)
	if fmt == 'e' {
		n := len(b)
		if n >= 4 && b[n-4] == 'e' && b[n-3] == '-' && b[n-2] == '0' {
			b[n-2] = b[n-1]
			b = b[:n-1]
		}
	}
	return b
}

func shrinkrayBytes(b []byte, v []byte) []byte {
	b = append(b, '"')
	b = base64.StdEncoding.AppendEncode(b, v)
	return append(b, '"')
}

func shrinkrayEnum(b []byte, v int32, names map[int32]string) []byte {
	if name, ok := names[v]; ok {
		b = append(b, '"')
		b = append(b, name...)
		return append(b, '"')
	}
	return strconv.AppendInt(b, int64(v), 10)
}
`
