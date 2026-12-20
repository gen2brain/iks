package proto

import (
	"bytes"
	"encoding/binary"
	"math/bits"
	"math/rand/v2"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

var orders = []Order{binary.LittleEndian, binary.BigEndian}

func fill(rng *rand.Rand, v reflect.Value) {
	switch v.Kind() {
	case reflect.Bool:
		v.SetBool(rng.IntN(2) == 1)
	case reflect.Uint8, reflect.Uint16, reflect.Uint32:
		v.SetUint(rng.Uint64())
	case reflect.Int8, reflect.Int16, reflect.Int32:
		v.SetInt(int64(rng.Uint64()))
	case reflect.String:
		p := make([]byte, rng.IntN(9))
		for i := range p {
			p[i] = byte('a' + rng.IntN(26))
		}

		v.SetString(string(p))
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), rng.IntN(5), 8))
		for i := range v.Len() {
			fill(rng, v.Index(i))
		}
	case reflect.Array:
		for i := range v.Len() {
			fill(rng, v.Index(i))
		}
	case reflect.Struct:
		for i := range v.NumField() {
			fill(rng, v.Field(i))
		}
	}
}

func mend(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		mend(v.Elem())
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			mend(v.Index(i))
		}
	case reflect.Struct:
		for i := range v.NumField() {
			mend(v.Field(i))
		}

		if mask, axes := v.FieldByName("ValuatorMask"), v.FieldByName("Axisvalues"); mask.IsValid() && axes.IsValid() {
			n := 0
			for _, m := range mask.Interface().([]uint32) {
				n += bits.OnesCount32(m)
			}

			axes.Set(reflect.MakeSlice(axes.Type(), n, n))

			if raw := v.FieldByName("AxisvaluesRaw"); raw.IsValid() {
				raw.Set(reflect.MakeSlice(raw.Type(), n, n))
			}
		}

		if count, labels, state := v.FieldByName("NumButtons"), v.FieldByName("Labels"), v.FieldByName("State"); count.IsValid() && labels.IsValid() && state.IsValid() {
			count.SetUint(uint64(labels.Len()))
			state.Set(reflect.MakeSlice(state.Type(), (labels.Len()+31)/32, (labels.Len()+31)/32))
		}

		if items, format := v.FieldByName("NumItems"), v.FieldByName("Format"); items.IsValid() && format.IsValid() && v.FieldByName("Data8").IsValid() {
			bits := 8 << (format.Uint() % 3)
			format.SetUint(uint64(bits))
			items.SetUint(uint64(v.FieldByName("Data" + strconv.Itoa(bits)).Len()))
		}
	}
}

func counted(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		counted(v.Elem())
	case reflect.Slice:
		for i := range v.Len() {
			counted(v.Index(i))
		}
	case reflect.Struct:
		for i := range v.NumField() {
			counted(v.Field(i))
		}

		for _, pair := range [][2]string{{"Groups", "GroupMaps"}, {"GroupsRtrn", "GroupRtrn"}, {"Which", "Maps"}, {"NamesPresent", "Names"}, {"MapsPresent", "Maps"}} {
			if mask, list := v.FieldByName(pair[0]), v.FieldByName(pair[1]); mask.IsValid() && list.IsValid() && list.Kind() == reflect.Slice {
				n := bits.OnesCount64(mask.Uint())
				list.Set(reflect.MakeSlice(list.Type(), n, n))
			}
		}
	}
}

func fix(rng *rand.Rand, v any) {
	mend(reflect.ValueOf(v))

	if e := reflect.ValueOf(v).Elem(); strings.HasPrefix(e.Type().Name(), "RandR") {
		format, data := e.FieldByName("Format"), e.FieldByName("Data")

		for _, name := range []string{"NumUnits", "NumItems"} {
			if units := e.FieldByName(name); units.IsValid() && format.IsValid() && data.IsValid() {
				format.SetUint(8)
				units.SetUint(uint64(data.Len()))
			}
		}

		for _, pair := range [][2]string{{"Sizes", "Rates"}, {"Red", "Green"}, {"Red", "Blue"}, {"AssociatedProviders", "AssociatedCapability"}} {
			if first, second := e.FieldByName(pair[0]), e.FieldByName(pair[1]); first.IsValid() && second.IsValid() {
				second.Set(reflect.MakeSlice(second.Type(), first.Len(), first.Len()))
			}
		}
	}

	if e := reflect.ValueOf(v).Elem(); strings.HasPrefix(e.Type().Name(), "Xkb") {
		for _, name := range []string{"Present", "Which", "Reported"} {
			if f := e.FieldByName(name); f.IsValid() {
				f.SetUint(0)
			}
		}

		counted(reflect.ValueOf(v))
	}

	format := []uint8{8, 16, 32}[rng.IntN(3)]
	units := rng.IntN(4)
	data := make([]byte, units*4)

	switch m := v.(type) {
	case *ChangePropertyRequest:
		m.Format, m.Data, m.DataLen = format, data, uint32(len(data)*8/int(format))
	case *GetPropertyReply:
		m.Format, m.Value, m.ValueLen = format, data, uint32(len(data)*8/int(format))
	case *ChangeKeyboardMappingRequest:
		m.KeycodeCount, m.KeysymsPerKeycode, m.Keysyms = 3, 2, make([]Keysym, 6)
	case *SetModifierMappingRequest:
		m.KeycodesPerModifier, m.Keycodes = 2, make([]Keycode, 16)
	case *GetModifierMappingReply:
		m.KeycodesPerModifier, m.Keycodes = 2, make([]Keycode, 16)
	case *RenderAddGlyphsRequest:
		m.Glyphs, m.Data = make([]RenderGlyphinfo, len(m.Glyphids)), data
	case *XFixesGetCursorImageReply:
		m.Width, m.Height = uint16(len(m.CursorImage)), 1
	case *XFixesGetCursorImageAndNameReply:
		m.Width, m.Height = uint16(len(m.CursorImage)), 1
	case *RenderCreateLinearGradientRequest:
		m.Colors = make([]RenderColor, len(m.Stops))
	case *RenderCreateRadialGradientRequest:
		m.Colors = make([]RenderColor, len(m.Stops))
	case *RenderCreateConicalGradientRequest:
		m.Colors = make([]RenderColor, len(m.Stops))
	case *InputListInputDevicesReply:
		for i := range m.Devices {
			m.Devices[i].NumClassInfo = 2
		}

		m.Infos, m.Names = make([]InputInputInfo, 2*len(m.Devices)), make([]Str, len(m.Devices))

		for i := range m.Infos {
			m.Infos[i].ClassId = uint8(i % 3)
			m.Infos[i].Valuator.Axes = make([]InputAxisInfo, i)
		}
	case *InputGetDeviceMotionEventsReply:
		m.NumAxes = 2
		for i := range m.Events {
			m.Events[i].Axisvalues = make([]int32, 2)
		}
	case *InputChangeDeviceKeyMappingRequest:
		m.KeycodeCount, m.KeysymsPerKeycode, m.Keysyms = 3, 2, make([]Keysym, 6)
	case *InputSetDeviceModifierMappingRequest:
		m.KeycodesPerModifier, m.Keymaps = 2, make([]uint8, 16)
	case *InputGetDeviceModifierMappingReply:
		m.KeycodesPerModifier, m.Keymaps = 2, make([]uint8, 16)
	}
}

type protocol struct {
	name        string
	extension   bool
	NewRequest  func(uint8) Request
	NewReply    func(uint8) Reply
	NewEvent    func(uint8) Event
	RequestName func(uint8) string
	requests    int
	replies     int
	events      int
	NewGeneric  func(uint16) Event
	generics    int
	NewSub      func(uint8) Event
	subs        int
}

var protocols = []protocol{
	{"core", false, NewRequest, NewReply, NewEvent, RequestName, 120, 40, 33, nil, 0, nil, 0},
	{"XC-MISC", true, NewXCMiscRequest, NewXCMiscReply, NewXCMiscEvent, XCMiscRequestName, 3, 3, 0, nil, 0, nil, 0},
	{"SHAPE", true, NewShapeRequest, NewShapeReply, NewShapeEvent, ShapeRequestName, 9, 4, 1, nil, 0, nil, 0},
	{"RENDER", true, NewRenderRequest, NewRenderReply, NewRenderEvent, RenderRequestName, 31, 4, 0, nil, 0, nil, 0},
	{"XFIXES", true, NewXFixesRequest, NewXFixesReply, NewXFixesEvent, XFixesRequestName, 35, 6, 2, nil, 0, nil, 0},
	{"Generic Event Extension", true, NewGenericEventRequest, NewGenericEventReply, NewGenericEventEvent, GenericEventRequestName, 1, 1, 0, nil, 0, nil, 0},
	{"XInputExtension", true, NewInputRequest, NewInputReply, NewInputEvent, InputRequestName, 61, 33, 17, NewInputGenericEvent, 32, nil, 0},
	{"XKEYBOARD", true, NewXkbRequest, NewXkbReply, NewXkbEvent, XkbRequestName, 24, 14, 0, nil, 0, NewXkbSubEvent, 12},
	{"RANDR", true, NewRandRRequest, NewRandRReply, NewRandREvent, RandRRequestName, 45, 26, 2, nil, 0, nil, 0},
}

func TestRequests(t *testing.T) {
	for _, p := range protocols {
		p.testRequests(t)
		p.testReplies(t)
		p.testEvents(t)
		p.testGenerics(t)
		p.testSubs(t)
	}
}

func (p protocol) testSubs(t *testing.T) {
	rng := rand.New(rand.NewPCG(11, 12))
	count := 0

	for kind := range 256 {
		if p.NewSub == nil || p.NewSub(uint8(kind)) == nil {
			continue
		}

		count++

		for _, order := range orders {
			for range 50 {
				e0 := p.NewSub(uint8(kind))
				fill(rng, reflect.ValueOf(e0).Elem())

				w := NewWriter(order)
				e0.Encode(w, 0x4321)

				if len(w.B) != 32 || w.B[0] != e0.Code() || w.B[1] != uint8(kind) || order.Uint16(w.B[2:]) != 0x4321 {
					t.Fatalf("%s event %d: %d bytes, header % x", p.name, kind, len(w.B), w.B[:4])
				}

				e1 := p.NewSub(uint8(kind))
				r := NewReader(order, w.B)
				e1.Decode(r)

				if r.Bad() || !reflect.DeepEqual(e0, e1) {
					t.Fatalf("%s event %d: round trip\n%+v\n%+v", p.name, kind, e0, e1)
				}
			}
		}
	}

	if count != p.subs {
		t.Fatalf("%s: %d events with a subtype, want %d", p.name, count, p.subs)
	}
}

func (p protocol) testGenerics(t *testing.T) {
	rng := rand.New(rand.NewPCG(9, 10))
	count := 0

	for kind := range 256 {
		if p.NewGeneric == nil || p.NewGeneric(uint16(kind)) == nil {
			continue
		}

		count++

		for _, order := range orders {
			for range 50 {
				e0 := p.NewGeneric(uint16(kind))
				fill(rng, reflect.ValueOf(e0).Elem())
				fix(rng, e0)

				w := NewWriter(order)
				e0.Encode(w, 0x4321)

				if len(w.B) < 32 || len(w.B)%4 != 0 || w.B[0] != EvGeneric || order.Uint16(w.B[2:]) != 0x4321 ||
					int(order.Uint32(w.B[4:]))*4 != len(w.B)-32 || order.Uint16(w.B[8:]) != uint16(kind) {
					t.Fatalf("%s generic event %d: bad header % x, %d bytes", p.name, kind, w.B[:10], len(w.B))
				}

				e1 := p.NewGeneric(uint16(kind))
				r := NewReader(order, w.B)
				e1.Decode(r)

				if r.Bad() || !r.Done() {
					t.Fatalf("%s generic event %d: the decoder did not consume the event: %+v", p.name, kind, e0)
				}

				w1 := NewWriter(order)
				e1.Encode(w1, 0x4321)

				if !bytes.Equal(w.B, w1.B) {
					t.Fatalf("%s generic event %d: encoding differs after a round trip\n% x\n% x", p.name, kind, w.B, w1.B)
				}
			}
		}
	}

	if count != p.generics {
		t.Fatalf("%s: %d generic events, want %d", p.name, count, p.generics)
	}
}

func (p protocol) testRequests(t *testing.T) {
	NewRequest, RequestName := p.NewRequest, p.RequestName
	rng := rand.New(rand.NewPCG(1, 2))
	count := 0

	for opcode := range 256 {
		if NewRequest(uint8(opcode)) == nil {
			continue
		}

		count++

		for _, order := range orders {
			for range 50 {
				q0 := NewRequest(uint8(opcode))
				fill(rng, reflect.ValueOf(q0).Elem())
				fix(rng, q0)

				w := NewWriter(order)
				q0.Encode(w)

				if p.extension && w.B[1] != uint8(opcode) {
					t.Fatalf("%s: minor opcode %d", RequestName(uint8(opcode)), w.B[1])
				}

				if len(w.B)%4 != 0 || w.B[0] != q0.Opcode() || int(order.Uint16(w.B[2:]))*4 != len(w.B) {
					t.Fatalf("%s: bad header % x", RequestName(uint8(opcode)), w.B[:4])
				}

				q1 := NewRequest(uint8(opcode))
				r := NewReader(order, w.B[4:])
				q1.Decode(r, w.B[1])

				if !r.Done() {
					t.Fatalf("%s: the decoder did not consume the request: %+v", RequestName(uint8(opcode)), q0)
				}

				w1 := NewWriter(order)
				q1.Encode(w1)

				if !bytes.Equal(w.B, w1.B) {
					t.Fatalf("%s: encoding differs after a round trip\n% x\n% x", RequestName(uint8(opcode)), w.B, w1.B)
				}

				q2 := NewRequest(uint8(opcode))
				q2.Decode(NewReader(order, w1.B[4:]), w1.B[1])

				if !reflect.DeepEqual(q1, q2) {
					t.Fatalf("%s: decoding differs after a round trip\n%+v\n%+v", RequestName(uint8(opcode)), q1, q2)
				}
			}
		}
	}

	if count != p.requests {
		t.Fatalf("%s: %d requests, want %d", p.name, count, p.requests)
	}
}

func (p protocol) testReplies(t *testing.T) {
	NewReply, RequestName := p.NewReply, p.RequestName
	rng := rand.New(rand.NewPCG(3, 4))
	count := 0

	for opcode := range 256 {
		if NewReply(uint8(opcode)) == nil {
			continue
		}

		count++

		for _, order := range orders {
			for range 50 {
				p0 := NewReply(uint8(opcode))
				fill(rng, reflect.ValueOf(p0).Elem())
				fix(rng, p0)

				w := NewWriter(order)
				p0.Encode(w, 0x1234)

				if len(w.B) < 32 || len(w.B)%4 != 0 || w.B[0] != 1 || order.Uint16(w.B[2:]) != 0x1234 || int(order.Uint32(w.B[4:]))*4 != len(w.B)-32 {
					t.Fatalf("%s: bad reply header % x", RequestName(uint8(opcode)), w.B[:8])
				}

				p1 := NewReply(uint8(opcode))
				r := NewReader(order, w.B)
				p1.Decode(r)

				if r.Bad() {
					t.Fatalf("%s: the decoder ran past the reply: %+v", RequestName(uint8(opcode)), p0)
				}

				w1 := NewWriter(order)
				p1.Encode(w1, 0x1234)

				if !bytes.Equal(w.B, w1.B) {
					t.Fatalf("%s: reply encoding differs after a round trip\n% x\n% x", RequestName(uint8(opcode)), w.B, w1.B)
				}

				p2 := NewReply(uint8(opcode))
				p2.Decode(NewReader(order, w1.B))

				if !reflect.DeepEqual(p1, p2) {
					t.Fatalf("%s: reply decoding differs after a round trip\n%+v\n%+v", RequestName(uint8(opcode)), p1, p2)
				}
			}
		}
	}

	if count != p.replies {
		t.Fatalf("%s: %d replies, want %d", p.name, count, p.replies)
	}
}

func (p protocol) testEvents(t *testing.T) {
	NewEvent := p.NewEvent
	rng := rand.New(rand.NewPCG(5, 6))
	count := 0

	for code := range 128 {
		if NewEvent(uint8(code)) == nil {
			continue
		}

		count++

		for _, order := range orders {
			for range 50 {
				e0 := NewEvent(uint8(code))
				fill(rng, reflect.ValueOf(e0).Elem())
				fix(rng, e0)

				w := NewWriter(order)
				e0.Encode(w, 0x4321)

				if len(w.B) != 32 || w.B[0] != uint8(code) || e0.Code() != uint8(code) {
					t.Fatalf("event %d: %d bytes, code %d", code, len(w.B), w.B[0])
				}

				if code != EvKeymapNotify && order.Uint16(w.B[2:]) != 0x4321 {
					t.Fatalf("event %d: sequence number % x", code, w.B[2:4])
				}

				e1 := NewEvent(uint8(code))
				r := NewReader(order, w.B)
				e1.Decode(r)

				if r.Bad() || !reflect.DeepEqual(e0, e1) {
					t.Fatalf("event %d: round trip\n%+v\n%+v", code, e0, e1)
				}
			}
		}
	}

	if count != p.events {
		t.Fatalf("%s: %d events, want %d", p.name, count, p.events)
	}
}

func TestGolden(t *testing.T) {
	w := NewWriter(binary.LittleEndian)
	(&InternAtomRequest{OnlyIfExists: true, Name: "WM_NAME"}).Encode(w)

	want := []byte{16, 1, 4, 0, 7, 0, 0, 0, 'W', 'M', '_', 'N', 'A', 'M', 'E', 0}
	if !bytes.Equal(w.B, want) {
		t.Fatalf("InternAtom\n% x\n% x", w.B, want)
	}

	w = NewWriter(binary.BigEndian)
	(&CreateWindowRequest{Depth: 24, Wid: 0x200001, Parent: 0x12, X: -1, Y: 2, Width: 300, Height: 200, BorderWidth: 1, Class: WindowClassInputOutput, Visual: 0x21,
		ValueMask: CWBackPixel | CWEventMask, BackgroundPixel: 0xffffff, EventMask: EventMaskExposure}).Encode(w)

	want = []byte{1, 24, 0, 10, 0, 0x20, 0, 1, 0, 0, 0, 0x12, 0xff, 0xff, 0, 2, 1, 0x2c, 0, 200, 0, 1, 0, 1, 0, 0, 0, 0x21,
		0, 0, 0x08, 0x02, 0, 0xff, 0xff, 0xff, 0, 0, 0x80, 0}
	if !bytes.Equal(w.B, want) {
		t.Fatalf("CreateWindow\n% x\n% x", w.B, want)
	}

	w = NewWriter(binary.LittleEndian)
	(&GetGeometryReply{Depth: 24, Root: 0x12, X: 1, Y: 2, Width: 3, Height: 4, BorderWidth: 5}).Encode(w, 7)

	want = make([]byte, 32)
	copy(want, []byte{1, 24, 7, 0, 0, 0, 0, 0, 0x12, 0, 0, 0, 1, 0, 2, 0, 3, 0, 4, 0, 5, 0})
	if !bytes.Equal(w.B, want) {
		t.Fatalf("GetGeometry reply\n% x\n% x", w.B, want)
	}

	w = NewWriter(binary.LittleEndian)
	(&Error{Code: BadWindow, Bad: 0x99}).Encode(w, 3, OpMapWindow, 0)

	want = make([]byte, 32)
	copy(want, []byte{0, 3, 3, 0, 0x99, 0, 0, 0, 0, 0, 8})
	if !bytes.Equal(w.B, want) {
		t.Fatalf("error\n% x\n% x", w.B, want)
	}
}

func TestBigRequest(t *testing.T) {
	q := &PutImageRequest{Format: ImageFormatZPixmap, Drawable: 1, Gc: 2, Width: 512, Height: 512, Depth: 24, Data: make([]byte, 512*512*4)}

	w := NewWriter(binary.LittleEndian)
	q.Encode(w)

	if w.B[2] != 0 || w.B[3] != 0 || int(binary.LittleEndian.Uint32(w.B[4:]))*4 != len(w.B) {
		t.Fatalf("big request header % x, %d bytes", w.B[:8], len(w.B))
	}

	var q1 PutImageRequest

	r := NewReader(binary.LittleEndian, w.B[8:])
	q1.Decode(r, w.B[1])

	if !r.Done() || !reflect.DeepEqual(q, &q1) {
		t.Fatal("big request round trip")
	}
}

func TestTruncated(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 8))

	for _, p := range protocols {
		for opcode := range 256 {
			if p.NewRequest(uint8(opcode)) == nil {
				continue
			}

			for range 200 {
				body := make([]byte, rng.IntN(16)*4)
				for i := range body {
					body[i] = byte(rng.Uint32())
				}

				p.NewRequest(uint8(opcode)).Decode(NewReader(binary.LittleEndian, body), byte(rng.Uint32()))
			}
		}
	}
}
