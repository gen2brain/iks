package iks

import (
	"bytes"
	"encoding/binary"
	"image"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gen2brain/iks/internal/proto"
)

type testClient struct {
	t      testing.TB
	conn   net.Conn
	order  proto.Order
	seq    uint16
	setup  proto.Setup
	next   uint32
	events [][]byte
}

func dial(t testing.TB, s *Server, order proto.Order, cookie []byte) *testClient {
	t.Helper()

	c, err := connect(t, s, order, cookie)
	if err != nil {
		t.Fatal(err)
	}

	return c
}

func connect(t testing.TB, s *Server, order proto.Order, cookie []byte) (*testClient, error) {
	t.Helper()

	local, remote := net.Pipe()
	go s.Serve(remote)
	t.Cleanup(func() { local.Close() })

	local.SetDeadline(time.Now().Add(10 * time.Second))

	c := &testClient{t: t, conn: local, order: order}

	q := &proto.SetupRequest{ByteOrder: 'l', ProtocolMajorVersion: 11}
	if order == proto.Order(binary.BigEndian) {
		q.ByteOrder = 'B'
	}

	if cookie != nil {
		q.AuthorizationProtocolName, q.AuthorizationProtocolData = cookieName, string(cookie)
	}

	w := proto.NewWriter(order)
	w.Begin()
	q.Write(w)
	w.Align(4)

	if _, err := local.Write(w.B); err != nil {
		return nil, err
	}

	head := make([]byte, 8)
	if _, err := io.ReadFull(local, head); err != nil {
		return nil, err
	}

	rest := make([]byte, int(order.Uint16(head[6:]))*4)
	if _, err := io.ReadFull(local, rest); err != nil {
		return nil, err
	}

	if head[0] != 1 {
		return nil, io.ErrUnexpectedEOF
	}

	r := proto.NewReader(order, append(head, rest...))
	c.setup.Read(r)

	if r.Bad() || r.Rest() != 0 {
		t.Fatalf("setup: bad=%v rest=%d", r.Bad(), r.Rest())
	}

	return c, nil
}

func (c *testClient) id() uint32 {
	c.next++
	return c.setup.ResourceIdBase | c.next
}

func (c *testClient) send(q proto.Request) {
	c.t.Helper()

	w := proto.NewWriter(c.order)
	q.Encode(w)
	c.seq++

	if _, err := c.conn.Write(w.B); err != nil {
		c.t.Fatal(err)
	}
}

func (c *testClient) read() []byte {
	c.t.Helper()

	p := make([]byte, 32)
	if _, err := io.ReadFull(c.conn, p); err != nil {
		c.t.Fatal(err)
	}

	if p[0] == 1 || p[0]&0x7f == proto.EvGeneric {
		more := make([]byte, int(c.order.Uint32(p[4:]))*4)
		if _, err := io.ReadFull(c.conn, more); err != nil {
			c.t.Fatal(err)
		}

		p = append(p, more...)
	}

	return p
}

func (c *testClient) answer() []byte {
	c.t.Helper()

	for {
		p := c.read()
		if p[0] > 1 {
			c.events = append(c.events, p)
			continue
		}

		if got := c.order.Uint16(p[2:]); got != c.seq {
			c.t.Fatalf("answer for request %d, want %d: % x", got, c.seq, p)
		}

		return p
	}
}

func (c *testClient) reply(q proto.Request, reply proto.Reply) {
	c.t.Helper()
	c.send(q)

	p := c.answer()
	if p[0] == 0 {
		c.t.Fatalf("%s: error %d, value 0x%x", proto.RequestName(q.Opcode()), p[1], c.order.Uint32(p[4:]))
	}

	r := proto.NewReader(c.order, p)
	reply.Decode(r)

	if r.Bad() {
		c.t.Fatalf("%s: short reply", proto.RequestName(q.Opcode()))
	}
}

func (c *testClient) sync() {
	c.t.Helper()
	c.reply(&proto.GetInputFocusRequest{}, &proto.GetInputFocusReply{})
}

func (c *testClient) ok(q proto.Request) {
	c.t.Helper()
	c.send(q)

	seq := c.seq
	c.send(&proto.GetInputFocusRequest{})

	for {
		p := c.read()

		switch {
		case p[0] > 1:
			c.events = append(c.events, p)
		case p[0] == 0:
			c.t.Fatalf("%s: error %d, value 0x%x", proto.RequestName(q.Opcode()), p[1], c.order.Uint32(p[4:]))
		case c.order.Uint16(p[2:]) == seq+1:
			return
		}
	}
}

func (c *testClient) fail(q proto.Request, code uint8) {
	c.t.Helper()
	c.send(q)

	seq := c.seq
	c.send(&proto.GetInputFocusRequest{})

	failed := false

	for {
		p := c.read()

		switch {
		case p[0] > 1:
			c.events = append(c.events, p)
		case p[0] == 0:
			if p[1] != code || c.order.Uint16(p[2:]) != seq || p[10] != q.Opcode() {
				c.t.Fatalf("%s: error %d for request %d (opcode %d), want error %d", proto.RequestName(q.Opcode()), p[1], c.order.Uint16(p[2:]), p[10], code)
			}

			failed = true
		default:
			if !failed {
				c.t.Fatalf("%s: no error, want %d", proto.RequestName(q.Opcode()), code)
			}

			return
		}
	}
}

func (c *testClient) event(want proto.Event) {
	c.t.Helper()

	if len(c.events) == 0 {
		c.sync()
	}

	if len(c.events) == 0 {
		c.t.Fatalf("no event, want %T", want)
	}

	p := c.events[0]
	c.events = c.events[1:]

	got := newEvent(p)
	if got == nil {
		c.t.Fatalf("unknown event %d", p[0])
	}

	got.Decode(proto.NewReader(c.order, p))

	if !reflect.DeepEqual(got, want) {
		c.t.Fatalf("event\n got %T %+v\nwant %T %+v", got, got, want, want)
	}
}

func newEvent(p []byte) proto.Event {
	code := p[0] & 0x7f
	if code == proto.XkbFirstEvent {
		return proto.NewXkbSubEvent(p[1])
	}

	for _, f := range []func(uint8) proto.Event{proto.NewEvent, proto.NewShapeEvent, proto.NewXFixesEvent, proto.NewRandREvent, proto.NewSyncEvent, proto.NewDamageEvent, proto.NewScreenSaverEvent} {
		if ev := f(code); ev != nil {
			return ev
		}
	}

	return nil
}

func (c *testClient) quiet() {
	c.t.Helper()
	c.sync()

	if len(c.events) != 0 {
		c.t.Fatalf("%d unexpected events, first code %d", len(c.events), c.events[0][0])
	}
}

func (c *testClient) atom(name string) proto.Atom {
	c.t.Helper()

	var reply proto.InternAtomReply
	c.reply(&proto.InternAtomRequest{Name: name}, &reply)

	return reply.Atom
}

func (c *testClient) window(parent proto.Window, x, y int16, width, height uint16, events uint32) proto.Window {
	c.t.Helper()

	id := proto.Window(c.id())
	c.ok(&proto.CreateWindowRequest{Wid: id, Parent: parent, X: x, Y: y, Width: width, Height: height, ValueMask: proto.CWEventMask, EventMask: events})

	return id
}

func (c *testClient) selectInput(w proto.Window, events uint32) {
	c.t.Helper()
	c.ok(&proto.ChangeWindowAttributesRequest{Window: w, ValueMask: proto.CWEventMask, EventMask: events})
}

func TestSetup(t *testing.T) {
	s := New(Config{Width: 800, Height: 600})

	for _, order := range []proto.Order{binary.LittleEndian, binary.BigEndian} {
		c := dial(t, s, order, nil)

		setup := c.setup
		if setup.ProtocolMajorVersion != 11 || setup.Vendor != "iks" || len(setup.Roots) != 1 || setup.ResourceIdBase == 0 {
			t.Fatalf("setup %+v", setup)
		}

		screen := setup.Roots[0]
		if screen.WidthInPixels != 800 || screen.HeightInPixels != 600 || screen.RootDepth != 24 || screen.WidthInMillimeters != 212 {
			t.Fatalf("screen %+v", screen)
		}

		visual := screen.AllowedDepths[0].Visuals[0]
		if visual.VisualId != screen.RootVisual || visual.Class != proto.VisualClassTrueColor || visual.RedMask != 0xff0000 {
			t.Fatalf("visual %+v", visual)
		}

		var geometry proto.GetGeometryReply
		c.reply(&proto.GetGeometryRequest{Drawable: proto.Drawable(screen.Root)}, &geometry)

		if geometry.Width != 800 || geometry.Height != 600 || geometry.Depth != 24 || geometry.Root != screen.Root {
			t.Fatalf("root geometry %+v", geometry)
		}
	}
}

func TestCookie(t *testing.T) {
	cookie := []byte("0123456789abcdef")
	s := New(Config{Cookie: cookie})

	dial(t, s, binary.LittleEndian, cookie).sync()

	if _, err := connect(t, s, binary.LittleEndian, []byte("0123456789abcdeX")); err == nil {
		t.Fatal("a wrong cookie was accepted")
	}

	if _, err := connect(t, s, binary.BigEndian, nil); err == nil {
		t.Fatal("a connection without a cookie was accepted")
	}
}

func TestAtoms(t *testing.T) {
	c := dial(t, New(Config{}), binary.LittleEndian, nil)

	var name proto.GetAtomNameReply

	c.reply(&proto.GetAtomNameRequest{Atom: proto.AtomWMNAME}, &name)
	if name.Name != "WM_NAME" {
		t.Fatalf("atom %d is %q", proto.AtomWMNAME, name.Name)
	}

	c.reply(&proto.GetAtomNameRequest{Atom: 68}, &name)
	if name.Name != "WM_TRANSIENT_FOR" {
		t.Fatalf("atom 68 is %q", name.Name)
	}

	if got := c.atom("STRING"); got != proto.AtomSTRING {
		t.Fatalf("STRING is %d", got)
	}

	a := c.atom("_NET_WM_NAME")
	if a != 70 || c.atom("_NET_WM_NAME") != a || c.atom("UTF8_STRING") != 71 {
		t.Fatalf("new atoms start at %d", a)
	}

	var reply proto.InternAtomReply

	c.reply(&proto.InternAtomRequest{Name: "NO_SUCH_ATOM", OnlyIfExists: true}, &reply)
	if reply.Atom != 0 {
		t.Fatalf("OnlyIfExists created atom %d", reply.Atom)
	}

	c.fail(&proto.GetAtomNameRequest{Atom: 72}, proto.BadAtom)
	c.fail(&proto.GetAtomNameRequest{Atom: 0}, proto.BadAtom)
}

func TestProperties(t *testing.T) {
	s := New(Config{})
	le := dial(t, s, binary.LittleEndian, nil)
	be := dial(t, s, binary.BigEndian, nil)

	root := le.setup.Roots[0].Root
	w := le.window(root, 0, 0, 10, 10, proto.EventMaskPropertyChange)
	prop := le.atom("PROP")

	get := func(c *testClient, q *proto.GetPropertyRequest) proto.GetPropertyReply {
		t.Helper()

		var reply proto.GetPropertyReply
		q.Window, q.Property = w, prop
		c.reply(q, &reply)

		return reply
	}

	if got := get(le, &proto.GetPropertyRequest{LongLength: 100}); got.Format != 0 || got.Type != 0 || len(got.Value) != 0 {
		t.Fatalf("missing property %+v", got)
	}

	le.ok(&proto.ChangePropertyRequest{Window: w, Property: prop, Type: proto.AtomCARDINAL, Format: 32, DataLen: 2, Data: []byte{1, 2, 3, 4, 5, 6, 7, 8}})
	le.events = le.events[:0]

	if got := get(be, &proto.GetPropertyRequest{LongLength: 100}); got.Format != 32 || got.Type != proto.AtomCARDINAL || got.ValueLen != 2 ||
		!bytes.Equal(got.Value, []byte{4, 3, 2, 1, 8, 7, 6, 5}) {
		t.Fatalf("32-bit property read by the other byte order %+v", got)
	}

	be.ok(&proto.ChangePropertyRequest{Mode: proto.PropModeAppend, Window: w, Property: prop, Type: proto.AtomCARDINAL, Format: 32, DataLen: 1, Data: []byte{0, 0, 0, 9}})
	le.ok(&proto.ChangePropertyRequest{Mode: proto.PropModePrepend, Window: w, Property: prop, Type: proto.AtomCARDINAL, Format: 32, DataLen: 1, Data: []byte{7, 0, 0, 0}})

	if got := get(le, &proto.GetPropertyRequest{LongLength: 100}); !bytes.Equal(got.Value, []byte{7, 0, 0, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 0, 0, 0}) || got.ValueLen != 4 {
		t.Fatalf("after append and prepend %+v", got)
	}

	if got := get(le, &proto.GetPropertyRequest{LongOffset: 1, LongLength: 2}); !bytes.Equal(got.Value, []byte{1, 2, 3, 4, 5, 6, 7, 8}) || got.BytesAfter != 4 {
		t.Fatalf("partial read %+v", got)
	}

	if got := get(le, &proto.GetPropertyRequest{Type: proto.AtomSTRING, LongLength: 100}); got.Type != proto.AtomCARDINAL || got.Format != 32 || got.BytesAfter != 16 || len(got.Value) != 0 {
		t.Fatalf("read with the wrong type %+v", got)
	}

	le.fail(&proto.GetPropertyRequest{Window: w, Property: prop, LongOffset: 5}, proto.BadValue)
	le.fail(&proto.ChangePropertyRequest{Mode: proto.PropModeAppend, Window: w, Property: prop, Type: proto.AtomSTRING, Format: 8}, proto.BadMatch)
	le.fail(&proto.ChangePropertyRequest{Window: w, Property: prop, Type: proto.AtomSTRING, Format: 7}, proto.BadValue)
	le.fail(&proto.ChangePropertyRequest{Window: w, Property: 999, Type: proto.AtomSTRING, Format: 8}, proto.BadAtom)
	le.fail(&proto.ChangePropertyRequest{Window: 12345, Property: prop, Type: proto.AtomSTRING, Format: 8}, proto.BadWindow)

	le.events = le.events[:0]

	if got := get(le, &proto.GetPropertyRequest{Delete: true, LongLength: 1}); got.BytesAfter != 12 {
		t.Fatalf("partial read with delete %+v", got)
	}

	le.quiet()

	get(le, &proto.GetPropertyRequest{Delete: true, LongLength: 100})

	le.sync()

	if len(le.events) != 1 || le.events[0][0] != proto.EvPropertyNotify || le.events[0][16] != proto.PropertyDelete {
		t.Fatalf("events after a deleting read: %v", le.events)
	}

	le.events = nil

	var list proto.ListPropertiesReply

	le.reply(&proto.ListPropertiesRequest{Window: w}, &list)
	if len(list.Atoms) != 0 {
		t.Fatalf("properties left: %v", list.Atoms)
	}

	a, b, d := le.atom("A"), le.atom("B"), le.atom("D")
	for i, name := range []proto.Atom{a, b, d} {
		le.ok(&proto.ChangePropertyRequest{Window: w, Property: name, Type: proto.AtomSTRING, Format: 8, DataLen: 4, Data: []byte{byte('0' + i), 0, 0, 0}})
	}

	le.ok(&proto.RotatePropertiesRequest{Window: w, Delta: 1, Atoms: []proto.Atom{a, b, d}})

	for i, name := range []proto.Atom{b, d, a} {
		var reply proto.GetPropertyReply

		le.reply(&proto.GetPropertyRequest{Window: w, Property: name, LongLength: 1}, &reply)
		if reply.Value[0] != byte('0'+i) {
			t.Fatalf("after rotation property %d holds %q", name, reply.Value)
		}
	}

	le.fail(&proto.RotatePropertiesRequest{Window: w, Delta: 1, Atoms: []proto.Atom{a, a}}, proto.BadMatch)
	le.fail(&proto.RotatePropertiesRequest{Window: w, Delta: 1, Atoms: []proto.Atom{a, prop}}, proto.BadMatch)
}

func TestWindows(t *testing.T) {
	s := New(Config{})
	c := dial(t, s, binary.LittleEndian, nil)
	root := c.setup.Roots[0].Root

	c.selectInput(root, proto.EventMaskSubstructureNotify)

	w := c.window(root, 10, 20, 100, 50, proto.EventMaskStructureNotify|proto.EventMaskSubstructureNotify)
	c.event(&proto.CreateNotifyEvent{Parent: root, Window: w, X: 10, Y: 20, Width: 100, Height: 50})

	child := c.window(w, 1, 2, 30, 30, 0)
	c.event(&proto.CreateNotifyEvent{Parent: w, Window: child, X: 1, Y: 2, Width: 30, Height: 30})

	c.fail(&proto.CreateWindowRequest{Wid: w, Parent: root, Width: 1, Height: 1}, proto.BadIDChoice)
	c.fail(&proto.CreateWindowRequest{Wid: 5, Parent: root, Width: 1, Height: 1}, proto.BadIDChoice)
	c.fail(&proto.CreateWindowRequest{Wid: proto.Window(c.id()), Parent: root, Width: 0, Height: 1}, proto.BadValue)
	c.fail(&proto.CreateWindowRequest{Wid: proto.Window(c.id()), Parent: 77, Width: 1, Height: 1}, proto.BadWindow)
	c.fail(&proto.CreateWindowRequest{Wid: proto.Window(c.id()), Parent: root, Width: 1, Height: 1, Depth: 8}, proto.BadMatch)
	c.fail(&proto.CreateWindowRequest{Wid: proto.Window(c.id()), Parent: root, Width: 1, Height: 1, Class: proto.WindowClassInputOnly, ValueMask: proto.CWBackPixel}, proto.BadMatch)

	var attrs proto.GetWindowAttributesReply

	c.ok(&proto.MapWindowRequest{Window: child})
	c.event(&proto.MapNotifyEvent{Event: w, Window: child})

	c.reply(&proto.GetWindowAttributesRequest{Window: child}, &attrs)
	if attrs.MapState != proto.MapStateUnviewable || attrs.Class != proto.WindowClassInputOutput || attrs.WinGravity != proto.GravityNorthWest {
		t.Fatalf("child attributes %+v", attrs)
	}

	c.ok(&proto.MapWindowRequest{Window: w})
	c.event(&proto.MapNotifyEvent{Event: w, Window: w})
	c.event(&proto.MapNotifyEvent{Event: root, Window: w})

	c.reply(&proto.GetWindowAttributesRequest{Window: child}, &attrs)
	if attrs.MapState != proto.MapStateViewable {
		t.Fatalf("child map state %d", attrs.MapState)
	}

	c.reply(&proto.GetWindowAttributesRequest{Window: w}, &attrs)
	if attrs.YourEventMask != proto.EventMaskStructureNotify|proto.EventMaskSubstructureNotify || attrs.AllEventMasks != attrs.YourEventMask {
		t.Fatalf("event masks %+v", attrs)
	}

	c.ok(&proto.ConfigureWindowRequest{Window: w, ValueMask: proto.ConfigWindowX | proto.ConfigWindowWidth | proto.ConfigWindowBorderWidth, X: 40, Width: 200, BorderWidth: 3})
	c.event(&proto.ConfigureNotifyEvent{Event: w, Window: w, X: 40, Y: 20, Width: 200, Height: 50, BorderWidth: 3})
	c.event(&proto.ConfigureNotifyEvent{Event: root, Window: w, X: 40, Y: 20, Width: 200, Height: 50, BorderWidth: 3})

	var translated proto.TranslateCoordinatesReply

	c.reply(&proto.TranslateCoordinatesRequest{SrcWindow: child, DstWindow: root, SrcX: 5, SrcY: 5}, &translated)
	if translated.DstX != 40+3+1+5 || translated.DstY != 20+3+2+5 || translated.Child != w {
		t.Fatalf("translated %+v", translated)
	}

	other := c.window(root, 0, 0, 500, 500, 0)
	c.event(&proto.CreateNotifyEvent{Parent: root, Window: other, Width: 500, Height: 500})
	c.ok(&proto.MapWindowRequest{Window: other})
	c.event(&proto.MapNotifyEvent{Event: root, Window: other})

	var tree proto.QueryTreeReply

	c.reply(&proto.QueryTreeRequest{Window: root}, &tree)
	if !reflect.DeepEqual(tree.Children, []proto.Window{w, other}) || tree.Parent != 0 || tree.Root != root {
		t.Fatalf("tree %+v", tree)
	}

	c.ok(&proto.ConfigureWindowRequest{Window: w, ValueMask: proto.ConfigWindowStackMode, StackMode: proto.StackModeTopIf})
	c.event(&proto.ConfigureNotifyEvent{Event: w, Window: w, AboveSibling: other, X: 40, Y: 20, Width: 200, Height: 50, BorderWidth: 3})
	c.event(&proto.ConfigureNotifyEvent{Event: root, Window: w, AboveSibling: other, X: 40, Y: 20, Width: 200, Height: 50, BorderWidth: 3})

	c.ok(&proto.ConfigureWindowRequest{Window: w, ValueMask: proto.ConfigWindowStackMode, StackMode: proto.StackModeAbove})
	c.quiet()

	c.ok(&proto.ConfigureWindowRequest{Window: w, ValueMask: proto.ConfigWindowStackMode | proto.ConfigWindowSibling, Sibling: other, StackMode: proto.StackModeBelow})
	c.event(&proto.ConfigureNotifyEvent{Event: w, Window: w, X: 40, Y: 20, Width: 200, Height: 50, BorderWidth: 3})
	c.event(&proto.ConfigureNotifyEvent{Event: root, Window: w, X: 40, Y: 20, Width: 200, Height: 50, BorderWidth: 3})

	c.fail(&proto.ConfigureWindowRequest{Window: w, ValueMask: proto.ConfigWindowSibling, Sibling: other}, proto.BadMatch)
	c.fail(&proto.ConfigureWindowRequest{Window: w, ValueMask: proto.ConfigWindowStackMode | proto.ConfigWindowSibling, Sibling: child}, proto.BadMatch)
	c.fail(&proto.ConfigureWindowRequest{Window: w, ValueMask: proto.ConfigWindowWidth}, proto.BadValue)

	c.ok(&proto.CirculateWindowRequest{Direction: proto.CirculateRaiseLowest, Window: root})
	c.event(&proto.CirculateNotifyEvent{Event: w, Window: w, Place: proto.PlaceOnTop})
	c.event(&proto.CirculateNotifyEvent{Event: root, Window: w, Place: proto.PlaceOnTop})

	c.ok(&proto.ReparentWindowRequest{Window: child, Parent: root, X: 7, Y: 8})
	c.event(&proto.UnmapNotifyEvent{Event: w, Window: child})
	c.event(&proto.ReparentNotifyEvent{Event: w, Window: child, Parent: root, X: 7, Y: 8})
	c.event(&proto.ReparentNotifyEvent{Event: root, Window: child, Parent: root, X: 7, Y: 8})
	c.event(&proto.MapNotifyEvent{Event: root, Window: child})

	c.fail(&proto.ReparentWindowRequest{Window: w, Parent: w}, proto.BadMatch)
	c.ok(&proto.ReparentWindowRequest{Window: child, Parent: w})
	c.events = nil
	c.fail(&proto.ReparentWindowRequest{Window: w, Parent: child}, proto.BadMatch)

	c.ok(&proto.DestroyWindowRequest{Window: w})
	c.event(&proto.UnmapNotifyEvent{Event: w, Window: w})
	c.event(&proto.UnmapNotifyEvent{Event: root, Window: w})
	c.event(&proto.DestroyNotifyEvent{Event: w, Window: child})
	c.event(&proto.DestroyNotifyEvent{Event: w, Window: w})
	c.event(&proto.DestroyNotifyEvent{Event: root, Window: w})

	c.fail(&proto.MapWindowRequest{Window: w}, proto.BadWindow)
	c.fail(&proto.MapWindowRequest{Window: child}, proto.BadWindow)

	c.ok(&proto.DestroyWindowRequest{Window: root})
	c.ok(&proto.UnmapWindowRequest{Window: root})
	c.quiet()
}

func TestGravity(t *testing.T) {
	c := dial(t, New(Config{}), binary.LittleEndian, nil)
	root := c.setup.Roots[0].Root

	w := c.window(root, 0, 0, 100, 100, 0)

	child := proto.Window(c.id())
	c.ok(&proto.CreateWindowRequest{Wid: child, Parent: w, X: 10, Y: 10, Width: 5, Height: 5,
		ValueMask: proto.CWWinGravity | proto.CWEventMask, WinGravity: proto.GravitySouthEast, EventMask: proto.EventMaskStructureNotify})

	static := proto.Window(c.id())
	c.ok(&proto.CreateWindowRequest{Wid: static, Parent: w, X: 10, Y: 10, Width: 5, Height: 5,
		ValueMask: proto.CWWinGravity | proto.CWEventMask, WinGravity: proto.GravityStatic, EventMask: proto.EventMaskStructureNotify})

	c.ok(&proto.ConfigureWindowRequest{Window: w, ValueMask: proto.ConfigWindowX | proto.ConfigWindowWidth | proto.ConfigWindowHeight, X: 4, Width: 120, Height: 90})
	c.event(&proto.GravityNotifyEvent{Event: child, Window: child, X: 30, Y: 0})
	c.event(&proto.GravityNotifyEvent{Event: static, Window: static, X: 6, Y: 10})
}

func TestRedirect(t *testing.T) {
	s := New(Config{})
	wm := dial(t, s, binary.LittleEndian, nil)
	app := dial(t, s, binary.BigEndian, nil)
	root := wm.setup.Roots[0].Root

	wm.selectInput(root, proto.EventMaskSubstructureRedirect|proto.EventMaskSubstructureNotify)
	app.fail(&proto.ChangeWindowAttributesRequest{Window: root, ValueMask: proto.CWEventMask, EventMask: proto.EventMaskSubstructureRedirect}, proto.BadAccess)

	w := app.window(root, 5, 5, 50, 50, proto.EventMaskStructureNotify)
	wm.event(&proto.CreateNotifyEvent{Parent: root, Window: w, X: 5, Y: 5, Width: 50, Height: 50})

	app.ok(&proto.MapWindowRequest{Window: w})
	app.quiet()
	wm.event(&proto.MapRequestEvent{Parent: root, Window: w})

	app.ok(&proto.ConfigureWindowRequest{Window: w, ValueMask: proto.ConfigWindowWidth | proto.ConfigWindowStackMode, Width: 80, StackMode: proto.StackModeBelow})
	app.quiet()
	wm.event(&proto.ConfigureRequestEvent{StackMode: proto.StackModeBelow, Parent: root, Window: w, X: 5, Y: 5, Width: 80, Height: 50,
		ValueMask: proto.ConfigWindowWidth | proto.ConfigWindowStackMode})

	frame := wm.window(root, 0, 0, 100, 100, 0)
	wm.event(&proto.CreateNotifyEvent{Parent: root, Window: frame, Width: 100, Height: 100})
	wm.ok(&proto.ChangeSaveSetRequest{Mode: proto.SetModeInsert, Window: w})
	wm.fail(&proto.ChangeSaveSetRequest{Mode: proto.SetModeInsert, Window: frame}, proto.BadMatch)
	wm.ok(&proto.ReparentWindowRequest{Window: w, Parent: frame, X: 2, Y: 20})
	wm.ok(&proto.MapWindowRequest{Window: w})
	wm.ok(&proto.MapWindowRequest{Window: frame})
	wm.ok(&proto.ConfigureWindowRequest{Window: frame, ValueMask: proto.ConfigWindowX | proto.ConfigWindowY, X: 30, Y: 40})

	app.event(&proto.ReparentNotifyEvent{Event: w, Window: w, Parent: frame, X: 2, Y: 20})
	app.event(&proto.MapNotifyEvent{Event: w, Window: w})

	wm.conn.Close()

	deadline := time.Now().Add(5 * time.Second)

	for {
		var tree proto.QueryTreeReply

		app.reply(&proto.QueryTreeRequest{Window: w}, &tree)
		if tree.Parent == root {
			break
		}

		if time.Now().After(deadline) {
			t.Fatal("the save set was not restored")
		}

		time.Sleep(time.Millisecond)
	}

	app.event(&proto.UnmapNotifyEvent{Event: w, Window: w})
	app.event(&proto.ReparentNotifyEvent{Event: w, Window: w, Parent: root, X: 32, Y: 60})
	app.event(&proto.MapNotifyEvent{Event: w, Window: w})

	var geometry proto.GetGeometryReply

	app.reply(&proto.GetGeometryRequest{Drawable: proto.Drawable(w)}, &geometry)
	if geometry.X != 32 || geometry.Y != 60 {
		t.Fatalf("restored at %d,%d", geometry.X, geometry.Y)
	}

	app.fail(&proto.GetGeometryRequest{Drawable: proto.Drawable(frame)}, proto.BadDrawable)
}

func TestSelections(t *testing.T) {
	s := New(Config{})
	a := dial(t, s, binary.LittleEndian, nil)
	b := dial(t, s, binary.LittleEndian, nil)
	root := a.setup.Roots[0].Root

	wa := a.window(root, 0, 0, 1, 1, 0)
	wb := b.window(root, 0, 0, 1, 1, 0)
	target, prop := a.atom("UTF8_STRING"), a.atom("DEST")

	var owner proto.GetSelectionOwnerReply

	a.reply(&proto.GetSelectionOwnerRequest{Selection: proto.AtomPRIMARY}, &owner)
	if owner.Owner != 0 {
		t.Fatalf("owner %d before anyone asked", owner.Owner)
	}

	b.ok(&proto.ConvertSelectionRequest{Requestor: wb, Selection: proto.AtomPRIMARY, Target: target, Property: prop, Time: 5})
	b.event(&proto.SelectionNotifyEvent{Time: 5, Requestor: wb, Selection: proto.AtomPRIMARY, Target: target})

	a.ok(&proto.SetSelectionOwnerRequest{Owner: wa, Selection: proto.AtomPRIMARY})
	b.reply(&proto.GetSelectionOwnerRequest{Selection: proto.AtomPRIMARY}, &owner)

	if owner.Owner != wa {
		t.Fatalf("owner %d, want %d", owner.Owner, wa)
	}

	b.ok(&proto.ConvertSelectionRequest{Requestor: wb, Selection: proto.AtomPRIMARY, Target: target, Property: prop, Time: 6})
	a.event(&proto.SelectionRequestEvent{Time: 6, Owner: wa, Requestor: wb, Selection: proto.AtomPRIMARY, Target: target, Property: prop})

	b.ok(&proto.SetSelectionOwnerRequest{Owner: wb, Selection: proto.AtomPRIMARY, Time: 0x7fffffff})
	a.quiet()

	b.ok(&proto.SetSelectionOwnerRequest{Owner: wb, Selection: proto.AtomPRIMARY})
	a.sync()

	if len(a.events) != 1 || a.events[0][0] != proto.EvSelectionClear {
		t.Fatalf("the old owner got %d events", len(a.events))
	}

	a.events = nil

	b.ok(&proto.DestroyWindowRequest{Window: wb})
	a.reply(&proto.GetSelectionOwnerRequest{Selection: proto.AtomPRIMARY}, &owner)

	if owner.Owner != 0 {
		t.Fatalf("owner %d after its window was destroyed", owner.Owner)
	}

	a.fail(&proto.SetSelectionOwnerRequest{Owner: 99, Selection: proto.AtomPRIMARY}, proto.BadWindow)
	a.fail(&proto.SetSelectionOwnerRequest{Owner: wa, Selection: 999}, proto.BadAtom)
}

func TestSendEvent(t *testing.T) {
	s := New(Config{})
	le := dial(t, s, binary.LittleEndian, nil)
	be := dial(t, s, binary.BigEndian, nil)
	root := le.setup.Roots[0].Root

	w := le.window(root, 0, 0, 10, 10, proto.EventMaskStructureNotify)
	kind := be.atom("WM_PROTOCOLS")

	msg := &proto.ClientMessageEvent{Format: 32, Window: w, Type: kind}
	binary.BigEndian.PutUint32(msg.Data[0:], 0x11223344)
	binary.BigEndian.PutUint32(msg.Data[16:], 0xa1b2c3d4)

	raw := proto.NewWriter(binary.BigEndian)
	msg.Encode(raw, 0)

	send := func(mask uint32, dest proto.Window, propagate bool) {
		t.Helper()

		q := &proto.SendEventRequest{Destination: dest, EventMask: mask, Propagate: propagate}
		copy(q.Event[:], raw.B)
		be.ok(q)
	}

	check := func() {
		t.Helper()
		le.sync()

		if len(le.events) != 1 {
			t.Fatalf("%d events", len(le.events))
		}

		p := le.events[0]
		le.events = nil

		if p[0] != proto.EvClientMessage|0x80 || binary.LittleEndian.Uint32(p[12:]) != 0x11223344 || binary.LittleEndian.Uint32(p[28:]) != 0xa1b2c3d4 ||
			binary.LittleEndian.Uint32(p[4:]) != uint32(w) || binary.LittleEndian.Uint16(p[2:]) != le.seq-1 {
			t.Fatalf("client message % x", p)
		}
	}

	send(0, w, false)
	check()

	send(proto.EventMaskStructureNotify, w, false)
	check()

	send(proto.EventMaskPropertyChange, w, true)
	le.quiet()

	child := le.window(w, 0, 0, 5, 5, 0)

	send(proto.EventMaskStructureNotify, child, false)
	le.quiet()

	send(proto.EventMaskStructureNotify, child, true)
	check()

	q := &proto.SendEventRequest{Destination: w}
	q.Event[0] = 1
	be.fail(q, proto.BadValue)

	q.Event[0] = proto.EvClientMessage
	be.fail(q, proto.BadValue)

	q.Event[1] = 32
	q.Destination = 4242
	be.fail(q, proto.BadWindow)
}

func TestGrabServer(t *testing.T) {
	s := New(Config{})
	a := dial(t, s, binary.LittleEndian, nil)
	b := dial(t, s, binary.LittleEndian, nil)

	a.ok(&proto.GrabServerRequest{})
	b.send(&proto.GetInputFocusRequest{})

	b.conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond))

	if _, err := b.conn.Read(make([]byte, 1)); err == nil {
		t.Fatal("a request was answered while another client holds the server")
	}

	b.conn.SetReadDeadline(time.Now().Add(10 * time.Second))

	a.ok(&proto.UngrabServerRequest{})
	b.answer()

	a.ok(&proto.GrabServerRequest{})
	b.send(&proto.GetInputFocusRequest{})
	a.conn.Close()
	b.answer()
}

func TestRequestLength(t *testing.T) {
	s := New(Config{})
	c := dial(t, s, binary.LittleEndian, nil)

	send := func(p []byte) {
		t.Helper()
		c.seq++

		if _, err := c.conn.Write(p); err != nil {
			t.Fatal(err)
		}
	}

	send([]byte{proto.OpMapWindow, 0, 3, 0, 1, 1, 0, 0, 0, 0, 0, 0})

	if p := c.answer(); p[0] != 0 || p[1] != proto.BadLength || p[10] != proto.OpMapWindow {
		t.Fatalf("long MapWindow: % x", p)
	}

	send([]byte{proto.OpMapWindow, 0, 1, 0})

	if p := c.answer(); p[0] != 0 || p[1] != proto.BadLength {
		t.Fatalf("short MapWindow: % x", p)
	}

	send([]byte{200, 0, 1, 0})

	if p := c.answer(); p[0] != 0 || p[1] != proto.BadRequest || p[10] != 200 {
		t.Fatalf("unknown opcode: % x", p)
	}

	send([]byte{proto.OpNoOperation, 0, 3, 0, 9, 9, 9, 9, 9, 9, 9, 9})
	c.sync()

	var ext proto.QueryExtensionReply

	c.reply(&proto.QueryExtensionRequest{Name: "BIG-REQUESTS"}, &ext)
	if !ext.Present || ext.MajorOpcode < 128 {
		t.Fatalf("BIG-REQUESTS %+v", ext)
	}

	c.reply(&proto.QueryExtensionRequest{Name: "NO-SUCH-EXTENSION"}, &ext)
	if ext.Present {
		t.Fatal("an unknown extension is present")
	}

	send([]byte{ext.MajorOpcode | 128, 0, 1, 0})

	if p := c.answer(); p[0] != 1 || binary.LittleEndian.Uint32(p[8:]) != maxBigRequest {
		t.Fatalf("BigReqEnable: % x", p)
	}

	root := c.setup.Roots[0].Root
	prop := c.atom("BIG")
	data := make([]byte, 400000)

	for i := range data {
		data[i] = byte(i)
	}

	c.ok(&proto.ChangePropertyRequest{Window: root, Property: prop, Type: proto.AtomSTRING, Format: 8, DataLen: uint32(len(data)), Data: data})

	var reply proto.GetPropertyReply

	c.reply(&proto.GetPropertyRequest{Window: root, Property: prop, LongLength: 1 << 20}, &reply)
	if !bytes.Equal(reply.Value, data) {
		t.Fatalf("big property: %d bytes back", len(reply.Value))
	}

	other := dial(t, s, binary.LittleEndian, nil)
	other.seq++
	other.conn.Write([]byte{proto.OpNoOperation, 0, 0, 0})

	if p := other.answer(); p[0] != 0 || p[1] != proto.BadLength {
		t.Fatalf("zero length without BIG-REQUESTS: % x", p)
	}

	if _, err := other.conn.Read(make([]byte, 1)); err == nil {
		t.Fatal("the connection survived a request without a length")
	}
}

func TestDisconnect(t *testing.T) {
	s := New(Config{})
	a := dial(t, s, binary.LittleEndian, nil)
	b := dial(t, s, binary.LittleEndian, nil)
	root := a.setup.Roots[0].Root

	a.selectInput(root, proto.EventMaskSubstructureNotify)

	w := b.window(root, 0, 0, 10, 10, 0)
	child := b.window(w, 0, 0, 5, 5, 0)
	a.event(&proto.CreateNotifyEvent{Parent: root, Window: w, Width: 10, Height: 10})
	b.ok(&proto.SetSelectionOwnerRequest{Owner: w, Selection: proto.AtomPRIMARY})
	b.selectInput(root, proto.EventMaskPropertyChange)

	b.conn.Close()

	deadline := time.Now().Add(5 * time.Second)

	for len(a.events) == 0 {
		a.sync()

		if time.Now().After(deadline) {
			t.Fatal("the windows of a closed client were not destroyed")
		}

		time.Sleep(time.Millisecond)
	}

	a.event(&proto.DestroyNotifyEvent{Event: root, Window: w})
	a.fail(&proto.MapWindowRequest{Window: child}, proto.BadWindow)

	var owner proto.GetSelectionOwnerReply

	a.reply(&proto.GetSelectionOwnerRequest{Selection: proto.AtomPRIMARY}, &owner)
	if owner.Owner != 0 {
		t.Fatalf("selection still owned by %d", owner.Owner)
	}

	var attrs proto.GetWindowAttributesReply

	a.reply(&proto.GetWindowAttributesRequest{Window: root}, &attrs)
	if attrs.AllEventMasks != proto.EventMaskSubstructureNotify {
		t.Fatalf("root event masks 0x%x", attrs.AllEventMasks)
	}

	c := dial(t, s, binary.LittleEndian, nil)
	if c.setup.ResourceIdBase != b.setup.ResourceIdBase {
		t.Fatalf("slot not reused: base 0x%x, want 0x%x", c.setup.ResourceIdBase, b.setup.ResourceIdBase)
	}
}

func TestRetain(t *testing.T) {
	s := New(Config{})
	a := dial(t, s, binary.LittleEndian, nil)
	b := dial(t, s, binary.LittleEndian, nil)
	root := a.setup.Roots[0].Root

	w := b.window(root, 0, 0, 10, 10, 0)
	b.ok(&proto.SetCloseDownModeRequest{Mode: proto.CloseDownRetainTemporary})
	b.fail(&proto.SetCloseDownModeRequest{Mode: 3}, proto.BadValue)
	b.ok(&proto.SetSelectionOwnerRequest{Owner: w, Selection: proto.AtomPRIMARY})
	b.conn.Close()

	time.Sleep(50 * time.Millisecond)

	var owner proto.GetSelectionOwnerReply

	a.reply(&proto.GetSelectionOwnerRequest{Selection: proto.AtomPRIMARY}, &owner)
	if owner.Owner != proto.WindowNone {
		t.Fatalf("a disconnected client still owns the selection: %d", owner.Owner)
	}

	var geometry proto.GetGeometryReply

	a.reply(&proto.GetGeometryRequest{Drawable: proto.Drawable(w)}, &geometry)

	c := dial(t, s, binary.LittleEndian, nil)
	if c.setup.ResourceIdBase == b.setup.ResourceIdBase {
		t.Fatal("the slot of a retained client was reused")
	}

	a.ok(&proto.KillClientRequest{Resource: proto.KillAllTemporary})
	a.fail(&proto.GetGeometryRequest{Drawable: proto.Drawable(w)}, proto.BadDrawable)
	a.fail(&proto.KillClientRequest{Resource: uint32(w)}, proto.BadValue)

	a.fail(&proto.KillClientRequest{Resource: c.setup.ResourceIdBase | 0x1234}, proto.BadValue)
	a.ok(&proto.KillClientRequest{Resource: uint32(c.window(root, 0, 0, 1, 1, 0))})

	if _, err := c.conn.Read(make([]byte, 1)); err == nil {
		t.Fatal("a killed client is still connected")
	}
}

func TestFocus(t *testing.T) {
	c := dial(t, New(Config{}), binary.LittleEndian, nil)
	root := c.setup.Roots[0].Root

	var focus proto.GetInputFocusReply

	c.reply(&proto.GetInputFocusRequest{}, &focus)
	if focus.Focus != proto.InputFocusPointerRoot {
		t.Fatalf("initial focus %d", focus.Focus)
	}

	w := c.window(root, 0, 0, 10, 10, 0)
	child := c.window(w, 0, 0, 5, 5, 0)

	c.fail(&proto.SetInputFocusRequest{Focus: child, RevertTo: proto.InputFocusParent}, proto.BadMatch)
	c.ok(&proto.MapWindowRequest{Window: w})
	c.ok(&proto.MapWindowRequest{Window: child})
	c.ok(&proto.SetInputFocusRequest{Focus: child, RevertTo: proto.InputFocusParent})

	c.ok(&proto.UnmapWindowRequest{Window: child})
	c.reply(&proto.GetInputFocusRequest{}, &focus)

	if focus.Focus != w || focus.RevertTo != proto.InputFocusNone {
		t.Fatalf("focus %+v after the focus window was unmapped", focus)
	}

	c.ok(&proto.DestroyWindowRequest{Window: w})
	c.reply(&proto.GetInputFocusRequest{}, &focus)

	if focus.Focus != proto.InputFocusNone {
		t.Fatalf("focus %+v after the focus window was destroyed", focus)
	}
}

func TestFocusDetails(t *testing.T) {
	s := New(Config{Width: 200, Height: 200})
	c := dial(t, s, binary.LittleEndian, nil)
	root := c.setup.Roots[0].Root

	a := c.window(root, 50, 50, 40, 40, proto.EventMaskFocusChange)
	b := c.window(a, 10, 10, 10, 10, proto.EventMaskFocusChange)
	other := c.window(root, 120, 120, 20, 20, proto.EventMaskFocusChange)

	for _, w := range []proto.Window{a, b, other} {
		c.ok(&proto.MapWindowRequest{Window: w})
	}

	c.selectInput(root, proto.EventMaskFocusChange)
	s.Motion(5, 5)
	c.quiet()

	in := func(w proto.Window, detail uint8) proto.Event { return &proto.FocusInEvent{Detail: detail, Event: w} }
	out := func(w proto.Window, detail uint8) proto.Event { return &proto.FocusOutEvent{Detail: detail, Event: w} }

	move := func(what string, to proto.Window, want ...proto.Event) {
		t.Helper()

		c.ok(&proto.SetInputFocusRequest{Focus: to, RevertTo: proto.InputFocusNone})

		for _, ev := range want {
			c.event(ev)
		}

		if len(c.events) != 0 {
			t.Fatalf("%s: %d more events, first code %d detail %d", what, len(c.events), c.events[0][0]&0x7f, c.events[0][1])
		}
	}

	const (
		ancestor         = proto.NotifyDetailAncestor
		virtual          = proto.NotifyDetailVirtual
		inferior         = proto.NotifyDetailInferior
		nonlinear        = proto.NotifyDetailNonlinear
		nonlinearVirtual = proto.NotifyDetailNonlinearVirtual
		pointer          = proto.NotifyDetailPointer
		pointerRoot      = proto.NotifyDetailPointerRoot
		none             = proto.NotifyDetailNone
	)

	deep := c.window(b, 2, 2, 4, 4, proto.EventMaskFocusChange)
	c.ok(&proto.MapWindowRequest{Window: deep})

	move("PointerRoot to a window", a, out(root, pointer), out(root, pointerRoot), in(root, nonlinearVirtual), in(a, nonlinear))
	move("to an inferior", deep, out(a, inferior), in(b, virtual), in(deep, ancestor))
	move("to an ancestor", a, out(deep, ancestor), out(b, virtual), in(a, inferior))
	move("to an unrelated window", other, out(a, nonlinear), in(other, nonlinear))
	move("to a nested unrelated window", b, out(other, nonlinear), in(a, nonlinearVirtual), in(b, nonlinear))
	move("from a nested window", other, out(b, nonlinear), out(a, nonlinearVirtual), in(other, nonlinear))
	move("to None", proto.InputFocusNone, out(other, nonlinear), out(root, nonlinearVirtual), in(root, none))
	move("None to PointerRoot", proto.InputFocusPointerRoot, out(root, none), in(root, pointerRoot), in(root, pointer))

	s.Motion(65, 65)
	c.quiet()

	move("PointerRoot with the pointer in a nested window", other,
		out(deep, pointer), out(b, pointer), out(a, pointer), out(root, pointer), out(root, pointerRoot), in(root, nonlinearVirtual), in(other, nonlinear))
	move("back to PointerRoot", proto.InputFocusPointerRoot,
		out(other, nonlinear), out(root, nonlinearVirtual), in(root, pointerRoot), in(root, pointer), in(a, pointer), in(b, pointer), in(deep, pointer))
	move("to an ancestor of the window under the pointer", a,
		out(deep, pointer), out(b, pointer), out(a, pointer), out(root, pointer), out(root, pointerRoot), in(root, nonlinearVirtual), in(a, nonlinear), in(b, pointer), in(deep, pointer))
	move("to None with the pointer inside", proto.InputFocusNone,
		out(deep, pointer), out(b, pointer), out(a, nonlinear), out(root, nonlinearVirtual), in(root, none))
}

func TestRegion(t *testing.T) {
	const size = 24

	rng := rand.New(rand.NewPCG(9, 9))

	type bitmap [size][size]bool

	random := func() (region, bitmap) {
		var r region
		var b bitmap

		for range rng.IntN(5) {
			x0, y0 := rng.IntN(size), rng.IntN(size)
			rc := rect{x0, y0, x0 + rng.IntN(size-x0+1), y0 + rng.IntN(size-y0+1)}
			r = r.union(rectRegion(rc))

			for y := rc.y0; y < rc.y1; y++ {
				for x := rc.x0; x < rc.x1; x++ {
					b[y][x] = true
				}
			}
		}

		return r, b
	}

	check := func(name string, r region, want func(x, y int) bool) {
		t.Helper()

		var got bitmap

		prev := rect{}

		for i, rc := range r.rects() {
			if rc.empty() || (i > 0 && (rc.y0 < prev.y0 || (rc.y0 == prev.y0 && rc.x0 <= prev.x1))) {
				t.Fatalf("%s: rectangle %+v after %+v", name, rc, prev)
			}

			prev = rc

			for y := rc.y0; y < rc.y1; y++ {
				for x := rc.x0; x < rc.x1; x++ {
					if got[y][x] {
						t.Fatalf("%s: rectangles overlap at %d,%d", name, x, y)
					}

					got[y][x] = true
				}
			}
		}

		for y := range size {
			for x := range size {
				if got[y][x] != want(x, y) || r.contains(x, y) != want(x, y) {
					t.Fatalf("%s: wrong at %d,%d", name, x, y)
				}
			}
		}

		for i := 1; i < len(r.bands); i++ {
			if a, b := r.bands[i-1], r.bands[i]; a.y1 == b.y0 && reflect.DeepEqual(a.walls, b.walls) {
				t.Fatalf("%s: bands %d and %d are not merged", name, i-1, i)
			}
		}
	}

	for range 3000 {
		a, ba := random()
		b, bb := random()

		check("union", a.union(b), func(x, y int) bool { return ba[y][x] || bb[y][x] })
		check("intersect", a.intersect(b), func(x, y int) bool { return ba[y][x] && bb[y][x] })
		check("subtract", a.subtract(b), func(x, y int) bool { return ba[y][x] && !bb[y][x] })

		if !a.subtract(b).union(a.intersect(b)).equal(a) {
			t.Fatal("subtract and intersect do not add up to the region")
		}

		if !a.translate(3, -2).translate(-3, 2).equal(a) {
			t.Fatal("translate there and back")
		}
	}
}

func (c *testClient) pixels(d proto.Drawable, x, y int16, width, height uint16) []uint32 {
	c.t.Helper()

	var reply proto.GetImageReply
	c.reply(&proto.GetImageRequest{Format: proto.ImageFormatZPixmap, Drawable: d, X: x, Y: y, Width: width, Height: height, PlaneMask: ^uint32(0)}, &reply)

	out := make([]uint32, int(width)*int(height))
	for i := range out {
		out[i] = binary.LittleEndian.Uint32(reply.Data[i*4:])
	}

	return out
}

func (c *testClient) gc(d proto.Drawable, mask uint32, q proto.CreateGCRequest) proto.Gcontext {
	c.t.Helper()

	q.Cid, q.Drawable, q.ValueMask = proto.Gcontext(c.id()), d, mask
	c.ok(&q)

	return q.Cid
}

func (c *testClient) picture(d proto.Drawable, x, y int16, width, height uint16, colors map[uint32]byte) string {
	c.t.Helper()

	var b []byte

	for i, v := range c.pixels(d, x, y, width, height) {
		if i > 0 && i%int(width) == 0 {
			b = append(b, '\n')
		}

		ch, ok := colors[v]
		if !ok {
			ch = '?'
		}

		b = append(b, ch)
	}

	return string(b)
}

func same(t *testing.T, name, got, want string) {
	t.Helper()

	if got != want {
		t.Fatalf("%s\n got:\n%s\nwant:\n%s", name, got, want)
	}
}

func TestExpose(t *testing.T) {
	c := dial(t, New(Config{Width: 100, Height: 100}), binary.LittleEndian, nil)
	root := c.setup.Roots[0].Root
	colors := map[uint32]byte{0: '.', 0x111111: 'a', 0x222222: 'b', 0x333333: 'c', 0xffffff: '#'}

	create := func(parent proto.Window, x, y int16, w, h, border uint16, pixel uint32) proto.Window {
		t.Helper()

		id := proto.Window(c.id())
		c.ok(&proto.CreateWindowRequest{Wid: id, Parent: parent, X: x, Y: y, Width: w, Height: h, BorderWidth: border,
			ValueMask: proto.CWBackPixel | proto.CWBorderPixel | proto.CWEventMask, BackgroundPixel: pixel, BorderPixel: 0xffffff,
			EventMask: proto.EventMaskExposure})

		return id
	}

	a := create(root, 1, 1, 6, 4, 1, 0x111111)
	c.quiet()

	c.ok(&proto.MapWindowRequest{Window: a})
	c.event(&proto.ExposeEvent{Window: a, Width: 6, Height: 4})

	same(t, "one window", c.picture(proto.Drawable(root), 0, 0, 10, 8, colors), ""+
		"..........\n"+
		".########.\n"+
		".#aaaaaa#.\n"+
		".#aaaaaa#.\n"+
		".#aaaaaa#.\n"+
		".#aaaaaa#.\n"+
		".########.\n"+
		"..........")

	b := create(root, 5, 4, 4, 3, 0, 0x222222)
	c.ok(&proto.MapWindowRequest{Window: b})
	c.event(&proto.ExposeEvent{Window: b, Width: 4, Height: 3})

	child := create(a, 0, 0, 2, 2, 0, 0x333333)
	c.ok(&proto.MapWindowRequest{Window: child})
	c.event(&proto.ExposeEvent{Window: child, Width: 2, Height: 2})

	g := c.gc(proto.Drawable(a), proto.GCForeground, proto.CreateGCRequest{Foreground: 0})
	c.ok(&proto.PolyFillRectangleRequest{Drawable: proto.Drawable(a), Gc: g, Rectangles: []proto.Rectangle{{X: 1, Y: 1, Width: 50, Height: 2}}})

	same(t, "clipped fill", c.picture(proto.Drawable(root), 0, 0, 10, 8, colors), ""+
		"..........\n"+
		".########.\n"+
		".#ccaaaa#.\n"+
		".#cc....#.\n"+
		".#a..bbbb.\n"+
		".#aaabbbb.\n"+
		".####bbbb.\n"+
		"..........")

	c.ok(&proto.ChangeGCRequest{Gc: g, ValueMask: proto.GCSubwindowMode, SubwindowMode: proto.SubwindowModeIncludeInferiors})
	c.ok(&proto.PolyFillRectangleRequest{Drawable: proto.Drawable(a), Gc: g, Rectangles: []proto.Rectangle{{X: 0, Y: 0, Width: 1, Height: 1}}})

	if got := c.pixels(proto.Drawable(root), 2, 2, 1, 1)[0]; got != 0 {
		t.Fatalf("IncludeInferiors did not draw over the child: %06x", got)
	}

	c.ok(&proto.UnmapWindowRequest{Window: b})
	c.event(&proto.ExposeEvent{Window: a, X: 3, Y: 2, Width: 3, Height: 2})

	same(t, "after the unmap", c.picture(proto.Drawable(root), 0, 0, 10, 8, colors), ""+
		"..........\n"+
		".########.\n"+
		".#.caaaa#.\n"+
		".#cc....#.\n"+
		".#a..aaa#.\n"+
		".#aaaaaa#.\n"+
		".########.\n"+
		"..........")

	c.ok(&proto.ConfigureWindowRequest{Window: a, ValueMask: proto.ConfigWindowX, X: 2})
	c.event(&proto.ExposeEvent{Window: child, Width: 2, Height: 2})
	c.event(&proto.ExposeEvent{Window: a, X: 2, Width: 4, Height: 2, Count: 1})
	c.event(&proto.ExposeEvent{Window: a, Y: 2, Width: 6, Height: 2})

	c.ok(&proto.ClearAreaRequest{Window: a, X: 4, Y: 3, Exposures: true})
	c.event(&proto.ExposeEvent{Window: a, X: 4, Y: 3, Width: 2, Height: 1})

	c.ok(&proto.DestroyWindowRequest{Window: a})

	for _, v := range c.pixels(proto.Drawable(root), 0, 0, 100, 100) {
		if v != 0 {
			t.Fatalf("the root is not clean after the window went away: %06x", v)
		}
	}

	c.fail(&proto.GetImageRequest{Format: proto.ImageFormatZPixmap, Drawable: proto.Drawable(root), X: 90, Width: 20, Height: 1}, proto.BadMatch)
}

func TestDrawing(t *testing.T) {
	c := dial(t, New(Config{}), binary.LittleEndian, nil)
	root := proto.Drawable(c.setup.Roots[0].Root)
	colors := map[uint32]byte{0: '.', 1: '#', 2: 'o'}

	pm := proto.Drawable(c.id())
	c.ok(&proto.CreatePixmapRequest{Depth: 24, Pid: proto.Pixmap(pm), Drawable: root, Width: 8, Height: 6})
	c.fail(&proto.CreatePixmapRequest{Depth: 16, Pid: proto.Pixmap(c.id()), Drawable: root, Width: 8, Height: 6}, proto.BadValue)

	g := c.gc(pm, proto.GCForeground, proto.CreateGCRequest{Foreground: 1})
	clear := func() {
		t.Helper()
		c.ok(&proto.ChangeGCRequest{Gc: g, ValueMask: proto.GCForeground | proto.GCFunction | proto.GCLineWidth | proto.GCCapStyle | proto.GCClipMask,
			Function: proto.GXCopy, CapStyle: proto.CapStyleButt})
		c.ok(&proto.PolyFillRectangleRequest{Drawable: pm, Gc: g, Rectangles: []proto.Rectangle{{Width: 8, Height: 6}}})
		c.ok(&proto.ChangeGCRequest{Gc: g, ValueMask: proto.GCForeground, Foreground: 1})
	}

	clear()
	c.ok(&proto.PolyLineRequest{Drawable: pm, Gc: g, Points: []proto.Point{{X: 1, Y: 1}, {X: 6, Y: 1}, {X: 6, Y: 4}}})
	same(t, "thin lines", c.picture(pm, 0, 0, 8, 6, colors), ""+
		"........\n"+
		".######.\n"+
		"......#.\n"+
		"......#.\n"+
		"......#.\n"+
		"........")

	clear()
	c.ok(&proto.ChangeGCRequest{Gc: g, ValueMask: proto.GCCapStyle, CapStyle: proto.CapStyleNotLast})
	c.ok(&proto.PolySegmentRequest{Drawable: pm, Gc: g, Segments: []proto.Segment{{X1: 0, Y1: 0, X2: 5, Y2: 5}, {X1: 7, Y1: 2, X2: 5, Y2: 2}}})
	same(t, "segments without the last point", c.picture(pm, 0, 0, 8, 6, colors), ""+
		"#.......\n"+
		".#......\n"+
		"..#...##\n"+
		"...#....\n"+
		"....#...\n"+
		"........")

	clear()
	c.ok(&proto.PolyRectangleRequest{Drawable: pm, Gc: g, Rectangles: []proto.Rectangle{{X: 1, Y: 1, Width: 5, Height: 3}}})
	c.ok(&proto.PolyPointRequest{Drawable: pm, Gc: g, CoordinateMode: proto.CoordModePrevious, Points: []proto.Point{{X: 3, Y: 2}, {X: 1, Y: 1}}})
	same(t, "rectangle and points", c.picture(pm, 0, 0, 8, 6, colors), ""+
		"........\n"+
		".######.\n"+
		".#.#..#.\n"+
		".#..#.#.\n"+
		".######.\n"+
		"........")

	clear()
	c.ok(&proto.FillPolyRequest{Drawable: pm, Gc: g, Points: []proto.Point{{X: 0, Y: 0}, {X: 8, Y: 0}, {X: 0, Y: 4}}})
	same(t, "triangle", c.picture(pm, 0, 0, 8, 6, colors), ""+
		"#######.\n"+
		"#####...\n"+
		"###.....\n"+
		"#.......\n"+
		"........\n"+
		"........")

	clear()
	c.ok(&proto.ChangeGCRequest{Gc: g, ValueMask: proto.GCLineStyle | proto.GCBackground, LineStyle: proto.LineStyleOnOffDash, Background: 2})
	c.ok(&proto.SetDashesRequest{Gc: g, Dashes: []uint8{2, 1}})
	c.ok(&proto.PolyLineRequest{Drawable: pm, Gc: g, Points: []proto.Point{{X: 0, Y: 1}, {X: 7, Y: 1}, {X: 7, Y: 5}}})
	same(t, "dashes carried around a corner", c.picture(pm, 0, 0, 8, 6, colors), ""+
		"........\n"+
		"##.##.##\n"+
		"........\n"+
		".......#\n"+
		".......#\n"+
		"........")

	clear()
	c.ok(&proto.ChangeGCRequest{Gc: g, ValueMask: proto.GCLineStyle, LineStyle: proto.LineStyleDoubleDash})
	c.ok(&proto.SetDashesRequest{Gc: g, DashOffset: 1, Dashes: []uint8{2, 1}})
	c.ok(&proto.PolySegmentRequest{Drawable: pm, Gc: g, Segments: []proto.Segment{{X1: 0, Y1: 1, X2: 7, Y2: 1}, {X1: 0, Y1: 3, X2: 7, Y2: 3}}})
	same(t, "double dashes with an offset, restarted per segment", c.picture(pm, 0, 0, 8, 6, colors), ""+
		"........\n"+
		"#o##o##o\n"+
		"........\n"+
		"#o##o##o\n"+
		"........\n"+
		"........")

	clear()
	c.ok(&proto.ChangeGCRequest{Gc: g, ValueMask: proto.GCLineStyle | proto.GCLineWidth, LineStyle: proto.LineStyleOnOffDash, LineWidth: 2})
	c.ok(&proto.SetDashesRequest{Gc: g, Dashes: []uint8{3, 2}})
	c.ok(&proto.PolyLineRequest{Drawable: pm, Gc: g, Points: []proto.Point{{X: 0, Y: 2}, {X: 8, Y: 2}}})
	same(t, "wide dashes", c.picture(pm, 0, 0, 8, 6, colors), ""+
		"........\n"+
		"###..###\n"+
		"###..###\n"+
		"........\n"+
		"........\n"+
		"........")

	c.ok(&proto.ChangeGCRequest{Gc: g, ValueMask: proto.GCLineStyle, LineStyle: proto.LineStyleSolid})
	clear()
	c.ok(&proto.ChangeGCRequest{Gc: g, ValueMask: proto.GCLineWidth, LineWidth: 2})
	c.ok(&proto.PolyLineRequest{Drawable: pm, Gc: g, Points: []proto.Point{{X: 1, Y: 2}, {X: 5, Y: 2}, {X: 5, Y: 5}}})
	same(t, "wide lines with a miter join", c.picture(pm, 0, 0, 8, 6, colors), ""+
		"........\n"+
		".#####..\n"+
		".#####..\n"+
		"....##..\n"+
		"....##..\n"+
		"........")

	clear()
	c.ok(&proto.ChangeGCRequest{Gc: g, ValueMask: proto.GCFunction | proto.GCForeground, Function: proto.GXXor, Foreground: 3})
	c.ok(&proto.PolyFillRectangleRequest{Drawable: pm, Gc: g, Rectangles: []proto.Rectangle{{X: 0, Y: 0, Width: 4, Height: 2}, {X: 2, Y: 0, Width: 4, Height: 1}}})
	same(t, "xor", c.picture(pm, 0, 0, 8, 2, map[uint32]byte{0: '.', 3: '#'}), ""+
		"##..##..\n"+
		"####....")

	mask := proto.Drawable(c.id())
	c.ok(&proto.CreatePixmapRequest{Depth: 1, Pid: proto.Pixmap(mask), Drawable: root, Width: 4, Height: 2})

	bits := c.gc(mask, 0, proto.CreateGCRequest{})
	c.ok(&proto.PutImageRequest{Format: proto.ImageFormatZPixmap, Drawable: mask, Gc: bits, Width: 4, Height: 2, Depth: 1, Data: []byte{0b0101, 0, 0, 0, 0b0011, 0, 0, 0}})
	c.fail(&proto.PolyFillRectangleRequest{Drawable: mask, Gc: g}, proto.BadMatch)

	clear()
	c.ok(&proto.ChangeGCRequest{Gc: g, ValueMask: proto.GCClipMask | proto.GCClipOriginX | proto.GCClipOriginY, ClipMask: proto.Pixmap(mask), ClipXOrigin: 1, ClipYOrigin: 1})
	c.ok(&proto.PolyFillRectangleRequest{Drawable: pm, Gc: g, Rectangles: []proto.Rectangle{{Width: 8, Height: 6}}})
	same(t, "clip mask", c.picture(pm, 0, 0, 8, 6, colors), ""+
		"........\n"+
		".#.#....\n"+
		".##.....\n"+
		"........\n"+
		"........\n"+
		"........")

	clear()
	c.ok(&proto.ChangeGCRequest{Gc: g, ValueMask: proto.GCForeground | proto.GCBackground, Foreground: 1, Background: 2})
	c.ok(&proto.CopyPlaneRequest{SrcDrawable: mask, DstDrawable: pm, Gc: g, DstX: 2, DstY: 3, Width: 4, Height: 2, BitPlane: 1})
	c.event(&proto.NoExposureEvent{Drawable: pm, MajorOpcode: proto.OpCopyPlane})
	same(t, "copy plane", c.picture(pm, 0, 0, 8, 6, colors), ""+
		"........\n"+
		"........\n"+
		"........\n"+
		"..#o#o..\n"+
		"..##oo..\n"+
		"........")

	c.ok(&proto.CopyAreaRequest{SrcDrawable: pm, DstDrawable: pm, Gc: g, SrcX: 2, SrcY: 3, DstX: 3, DstY: 2, Width: 8, Height: 2})
	c.event(&proto.NoExposureEvent{Drawable: pm, MajorOpcode: proto.OpCopyArea})
	same(t, "overlapping copy", c.picture(pm, 0, 0, 8, 6, colors), ""+
		"........\n"+
		"........\n"+
		"...#o#o.\n"+
		"..###oo.\n"+
		"..##oo..\n"+
		"........")

	c.ok(&proto.CopyAreaRequest{SrcDrawable: pm, DstDrawable: pm, Gc: g, SrcX: -2, SrcY: 3, Width: 4, Height: 2})
	c.event(&proto.GraphicsExposureEvent{Drawable: pm, Width: 2, Height: 2, MajorOpcode: proto.OpCopyArea})
}

func TestImages(t *testing.T) {
	c := dial(t, New(Config{}), binary.BigEndian, nil)
	root := proto.Drawable(c.setup.Roots[0].Root)

	pm := proto.Drawable(c.id())
	c.ok(&proto.CreatePixmapRequest{Depth: 24, Pid: proto.Pixmap(pm), Drawable: root, Width: 3, Height: 2})

	g := c.gc(pm, proto.GCForeground|proto.GCBackground, proto.CreateGCRequest{Foreground: 0xaa0000, Background: 0x0000bb})

	data := []byte{1, 2, 3, 0, 4, 5, 6, 0xff, 7, 8, 9, 0, 10, 11, 12, 0, 13, 14, 15, 0, 16, 17, 18, 0}
	c.ok(&proto.PutImageRequest{Format: proto.ImageFormatZPixmap, Drawable: pm, Gc: g, Width: 3, Height: 2, Depth: 24, Data: data})

	var reply proto.GetImageReply

	c.reply(&proto.GetImageRequest{Format: proto.ImageFormatZPixmap, Drawable: pm, Width: 3, Height: 2, PlaneMask: ^uint32(0)}, &reply)

	data[7] = 0
	if !bytes.Equal(reply.Data, data) || reply.Depth != 24 {
		t.Fatalf("image came back as % x", reply.Data)
	}

	c.ok(&proto.PutImageRequest{Format: proto.ImageFormatXYBitmap, Drawable: pm, Gc: g, Width: 3, Height: 1, DstY: 1, LeftPad: 2, Depth: 1, Data: []byte{0b10100, 0, 0, 0}})

	c.reply(&proto.GetImageRequest{Format: proto.ImageFormatZPixmap, Drawable: pm, Y: 1, Width: 3, Height: 1, PlaneMask: 0xff00ff}, &reply)
	if !bytes.Equal(reply.Data, []byte{0, 0, 0xaa, 0, 0xbb, 0, 0, 0, 0, 0, 0xaa, 0}) {
		t.Fatalf("bitmap drawn as % x", reply.Data)
	}

	c.reply(&proto.GetImageRequest{Format: proto.ImageFormatXYPixmap, Drawable: pm, Y: 1, Width: 3, Height: 1, PlaneMask: 0x800080}, &reply)
	if !bytes.Equal(reply.Data, []byte{0b101, 0, 0, 0, 0b010, 0, 0, 0}) {
		t.Fatalf("planes % x", reply.Data)
	}

	c.fail(&proto.PutImageRequest{Format: proto.ImageFormatZPixmap, Drawable: pm, Gc: g, Width: 3, Height: 2, Depth: 24, Data: data[:20]}, proto.BadLength)
	c.fail(&proto.PutImageRequest{Format: proto.ImageFormatZPixmap, Drawable: pm, Gc: g, Width: 3, Height: 2, Depth: 1, Data: data}, proto.BadMatch)
	c.fail(&proto.GetImageRequest{Format: proto.ImageFormatZPixmap, Drawable: pm, Width: 4, Height: 2}, proto.BadMatch)

	var color proto.AllocNamedColorReply

	c.reply(&proto.AllocNamedColorRequest{Cmap: c.setup.Roots[0].DefaultColormap, Name: "Alice Blue"}, &color)
	if color.Pixel != 0xf0f8ff || color.ExactRed != 0xf0f0 {
		t.Fatalf("named color %+v", color)
	}

	c.fail(&proto.AllocNamedColorRequest{Cmap: c.setup.Roots[0].DefaultColormap, Name: "no such color"}, proto.BadName)
}

func (c *testClient) input(want proto.Event) {
	c.t.Helper()

	if len(c.events) == 0 {
		c.sync()
	}

	if len(c.events) == 0 {
		c.t.Fatalf("no event, want %T %+v", want, want)
	}

	p := c.events[0]
	c.events = c.events[1:]

	got := newEvent(p)
	got.Decode(proto.NewReader(c.order, p))

	for _, name := range []string{"Time", "ServerTime", "Timestamp", "SelectionTimestamp", "ConfigTimestamp"} {
		if f := reflect.ValueOf(got).Elem().FieldByName(name); f.IsValid() {
			f.SetUint(0)
		}
	}

	if !reflect.DeepEqual(got, want) {
		c.t.Fatalf("event\n got %T %+v\nwant %T %+v", got, got, want, want)
	}
}

func (c *testClient) extended(want proto.Event) {
	c.t.Helper()

	if len(c.events) == 0 {
		c.sync()
	}

	if len(c.events) == 0 {
		c.t.Fatalf("no event, want %T %+v", want, want)
	}

	got := slices.Clone(c.events[0])
	c.events = c.events[1:]

	w := proto.NewWriter(c.order)
	want.Encode(w, 0)

	if len(got) >= 16 {
		clear(got[2:4])
		clear(got[12:16])
	}

	if !bytes.Equal(got, w.B) {
		c.t.Fatalf("event, want %T\n got % x\nwant % x", want, got, w.B)
	}
}

func TestFonts(t *testing.T) {
	c := dial(t, New(Config{}), binary.LittleEndian, nil)
	root := proto.Drawable(c.setup.Roots[0].Root)

	var list proto.ListFontsReply

	c.reply(&proto.ListFontsRequest{MaxNames: 100, Pattern: "-misc-fixed-medium-r-*--13-*-c-60-*"}, &list)
	if len(list.Names) != 2 || list.Names[0].Name != "-misc-fixed-medium-r-semicondensed--13-120-75-75-c-60-iso8859-1" {
		t.Fatalf("fonts %+v", list.Names)
	}

	var path proto.GetFontPathReply

	c.reply(&proto.GetFontPathRequest{}, &path)
	if !slices.Equal(path.Path, []proto.Str{{Name: "built-ins"}}) {
		t.Fatalf("font path %+v", path.Path)
	}

	c.ok(&proto.SetFontPathRequest{Font: path.Path})
	c.ok(&proto.SetFontPathRequest{})
	c.fail(&proto.SetFontPathRequest{Font: []proto.Str{{Name: "/usr/share/fonts/misc"}}}, proto.BadValue)

	c.reply(&proto.ListFontsRequest{MaxNames: 1, Pattern: "*"}, &list)
	if len(list.Names) != 1 || list.Names[0].Name != "fixed" {
		t.Fatalf("fonts %+v", list.Names)
	}

	c.fail(&proto.OpenFontRequest{Fid: proto.Font(c.id()), Name: "no-such-font"}, proto.BadName)

	fixed := proto.Font(c.id())
	c.ok(&proto.OpenFontRequest{Fid: fixed, Name: "FIXED"})

	var info proto.QueryFontReply

	c.reply(&proto.QueryFontRequest{Font: proto.Fontable(fixed)}, &info)
	if info.FontAscent != 11 || info.FontDescent != 2 || info.MaxBounds.CharacterWidth != 6 || info.MinBounds.CharacterWidth != 6 ||
		info.MaxCharOrByte2 != 255 || info.MaxByte1 != 0 || len(info.CharInfos) != 256 || info.CharInfos['A'].CharacterWidth != 6 {
		t.Fatalf("fixed: %+v", info)
	}

	for pattern, want := range map[string]string{
		"-*-helvetica-medium-r-*-*-*-120-*-*-*-*-*-*": "-adobe-helvetica-medium-r-normal--12-120-75-75-p-67-iso8859-1",
		"-*-courier-bold-o-normal--*-140-*-*-*-*-*-1": "-adobe-courier-bold-o-normal--14-140-75-75-m-90-iso8859-1",
		"-adobe-symbol-*-*-*-*-*-120-*-*-*-*-*-*":     "-adobe-symbol-medium-r-normal--12-120-75-75-p-74-adobe-fontspecific",
		"8x13BOLD": "8x13bold",
		"variable": "variable",
	} {
		c.reply(&proto.ListFontsRequest{MaxNames: 1, Pattern: pattern}, &list)
		if len(list.Names) != 1 || list.Names[0].Name != want {
			t.Fatalf("%s: %+v", pattern, list.Names)
		}
	}

	c.reply(&proto.ListFontsRequest{MaxNames: 1, Pattern: "8x13b"}, &list)
	if len(list.Names) != 0 {
		t.Fatalf("8x13b: %+v", list.Names)
	}

	for _, f := range fontFiles {
		id := proto.Font(c.id())
		c.ok(&proto.OpenFontRequest{Fid: id, Name: f.name})
		c.reply(&proto.QueryFontRequest{Font: proto.Fontable(id)}, &info)

		if info.FontAscent <= 0 || info.MaxBounds.CharacterWidth <= 0 || len(info.CharInfos) == 0 {
			t.Fatalf("%s: ascent %d, width %d, %d characters", f.name, info.FontAscent, info.MaxBounds.CharacterWidth, len(info.CharInfos))
		}

		c.ok(&proto.CloseFontRequest{Font: id})
	}

	variable := proto.Font(c.id())
	c.ok(&proto.OpenFontRequest{Fid: variable, Name: "variable"})
	c.reply(&proto.QueryFontRequest{Font: proto.Fontable(variable)}, &info)

	if info.CharInfos['i'].CharacterWidth >= info.CharInfos['W'].CharacterWidth || info.MinBounds.CharacterWidth == info.MaxBounds.CharacterWidth {
		t.Fatalf("variable is not proportional: i %d, W %d", info.CharInfos['i'].CharacterWidth, info.CharInfos['W'].CharacterWidth)
	}

	wide := proto.Font(c.id())
	c.ok(&proto.OpenFontRequest{Fid: wide, Name: "-misc-fixed-medium-r-normal--20-200-75-75-c-100-iso10646-1"})

	var extents proto.QueryTextExtentsReply

	c.reply(&proto.QueryTextExtentsRequest{Font: proto.Fontable(wide), OddLength: true, String: []proto.Char2b{{Byte2: 'a'}, {Byte1: 0x04, Byte2: 0x10}, {Byte2: 'b'}, {}}}, &extents)
	if extents.OverallWidth != 30 || extents.FontAscent != 16 || extents.FontDescent != 4 {
		t.Fatalf("extents %+v", extents)
	}

	pm := proto.Drawable(c.id())
	c.ok(&proto.CreatePixmapRequest{Depth: 24, Pid: proto.Pixmap(pm), Drawable: root, Width: 14, Height: 9})

	small := proto.Font(c.id())
	c.ok(&proto.OpenFontRequest{Fid: small, Name: "5x8"})
	c.fail(&proto.CreateGCRequest{Cid: proto.Gcontext(c.id()), Drawable: pm, ValueMask: proto.GCFont, Font: 12345}, proto.BadFont)

	g := c.gc(pm, proto.GCForeground|proto.GCBackground|proto.GCFont, proto.CreateGCRequest{Foreground: 1, Background: 2, Font: small})
	colors := map[uint32]byte{0: '.', 1: '#', 2: 'o'}

	c.ok(&proto.ImageText8Request{Drawable: pm, Gc: g, X: 2, Y: 7, String: "Hi"})
	same(t, "image text", c.picture(pm, 0, 0, 14, 9, colors), ""+
		"..oooooooooo..\n"+
		"..#oo#ooo#oo..\n"+
		"..#oo#oooooo..\n"+
		"..####oo##oo..\n"+
		"..#oo#ooo#oo..\n"+
		"..#oo#ooo#oo..\n"+
		"..#oo#oo###o..\n"+
		"..oooooooooo..\n"+
		"..............")

	c.ok(&proto.ChangeGCRequest{Gc: g, ValueMask: proto.GCForeground, Foreground: 0})
	c.ok(&proto.PolyFillRectangleRequest{Drawable: pm, Gc: g, Rectangles: []proto.Rectangle{{Width: 14, Height: 9}}})
	c.ok(&proto.ChangeGCRequest{Gc: g, ValueMask: proto.GCForeground, Foreground: 1})
	c.ok(&proto.PolyText8Request{Drawable: pm, Gc: g, X: 0, Y: 7, Items: []byte{1, 1, 'i', 1, 2, 'i'}})
	same(t, "poly text", c.picture(pm, 0, 0, 14, 9, colors), ""+
		"..............\n"+
		"...#......#...\n"+
		"..............\n"+
		"..##.....##...\n"+
		"...#......#...\n"+
		"...#......#...\n"+
		"..###....###..\n"+
		"..............\n"+
		"..............")

	c.fail(&proto.PolyText8Request{Drawable: pm, Gc: g, Items: []byte{5, 0, 'a'}}, proto.BadLength)

	shift := func(f proto.Font) []byte { return []byte{255, byte(f >> 24), byte(f >> 16), byte(f >> 8), byte(f)} }

	c.ok(&proto.ChangeGCRequest{Gc: g, ValueMask: proto.GCForeground | proto.GCFont, Foreground: 0, Font: fixed})
	c.ok(&proto.PolyFillRectangleRequest{Drawable: pm, Gc: g, Rectangles: []proto.Rectangle{{Width: 14, Height: 9}}})
	c.ok(&proto.ChangeGCRequest{Gc: g, ValueMask: proto.GCForeground, Foreground: 1})
	c.ok(&proto.PolyText16Request{Drawable: pm, Gc: g, X: 0, Y: 7, Items: append(shift(small), 1, 1, 0, 'i', 1, 2, 0, 'i')})

	twice := "" +
		"..............\n" +
		"...#......#...\n" +
		"..............\n" +
		"..##.....##...\n" +
		"...#......#...\n" +
		"...#......#...\n" +
		"..###....###..\n" +
		"..............\n" +
		".............."
	same(t, "poly text 16 after a font item", c.picture(pm, 0, 0, 14, 9, colors), twice)

	c.ok(&proto.ChangeGCRequest{Gc: g, ValueMask: proto.GCForeground, Foreground: 0})
	c.ok(&proto.PolyFillRectangleRequest{Drawable: pm, Gc: g, Rectangles: []proto.Rectangle{{Width: 14, Height: 9}}})
	c.ok(&proto.ChangeGCRequest{Gc: g, ValueMask: proto.GCForeground, Foreground: 1})
	c.ok(&proto.PolyText8Request{Drawable: pm, Gc: g, X: 0, Y: 7, Items: []byte{1, 1, 'i', 1, 2, 'i'}})
	same(t, "the font item changed the font of the graphics context", c.picture(pm, 0, 0, 14, 9, colors), twice)

	c.fail(&proto.PolyText16Request{Drawable: pm, Gc: g, Items: shift(12345)}, proto.BadFont)
	c.fail(&proto.PolyText16Request{Drawable: pm, Gc: g, Items: []byte{255, 0, 0}}, proto.BadLength)
	c.fail(&proto.PolyText16Request{Drawable: pm, Gc: g, Items: []byte{4, 0, 0, 'a', 0}}, proto.BadLength)

	cursors := proto.Font(c.id())
	c.ok(&proto.OpenFontRequest{Fid: cursors, Name: "cursor"})

	arrow := proto.Cursor(c.id())
	c.ok(&proto.CreateGlyphCursorRequest{Cid: arrow, SourceFont: cursors, MaskFont: cursors, SourceChar: 68, MaskChar: 69, ForeRed: 0xffff})
	c.fail(&proto.CreateGlyphCursorRequest{Cid: proto.Cursor(c.id()), SourceFont: cursors, SourceChar: 200}, proto.BadValue)

	w := c.window(proto.Window(root), 0, 0, 10, 10, 0)
	c.ok(&proto.ChangeWindowAttributesRequest{Window: w, ValueMask: proto.CWCursor, Cursor: arrow})
	c.fail(&proto.ChangeWindowAttributesRequest{Window: w, ValueMask: proto.CWCursor, Cursor: 999}, proto.BadCursor)
	c.ok(&proto.RecolorCursorRequest{Cursor: arrow})
	c.ok(&proto.FreeCursorRequest{Cursor: arrow})
	c.ok(&proto.CloseFontRequest{Font: fixed})
	c.fail(&proto.CloseFontRequest{Font: fixed}, proto.BadFont)
}

func TestArcs(t *testing.T) {
	c := dial(t, New(Config{}), binary.LittleEndian, nil)
	root := proto.Drawable(c.setup.Roots[0].Root)
	colors := map[uint32]byte{0: '.', 1: '#'}

	pm := proto.Drawable(c.id())
	c.ok(&proto.CreatePixmapRequest{Depth: 24, Pid: proto.Pixmap(pm), Drawable: root, Width: 9, Height: 9})

	g := c.gc(pm, proto.GCForeground, proto.CreateGCRequest{Foreground: 1})

	c.ok(&proto.PolyFillArcRequest{Drawable: pm, Gc: g, Arcs: []proto.Arc{{X: 0, Y: 0, Width: 8, Height: 8, Angle2: 360 * 64}}})
	same(t, "disc", c.picture(pm, 0, 0, 9, 9, colors), ""+
		"..####...\n"+
		".######..\n"+
		"########.\n"+
		"########.\n"+
		"########.\n"+
		"########.\n"+
		".######..\n"+
		"..####...\n"+
		".........")

	c.ok(&proto.ChangeGCRequest{Gc: g, ValueMask: proto.GCForeground, Foreground: 0})
	c.ok(&proto.PolyFillRectangleRequest{Drawable: pm, Gc: g, Rectangles: []proto.Rectangle{{Width: 9, Height: 9}}})
	c.ok(&proto.ChangeGCRequest{Gc: g, ValueMask: proto.GCForeground, Foreground: 1})
	c.ok(&proto.PolyFillArcRequest{Drawable: pm, Gc: g, Arcs: []proto.Arc{{X: 0, Y: 0, Width: 8, Height: 8, Angle1: 90 * 64, Angle2: -90 * 64}}})
	same(t, "pie slice", c.picture(pm, 0, 0, 9, 9, colors), ""+
		"....##...\n"+
		"....###..\n"+
		"....####.\n"+
		"....####.\n"+
		".........\n"+
		".........\n"+
		".........\n"+
		".........\n"+
		".........")

	c.ok(&proto.ChangeGCRequest{Gc: g, ValueMask: proto.GCForeground, Foreground: 0})
	c.ok(&proto.PolyFillRectangleRequest{Drawable: pm, Gc: g, Rectangles: []proto.Rectangle{{Width: 9, Height: 9}}})
	c.ok(&proto.ChangeGCRequest{Gc: g, ValueMask: proto.GCForeground | proto.GCFunction, Foreground: 1, Function: proto.GXXor})
	c.ok(&proto.PolyArcRequest{Drawable: pm, Gc: g, Arcs: []proto.Arc{{X: 0, Y: 0, Width: 8, Height: 8, Angle2: 360 * 64}}})
	same(t, "circle", c.picture(pm, 0, 0, 9, 9, colors), ""+
		"...###...\n"+
		"..#...#..\n"+
		".#.....#.\n"+
		"#.......#\n"+
		"#.......#\n"+
		"#.......#\n"+
		".#.....#.\n"+
		"..#...#..\n"+
		"...###...")
}

func TestKeymap(t *testing.T) {
	c := dial(t, New(Config{}), binary.LittleEndian, nil)

	var keys proto.GetKeyboardMappingReply

	c.reply(&proto.GetKeyboardMappingRequest{FirstKeycode: 38, Count: 2}, &keys)
	if keys.KeysymsPerKeycode != 2 || !reflect.DeepEqual(keys.Keysyms, []proto.Keysym{'a', 'A', 's', 'S'}) {
		t.Fatalf("keys %+v", keys)
	}

	c.fail(&proto.GetKeyboardMappingRequest{FirstKeycode: 7, Count: 1}, proto.BadValue)
	c.fail(&proto.GetKeyboardMappingRequest{FirstKeycode: 250, Count: 7}, proto.BadValue)

	c.ok(&proto.ChangeKeyboardMappingRequest{KeycodeCount: 1, FirstKeycode: 38, KeysymsPerKeycode: 3, Keysyms: []proto.Keysym{'x', 'X', 'y'}})
	c.event(&proto.MappingNotifyEvent{Request: proto.MappingKeyboard, FirstKeycode: 38, Count: 1})

	c.reply(&proto.GetKeyboardMappingRequest{FirstKeycode: 38, Count: 2}, &keys)
	if keys.KeysymsPerKeycode != 3 || !reflect.DeepEqual(keys.Keysyms, []proto.Keysym{'x', 'X', 'y', 's', 'S', 0}) {
		t.Fatalf("keys %+v", keys)
	}

	var mods proto.GetModifierMappingReply

	c.reply(&proto.GetModifierMappingRequest{}, &mods)
	if mods.KeycodesPerModifier != 2 || mods.Keycodes[0] != 50 || mods.Keycodes[1] != 62 || mods.Keycodes[2] != 66 || mods.Keycodes[3] != 0 {
		t.Fatalf("modifiers %+v", mods)
	}

	var status proto.SetModifierMappingReply

	c.reply(&proto.SetModifierMappingRequest{KeycodesPerModifier: 1, Keycodes: []proto.Keycode{50, 0, 37, 0, 0, 0, 0, 0}}, &status)
	c.event(&proto.MappingNotifyEvent{Request: proto.MappingModifier})
	c.fail(&proto.SetModifierMappingRequest{KeycodesPerModifier: 1, Keycodes: []proto.Keycode{50, 50, 0, 0, 0, 0, 0, 0}}, proto.BadValue)

	var buttons proto.GetPointerMappingReply

	c.reply(&proto.GetPointerMappingRequest{}, &buttons)
	if len(buttons.Map) != 9 || buttons.Map[2] != 3 {
		t.Fatalf("buttons %+v", buttons)
	}

	c.fail(&proto.SetPointerMappingRequest{Map: []uint8{1, 2, 3}}, proto.BadValue)
	c.fail(&proto.SetPointerMappingRequest{Map: []uint8{1, 1, 3, 4, 5, 6, 7, 8, 9}}, proto.BadValue)

	var control proto.GetKeyboardControlReply

	c.ok(&proto.ChangeKeyboardControlRequest{ValueMask: proto.KBBellPercent | proto.KBKey | proto.KBAutoRepeatMode, BellPercent: 70, Key: 38, AutoRepeatMode: proto.AutoRepeatModeOff})
	c.reply(&proto.GetKeyboardControlRequest{}, &control)

	if control.BellPercent != 70 || control.AutoRepeats[4] != 0xbf || control.GlobalAutoRepeat != proto.AutoRepeatModeOn {
		t.Fatalf("control %+v", control)
	}

	c.fail(&proto.ChangeKeyboardControlRequest{ValueMask: proto.KBBellPercent, BellPercent: 101}, proto.BadValue)
	c.fail(&proto.ChangeKeyboardControlRequest{ValueMask: proto.KBKey, Key: 38}, proto.BadMatch)

	var pointer proto.GetPointerControlReply

	c.ok(&proto.ChangePointerControlRequest{AccelerationNumerator: 3, AccelerationDenominator: 2, Threshold: -1, DoAcceleration: true, DoThreshold: true})
	c.reply(&proto.GetPointerControlRequest{}, &pointer)

	if pointer.AccelerationNumerator != 3 || pointer.AccelerationDenominator != 2 || pointer.Threshold != 4 {
		t.Fatalf("pointer control %+v", pointer)
	}

	c.fail(&proto.ChangePointerControlRequest{AccelerationDenominator: 0, DoAcceleration: true}, proto.BadValue)
}

func TestInput(t *testing.T) {
	s := New(Config{Width: 100, Height: 100})
	c := dial(t, s, binary.LittleEndian, nil)
	root := c.setup.Roots[0].Root

	all := uint32(proto.EventMaskEnterWindow | proto.EventMaskLeaveWindow | proto.EventMaskPointerMotion | proto.EventMaskButtonPress |
		proto.EventMaskButtonRelease | proto.EventMaskKeyPress | proto.EventMaskKeyRelease)

	a := c.window(root, 10, 10, 20, 20, all)
	b := c.window(a, 5, 5, 5, 5, proto.EventMaskEnterWindow|proto.EventMaskLeaveWindow)
	c.ok(&proto.MapWindowRequest{Window: a})
	c.ok(&proto.MapWindowRequest{Window: b})
	c.quiet()

	s.Motion(12, 13)
	c.input(&proto.EnterNotifyEvent{Detail: proto.NotifyDetailAncestor, Root: root, Event: a, RootX: 12, RootY: 13, EventX: 2, EventY: 3, SameScreenFocus: 3})
	c.input(&proto.MotionNotifyEvent{Root: root, Event: a, RootX: 12, RootY: 13, EventX: 2, EventY: 3, SameScreen: true})

	s.Motion(16, 16)
	c.input(&proto.LeaveNotifyEvent{Detail: proto.NotifyDetailInferior, Root: root, Event: a, RootX: 16, RootY: 16, EventX: 6, EventY: 6, SameScreenFocus: 3})
	c.input(&proto.EnterNotifyEvent{Detail: proto.NotifyDetailAncestor, Root: root, Event: b, RootX: 16, RootY: 16, EventX: 1, EventY: 1, SameScreenFocus: 3})
	c.input(&proto.MotionNotifyEvent{Root: root, Event: a, Child: b, RootX: 16, RootY: 16, EventX: 6, EventY: 6, SameScreen: true})

	s.Key(50, true)
	c.input(&proto.KeyPressEvent{Detail: 50, Root: root, Event: a, Child: b, RootX: 16, RootY: 16, EventX: 6, EventY: 6, SameScreen: true})

	held := uint16(proto.KeyButMaskShift | proto.KeyButMaskButton1)

	s.Button(1, true)
	c.input(&proto.ButtonPressEvent{Detail: 1, Root: root, Event: a, Child: b, RootX: 16, RootY: 16, EventX: 6, EventY: 6, State: proto.KeyButMaskShift, SameScreen: true})
	c.input(&proto.LeaveNotifyEvent{Detail: proto.NotifyDetailAncestor, Root: root, Event: b, RootX: 16, RootY: 16, EventX: 1, EventY: 1,
		State: held, Mode: proto.NotifyModeGrab, SameScreenFocus: 3})
	c.input(&proto.EnterNotifyEvent{Detail: proto.NotifyDetailInferior, Root: root, Event: a, RootX: 16, RootY: 16, EventX: 6, EventY: 6,
		State: held, Mode: proto.NotifyModeGrab, SameScreenFocus: 3})

	s.Motion(50, 60)
	c.input(&proto.LeaveNotifyEvent{Detail: proto.NotifyDetailVirtual, Root: root, Event: a, Child: b, RootX: 50, RootY: 60, EventX: 40, EventY: 50, State: held, SameScreenFocus: 3})
	c.input(&proto.MotionNotifyEvent{Root: root, Event: a, RootX: 50, RootY: 60, EventX: 40, EventY: 50, State: held, SameScreen: true})

	s.Button(1, false)
	c.input(&proto.ButtonReleaseEvent{Detail: 1, Root: root, Event: a, RootX: 50, RootY: 60, EventX: 40, EventY: 50, State: held, SameScreen: true})
	c.input(&proto.LeaveNotifyEvent{Detail: proto.NotifyDetailAncestor, Root: root, Event: a, RootX: 50, RootY: 60, EventX: 40, EventY: 50,
		State: proto.KeyButMaskShift, Mode: proto.NotifyModeUngrab, SameScreenFocus: 3})

	s.Key(50, false)
	c.quiet()

	other := c.window(root, 60, 60, 10, 10, proto.EventMaskKeyPress|proto.EventMaskFocusChange)
	c.ok(&proto.MapWindowRequest{Window: other})
	c.ok(&proto.SetInputFocusRequest{Focus: other, RevertTo: proto.InputFocusPointerRoot})
	c.event(&proto.FocusInEvent{Detail: proto.NotifyDetailNonlinear, Event: other})

	s.Key(38, true)
	c.input(&proto.KeyPressEvent{Detail: 38, Root: root, Event: other, RootX: 50, RootY: 60, EventX: -10, SameScreen: true})
	s.Key(38, false)

	c.ok(&proto.UnmapWindowRequest{Window: other})
	c.event(&proto.FocusOutEvent{Detail: proto.NotifyDetailNonlinear, Event: other})

	s.Motion(16, 16)
	c.input(&proto.EnterNotifyEvent{Detail: proto.NotifyDetailVirtual, Root: root, Event: a, Child: b, RootX: 16, RootY: 16, EventX: 6, EventY: 6, SameScreenFocus: 3})
	c.input(&proto.EnterNotifyEvent{Detail: proto.NotifyDetailAncestor, Root: root, Event: b, RootX: 16, RootY: 16, EventX: 1, EventY: 1, SameScreenFocus: 3})
	c.input(&proto.MotionNotifyEvent{Root: root, Event: a, Child: b, RootX: 16, RootY: 16, EventX: 6, EventY: 6, SameScreen: true})

	d := dial(t, s, binary.BigEndian, nil)
	d.ok(&proto.GrabButtonRequest{GrabWindow: root, EventMask: proto.EventMaskButtonPress, PointerMode: proto.GrabModeSync, KeyboardMode: proto.GrabModeAsync,
		Button: 3, Modifiers: proto.ModMaskAny})
	c.fail(&proto.GrabButtonRequest{GrabWindow: root, PointerMode: proto.GrabModeAsync, KeyboardMode: proto.GrabModeAsync, Button: proto.ButtonIndexAny}, proto.BadAccess)
	c.fail(&proto.GrabButtonRequest{GrabWindow: root, EventMask: proto.EventMaskKeyPress, PointerMode: proto.GrabModeAsync, KeyboardMode: proto.GrabModeAsync, Button: 2}, proto.BadValue)

	s.Button(3, true)
	d.input(&proto.ButtonPressEvent{Detail: 3, Root: root, Event: root, Child: a, RootX: 16, RootY: 16, EventX: 16, EventY: 16, SameScreen: true})
	c.input(&proto.LeaveNotifyEvent{Detail: proto.NotifyDetailAncestor, Root: root, Event: b, RootX: 16, RootY: 16, EventX: 1, EventY: 1,
		State: proto.KeyButMaskButton3, Mode: proto.NotifyModeGrab, SameScreenFocus: 3})
	c.input(&proto.LeaveNotifyEvent{Detail: proto.NotifyDetailVirtual, Root: root, Event: a, Child: b, RootX: 16, RootY: 16, EventX: 6, EventY: 6,
		State: proto.KeyButMaskButton3, Mode: proto.NotifyModeGrab, SameScreenFocus: 3})
	c.quiet()

	var status proto.GrabPointerReply

	c.reply(&proto.GrabPointerRequest{GrabWindow: a, PointerMode: proto.GrabModeAsync, KeyboardMode: proto.GrabModeAsync}, &status)
	if status.Status != proto.GrabStatusAlreadyGrabbed {
		t.Fatalf("grab status %d", status.Status)
	}

	s.Motion(17, 16)
	d.quiet()

	three := uint16(proto.KeyButMaskButton3)

	d.ok(&proto.AllowEventsRequest{Mode: proto.AllowReplayPointer})
	c.input(&proto.EnterNotifyEvent{Detail: proto.NotifyDetailVirtual, Root: root, Event: a, Child: b, RootX: 17, RootY: 16, EventX: 7, EventY: 6,
		State: three, Mode: proto.NotifyModeUngrab, SameScreenFocus: 3})
	c.input(&proto.EnterNotifyEvent{Detail: proto.NotifyDetailAncestor, Root: root, Event: b, RootX: 17, RootY: 16, EventX: 2, EventY: 1,
		State: three, Mode: proto.NotifyModeUngrab, SameScreenFocus: 3})
	c.input(&proto.ButtonPressEvent{Detail: 3, Root: root, Event: a, Child: b, RootX: 16, RootY: 16, EventX: 6, EventY: 6, SameScreen: true})
	c.input(&proto.LeaveNotifyEvent{Detail: proto.NotifyDetailAncestor, Root: root, Event: b, RootX: 17, RootY: 16, EventX: 2, EventY: 1,
		State: three, Mode: proto.NotifyModeGrab, SameScreenFocus: 3})
	c.input(&proto.EnterNotifyEvent{Detail: proto.NotifyDetailInferior, Root: root, Event: a, RootX: 17, RootY: 16, EventX: 7, EventY: 6,
		State: three, Mode: proto.NotifyModeGrab, SameScreenFocus: 3})
	c.input(&proto.MotionNotifyEvent{Root: root, Event: a, Child: b, RootX: 17, RootY: 16, EventX: 7, EventY: 6, State: three, SameScreen: true})
	d.quiet()

	d.conn.Close()
	s.Button(3, false)
	c.input(&proto.ButtonReleaseEvent{Detail: 3, Root: root, Event: a, Child: b, RootX: 17, RootY: 16, EventX: 7, EventY: 6, State: three, SameScreen: true})

	var keyboard proto.GrabKeyboardReply

	c.reply(&proto.GrabKeyboardRequest{GrabWindow: a, PointerMode: proto.GrabModeAsync, KeyboardMode: proto.GrabModeAsync}, &keyboard)
	c.ok(&proto.WarpPointerRequest{DstWindow: root, DstX: 90, DstY: 90})
	c.sync()
	c.events = nil

	s.Key(38, true)
	c.input(&proto.KeyPressEvent{Detail: 38, Root: root, Event: a, RootX: 90, RootY: 90, EventX: 80, EventY: 80, SameScreen: true})

	var pointer proto.QueryPointerReply

	c.reply(&proto.QueryPointerRequest{Window: a}, &pointer)
	if pointer.RootX != 90 || pointer.WinX != 80 || pointer.Mask != 0 {
		t.Fatalf("pointer %+v", pointer)
	}
}

func TestGrabs(t *testing.T) {
	s := New(Config{Width: 100, Height: 100})
	c := dial(t, s, binary.LittleEndian, nil)
	d := dial(t, s, binary.BigEndian, nil)
	root := c.setup.Roots[0].Root

	a := c.window(root, 10, 10, 20, 20, proto.EventMaskKeyPress|proto.EventMaskKeyRelease|proto.EventMaskButtonPress|proto.EventMaskButtonRelease)
	c.ok(&proto.MapWindowRequest{Window: a})
	s.Motion(15, 15)
	c.quiet()

	at := func(ev proto.Event) proto.Event {
		switch ev := ev.(type) {
		case *proto.KeyPressEvent:
			ev.Root, ev.RootX, ev.RootY, ev.SameScreen = root, 15, 15, true
		case *proto.KeyReleaseEvent:
			ev.Root, ev.RootX, ev.RootY, ev.SameScreen = root, 15, 15, true
		case *proto.ButtonPressEvent:
			ev.Root, ev.RootX, ev.RootY, ev.SameScreen = root, 15, 15, true
		case *proto.ButtonReleaseEvent:
			ev.Root, ev.RootX, ev.RootY, ev.SameScreen = root, 15, 15, true
		}

		return ev
	}

	d.ok(&proto.GrabKeyRequest{GrabWindow: root, Modifiers: proto.ModMaskAny, Key: 38, PointerMode: proto.GrabModeAsync, KeyboardMode: proto.GrabModeSync})
	c.fail(&proto.GrabKeyRequest{GrabWindow: root, Key: 38, PointerMode: proto.GrabModeAsync, KeyboardMode: proto.GrabModeAsync}, proto.BadAccess)

	s.Key(38, true)
	d.input(at(&proto.KeyPressEvent{Detail: 38, Event: root, Child: a, EventX: 15, EventY: 15}))
	s.Key(39, true)
	d.quiet()
	c.quiet()

	d.ok(&proto.AllowEventsRequest{Mode: proto.AllowReplayKeyboard})
	c.input(at(&proto.KeyPressEvent{Detail: 38, Event: a, EventX: 5, EventY: 5}))
	c.input(at(&proto.KeyPressEvent{Detail: 39, Event: a, EventX: 5, EventY: 5}))
	d.quiet()

	s.Key(39, false)
	s.Key(38, false)
	c.input(at(&proto.KeyReleaseEvent{Detail: 39, Event: a, EventX: 5, EventY: 5}))
	c.input(at(&proto.KeyReleaseEvent{Detail: 38, Event: a, EventX: 5, EventY: 5}))

	s.Key(38, true)
	d.input(at(&proto.KeyPressEvent{Detail: 38, Event: root, Child: a, EventX: 15, EventY: 15}))
	d.ok(&proto.AllowEventsRequest{Mode: proto.AllowAsyncKeyboard})
	s.Key(38, false)
	d.input(at(&proto.KeyReleaseEvent{Detail: 38, Event: root, Child: a, EventX: 15, EventY: 15}))
	c.quiet()

	d.ok(&proto.UngrabKeyRequest{Key: 38, GrabWindow: root, Modifiers: proto.ModMaskAny})
	s.Key(38, true)
	c.input(at(&proto.KeyPressEvent{Detail: 38, Event: a, EventX: 5, EventY: 5}))
	s.Key(38, false)
	c.input(at(&proto.KeyReleaseEvent{Detail: 38, Event: a, EventX: 5, EventY: 5}))

	var pointer proto.GrabPointerReply

	var keyboard proto.GrabKeyboardReply

	hidden := c.window(root, 50, 50, 5, 5, 0)

	c.reply(&proto.GrabPointerRequest{GrabWindow: hidden, PointerMode: proto.GrabModeAsync, KeyboardMode: proto.GrabModeAsync}, &pointer)
	if pointer.Status != proto.GrabStatusNotViewable {
		t.Fatalf("pointer grab on an unmapped window: status %d", pointer.Status)
	}

	c.reply(&proto.GrabKeyboardRequest{GrabWindow: hidden, PointerMode: proto.GrabModeAsync, KeyboardMode: proto.GrabModeAsync}, &keyboard)
	if keyboard.Status != proto.GrabStatusNotViewable {
		t.Fatalf("keyboard grab on an unmapped window: status %d", keyboard.Status)
	}

	buttons := uint16(proto.EventMaskButtonPress | proto.EventMaskButtonRelease)

	d.reply(&proto.GrabPointerRequest{GrabWindow: root, EventMask: buttons, PointerMode: proto.GrabModeAsync, KeyboardMode: proto.GrabModeSync}, &pointer)
	if pointer.Status != proto.GrabStatusSuccess {
		t.Fatalf("pointer grab: status %d", pointer.Status)
	}

	c.reply(&proto.GrabKeyboardRequest{GrabWindow: a, PointerMode: proto.GrabModeAsync, KeyboardMode: proto.GrabModeAsync}, &keyboard)
	if keyboard.Status != proto.GrabStatusFrozen {
		t.Fatalf("keyboard grab while another client froze the keyboard: status %d", keyboard.Status)
	}

	d.ok(&proto.UngrabPointerRequest{})

	d.reply(&proto.GrabPointerRequest{GrabWindow: root, EventMask: buttons, PointerMode: proto.GrabModeSync, KeyboardMode: proto.GrabModeAsync}, &pointer)

	s.Button(1, true)
	s.Button(1, false)
	d.quiet()

	d.ok(&proto.AllowEventsRequest{Mode: proto.AllowSyncPointer})
	d.input(at(&proto.ButtonPressEvent{Detail: 1, Event: root, Child: a, EventX: 15, EventY: 15}))
	d.quiet()

	d.ok(&proto.AllowEventsRequest{Mode: proto.AllowSyncPointer})
	d.input(at(&proto.ButtonReleaseEvent{Detail: 1, Event: root, Child: a, EventX: 15, EventY: 15, State: proto.KeyButMaskButton1}))
	c.quiet()

	d.ok(&proto.UngrabPointerRequest{})

	d.reply(&proto.GrabKeyboardRequest{GrabWindow: root, PointerMode: proto.GrabModeSync, KeyboardMode: proto.GrabModeSync}, &keyboard)
	d.reply(&proto.GrabPointerRequest{GrabWindow: root, EventMask: buttons, PointerMode: proto.GrabModeSync, KeyboardMode: proto.GrabModeSync}, &pointer)

	if keyboard.Status != proto.GrabStatusSuccess || pointer.Status != proto.GrabStatusSuccess {
		t.Fatalf("grabs of both devices: %d, %d", keyboard.Status, pointer.Status)
	}

	s.Key(38, true)
	s.Button(1, true)
	s.Button(1, false)
	s.Key(38, false)
	d.quiet()

	d.ok(&proto.AllowEventsRequest{Mode: proto.AllowSyncBoth})
	d.input(at(&proto.KeyPressEvent{Detail: 38, Event: root, Child: a, EventX: 15, EventY: 15}))
	d.quiet()

	d.ok(&proto.AllowEventsRequest{Mode: proto.AllowSyncBoth})
	d.input(at(&proto.ButtonPressEvent{Detail: 1, Event: root, Child: a, EventX: 15, EventY: 15}))
	d.quiet()

	d.ok(&proto.AllowEventsRequest{Mode: proto.AllowAsyncBoth})
	d.input(at(&proto.ButtonReleaseEvent{Detail: 1, Event: root, Child: a, EventX: 15, EventY: 15, State: proto.KeyButMaskButton1}))
	d.input(at(&proto.KeyReleaseEvent{Detail: 38, Event: root, Child: a, EventX: 15, EventY: 15}))
	c.quiet()

	d.ok(&proto.UngrabKeyboardRequest{})
	d.ok(&proto.UngrabPointerRequest{})

	time.Sleep(5 * time.Millisecond)
	s.mu.Lock()
	now := s.now()
	s.mu.Unlock()

	d.reply(&proto.GrabPointerRequest{GrabWindow: root, PointerMode: proto.GrabModeAsync, KeyboardMode: proto.GrabModeAsync, Time: now + 60000}, &pointer)
	if pointer.Status != proto.GrabStatusInvalidTime {
		t.Fatalf("pointer grab with a time in the future: status %d", pointer.Status)
	}

	d.reply(&proto.GrabPointerRequest{GrabWindow: root, PointerMode: proto.GrabModeAsync, KeyboardMode: proto.GrabModeAsync}, &pointer)
	d.ok(&proto.UngrabPointerRequest{})

	d.reply(&proto.GrabPointerRequest{GrabWindow: root, PointerMode: proto.GrabModeAsync, KeyboardMode: proto.GrabModeAsync, Time: 1}, &pointer)
	if pointer.Status != proto.GrabStatusInvalidTime {
		t.Fatalf("pointer grab earlier than the last grab: status %d", pointer.Status)
	}

	d.reply(&proto.GrabKeyboardRequest{GrabWindow: root, PointerMode: proto.GrabModeAsync, KeyboardMode: proto.GrabModeAsync, Time: now + 60000}, &keyboard)
	if keyboard.Status != proto.GrabStatusInvalidTime {
		t.Fatalf("keyboard grab with a time in the future: status %d", keyboard.Status)
	}

	quietChild := c.window(a, 0, 0, 20, 20, 0)
	c.ok(&proto.ChangeWindowAttributesRequest{Window: quietChild, ValueMask: proto.CWDontPropagate, DoNotPropogateMask: proto.EventMaskButtonPress})
	c.ok(&proto.MapWindowRequest{Window: quietChild})
	c.quiet()

	s.Button(3, true)
	c.quiet()
	s.Button(3, false)
	c.input(at(&proto.ButtonReleaseEvent{Detail: 3, Event: a, Child: quietChild, EventX: 5, EventY: 5, State: proto.KeyButMaskButton3}))
	s.Key(40, true)
	c.input(at(&proto.KeyPressEvent{Detail: 40, Event: a, Child: quietChild, EventX: 5, EventY: 5}))
	s.Key(40, false)
	c.input(at(&proto.KeyReleaseEvent{Detail: 40, Event: a, Child: quietChild, EventX: 5, EventY: 5}))
	c.ok(&proto.DestroyWindowRequest{Window: quietChild})
	c.quiet()

	d.reply(&proto.GrabPointerRequest{GrabWindow: root, EventMask: buttons, PointerMode: proto.GrabModeSync, KeyboardMode: proto.GrabModeAsync}, &pointer)

	s.Button(2, true)
	d.quiet()
	d.conn.Close()
	time.Sleep(50 * time.Millisecond)

	c.input(at(&proto.ButtonPressEvent{Detail: 2, Event: a, EventX: 5, EventY: 5}))
	s.Button(2, false)
	c.input(at(&proto.ButtonReleaseEvent{Detail: 2, Event: a, EventX: 5, EventY: 5, State: proto.KeyButMaskButton2}))
}

func TestLimits(t *testing.T) {
	s := New(Config{Width: 100, Height: 100})
	c := dial(t, s, binary.LittleEndian, nil)
	root := proto.Drawable(c.setup.Roots[0].Root)
	start := time.Now()

	c.fail(&proto.OpenFontRequest{Fid: proto.Font(c.id()), Name: strings.Repeat("*?", 40) + "~"}, proto.BadName)
	c.fail(&proto.CreatePixmapRequest{Depth: 1, Pid: proto.Pixmap(c.id()), Drawable: root, Width: 65535, Height: 65535}, proto.BadAlloc)
	c.fail(&proto.CreatePixmapRequest{Depth: 24, Pid: proto.Pixmap(c.id()), Drawable: root, Width: 8193, Height: 8192}, proto.BadAlloc)

	for range 5 {
		id := proto.Pixmap(c.id())
		c.ok(&proto.CreatePixmapRequest{Depth: 24, Pid: id, Drawable: root, Width: 8192, Height: 8192})
		c.ok(&proto.FreePixmapRequest{Pixmap: id})
	}

	g := c.gc(root, proto.GCForeground|proto.GCBackground|proto.GCLineWidth|proto.GCCapStyle|proto.GCJoinStyle, proto.CreateGCRequest{
		Foreground: 0xffffffff, Background: 0xffabcdef, LineWidth: 65535, CapStyle: proto.CapStyleRound, JoinStyle: proto.JoinStyleRound})

	c.fail(&proto.PutImageRequest{Format: proto.ImageFormatZPixmap, Drawable: root, Gc: g, Width: 65535, Height: 65535, Depth: 24}, proto.BadLength)
	c.ok(&proto.CopyAreaRequest{SrcDrawable: root, DstDrawable: root, Gc: g, Width: 65535, Height: 65535})
	c.ok(&proto.CopyPlaneRequest{SrcDrawable: root, DstDrawable: root, Gc: g, DstX: 50, Width: 65535, Height: 65535, BitPlane: 1})
	c.ok(&proto.PutImageRequest{Format: proto.ImageFormatXYBitmap, Drawable: root, Gc: g, Width: 8, Height: 1, Depth: 1, Data: []byte{0x0f, 0, 0, 0}})

	s.Frame(func(pix []uint32, width, height int, damage image.Rectangle) {
		if pix[0] != 0xffffff || pix[7] != 0xabcdef || pix[60] != 0xabcdef {
			t.Fatalf("bitmap colors on the screen: %08x %08x %08x", pix[0], pix[7], pix[60])
		}
	})
	c.ok(&proto.PolySegmentRequest{Drawable: root, Gc: g, Segments: []proto.Segment{{X1: -32768, Y1: -32768, X2: 32767, Y2: 32767}}})
	c.ok(&proto.PolyFillArcRequest{Drawable: root, Gc: g, Arcs: []proto.Arc{{X: -30000, Y: -30000, Width: 65535, Height: 65535, Angle2: 360 * 64}}})
	c.ok(&proto.PolyArcRequest{Drawable: root, Gc: g, Arcs: []proto.Arc{{X: -30000, Y: -30000, Width: 65535, Height: 65535, Angle2: 90 * 64}}})

	c.ok(&proto.ChangeGCRequest{Gc: g, ValueMask: proto.GCLineWidth})

	segments := make([]proto.Segment, 5000)
	for i := range segments {
		segments[i] = proto.Segment{X1: -32768, Y1: int16(i), X2: 32767, Y2: int16(-i)}
	}

	c.ok(&proto.PolySegmentRequest{Drawable: root, Gc: g, Segments: segments})

	points := make([]proto.Point, 2000)
	for i := range points {
		points[i] = proto.Point{X: int16(i % 2), Y: 32767}
	}

	c.ok(&proto.FillPolyRequest{Drawable: root, Gc: g, CoordinateMode: proto.CoordModePrevious, Points: points})

	s.Frame(func(pix []uint32, width, height int, damage image.Rectangle) {
		for i, v := range pix {
			if v&^0xffffff != 0 {
				t.Fatalf("pixel %d of the screen is %08x", i, v)
			}
		}
	})

	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("the requests took %v", d)
	}

	for range 300 {
		local, remote := net.Pipe()
		done := make(chan struct{})

		go func() {
			s.Serve(remote)
			close(done)
		}()

		local.Write([]byte{'l', 0, 11, 0, 0, 0, 0, 0, 0, 0, 0, 0})
		local.Close()
		<-done
	}
}

func TestReview(t *testing.T) {
	s := New(Config{Width: 100, Height: 100})
	c := dial(t, s, binary.LittleEndian, nil)
	root := c.setup.Roots[0].Root

	pm := proto.Drawable(c.id())
	c.ok(&proto.CreatePixmapRequest{Depth: 24, Pid: proto.Pixmap(pm), Drawable: proto.Drawable(root), Width: 41, Height: 11})

	g := c.gc(pm, proto.GCForeground, proto.CreateGCRequest{Foreground: 1})
	c.ok(&proto.PolyFillArcRequest{Drawable: pm, Gc: g, Arcs: []proto.Arc{{Width: 40, Height: 10, Angle2: 45 * 64}}})

	if in, out := c.pixels(pm, 32, 3, 1, 1)[0], c.pixels(pm, 26, 1, 1, 1)[0]; in != 1 || out != 0 {
		t.Fatalf("slice of an ellipse: (32,3)=%d (26,1)=%d", in, out)
	}

	w := proto.Window(c.id())
	c.ok(&proto.CreateWindowRequest{Wid: w, Parent: root, X: 10, Y: 10, Width: 10, Height: 10, BorderWidth: 2,
		ValueMask: proto.CWBorderPixel | proto.CWEventMask, BorderPixel: 0x222222, EventMask: proto.EventMaskExposure | proto.EventMaskVisibilityChange})
	c.ok(&proto.MapWindowRequest{Window: w})
	c.event(&proto.VisibilityNotifyEvent{Window: w, State: proto.VisibilityUnobscured})
	c.event(&proto.ExposeEvent{Window: w, Width: 10, Height: 10})

	c.ok(&proto.ChangeWindowAttributesRequest{Window: w, ValueMask: proto.CWBorderPixel, BorderPixel: 0x333333})
	if got := c.pixels(proto.Drawable(root), 11, 11, 1, 1)[0]; got != 0x333333 {
		t.Fatalf("border is %06x after it was changed", got)
	}

	child := c.window(w, -5, 0, 8, 8, proto.EventMaskVisibilityChange)
	c.ok(&proto.MapWindowRequest{Window: child})
	c.event(&proto.VisibilityNotifyEvent{Window: child, State: proto.VisibilityUnobscured})

	source := proto.Pixmap(c.id())
	c.ok(&proto.CreatePixmapRequest{Depth: 1, Pid: source, Drawable: proto.Drawable(root), Width: 8, Height: 8})

	mask := proto.Pixmap(c.id())
	c.ok(&proto.CreatePixmapRequest{Depth: 1, Pid: mask, Drawable: proto.Drawable(root), Width: 8, Height: 4})

	c.fail(&proto.CreateCursorRequest{Cid: proto.Cursor(c.id()), Source: source, Mask: mask}, proto.BadMatch)
	c.fail(&proto.CreateCursorRequest{Cid: proto.Cursor(c.id()), Source: proto.Pixmap(pm)}, proto.BadMatch)
	c.fail(&proto.CreateCursorRequest{Cid: proto.Cursor(c.id()), Source: source, X: 9}, proto.BadMatch)
	c.ok(&proto.CreateCursorRequest{Cid: proto.Cursor(c.id()), Source: source, X: 8, Y: 8})

	var info proto.ListFontsWithInfoReply

	c.reply(&proto.ListFontsWithInfoRequest{MaxNames: 10, Pattern: "5x8"}, &info)
	if info.Name != "5x8" || info.RepliesHint != 0 || info.FontAscent != 7 {
		t.Fatalf("font info %+v", info)
	}

	if last := c.answer(); last[1] != 0 {
		t.Fatalf("no terminating reply: % x", last)
	}

	all := uint32(proto.EventMaskPointerMotion | proto.EventMaskButtonPress | proto.EventMaskButtonRelease)
	c.selectInput(w, all)
	s.Motion(15, 15)
	c.input(&proto.MotionNotifyEvent{Root: root, Event: w, RootX: 15, RootY: 15, EventX: 3, EventY: 3, SameScreen: true})

	d := dial(t, s, binary.LittleEndian, nil)
	d.ok(&proto.GrabButtonRequest{GrabWindow: root, EventMask: proto.EventMaskButtonRelease, PointerMode: proto.GrabModeSync, KeyboardMode: proto.GrabModeAsync,
		Button: 2, Modifiers: proto.ModMaskAny})

	s.Button(2, true)
	d.input(&proto.ButtonPressEvent{Detail: 2, Root: root, Event: root, Child: w, RootX: 15, RootY: 15, EventX: 15, EventY: 15, SameScreen: true})

	var mapping proto.SetPointerMappingReply

	d.reply(&proto.SetPointerMappingRequest{Map: []uint8{1, 3, 2, 4, 5, 6, 7, 8, 9}}, &mapping)
	if mapping.Status != proto.MappingStatusBusy {
		t.Fatalf("pointer mapping changed under a held button: %d", mapping.Status)
	}

	s.Motion(16, 15)
	s.Motion(17, 15)
	s.Button(2, false)
	d.quiet()

	var pointer proto.QueryPointerReply

	d.reply(&proto.QueryPointerRequest{Window: root}, &pointer)
	if pointer.RootX != 17 || pointer.Mask != 0 {
		t.Fatalf("pointer while frozen: %+v", pointer)
	}

	d.ok(&proto.AllowEventsRequest{Mode: proto.AllowAsyncKeyboard})
	d.quiet()

	d.ok(&proto.AllowEventsRequest{Mode: proto.AllowAsyncPointer})
	d.input(&proto.ButtonReleaseEvent{Detail: 2, Root: root, Event: root, Child: w, RootX: 17, RootY: 15, EventX: 17, EventY: 15,
		State: proto.KeyButMaskButton2, SameScreen: true})

	c.sync()
	c.events = nil

	s.Motion(18, 15)
	c.input(&proto.MotionNotifyEvent{Root: root, Event: w, RootX: 18, RootY: 15, EventX: 6, EventY: 3, SameScreen: true})

	d.ok(&proto.UngrabButtonRequest{GrabWindow: root, Button: 2, Modifiers: proto.ModMaskShift})
	s.Key(50, true)
	s.Button(2, true)
	c.input(&proto.ButtonPressEvent{Detail: 2, Root: root, Event: w, RootX: 18, RootY: 15, EventX: 6, EventY: 3, State: proto.KeyButMaskShift, SameScreen: true})
	d.quiet()
}

func TestOutput(t *testing.T) {
	s := New(Config{Width: 100, Height: 100})
	c := dial(t, s, binary.LittleEndian, nil)
	root := c.setup.Roots[0].Root

	drain := func() bool {
		select {
		case <-s.Updates():
			return true
		default:
			return false
		}
	}

	damage := func() image.Rectangle {
		var r image.Rectangle
		s.Frame(func(pix []uint32, width, height int, damage image.Rectangle) { r = damage })

		return r
	}

	c.sync()
	drain()
	damage()

	arrow := s.Cursor()
	if arrow.Width != 10 || arrow.Height != 16 || arrow.HotX != 1 || arrow.HotY != 1 || arrow.Pix[0] != 0xffffffff || arrow.Pix[arrow.Width+1] != 0xff000000 {
		t.Fatalf("default cursor %dx%d hot %d,%d: %08x", arrow.Width, arrow.Height, arrow.HotX, arrow.HotY, arrow.Pix[:12])
	}

	w := c.window(root, 20, 30, 10, 10, 0)
	c.ok(&proto.ChangeWindowAttributesRequest{Window: w, ValueMask: proto.CWBackPixel, BackgroundPixel: 0x123456})
	c.ok(&proto.MapWindowRequest{Window: w})
	c.sync()

	if !drain() {
		t.Fatal("no update after a window was mapped")
	}

	if got := damage(); got != image.Rect(20, 30, 30, 40) {
		t.Fatalf("damage %v", got)
	}

	if got := damage(); !got.Empty() {
		t.Fatalf("damage %v after it was read", got)
	}

	c.sync()

	if drain() {
		t.Fatal("an update without a change")
	}

	fonts := proto.Font(c.id())
	c.ok(&proto.OpenFontRequest{Fid: fonts, Name: "cursor"})

	cross := proto.Cursor(c.id())
	c.ok(&proto.CreateGlyphCursorRequest{Cid: cross, SourceFont: fonts, MaskFont: fonts, SourceChar: 34, MaskChar: 35, ForeRed: 0xffff})
	c.ok(&proto.ChangeWindowAttributesRequest{Window: w, ValueMask: proto.CWCursor, Cursor: cross})
	c.sync()

	if drain() || s.Cursor() != arrow {
		t.Fatal("the cursor changed with the pointer outside the window")
	}

	s.Motion(25, 35)

	shape := s.Cursor()
	if !drain() || shape == arrow || !slices.Contains(shape.Pix, 0xffff0000) {
		t.Fatal("the window's cursor is not shown")
	}

	if x, y := s.Pointer(); x != 25 || y != 35 {
		t.Fatalf("pointer at %d,%d", x, y)
	}

	c.ok(&proto.RecolorCursorRequest{Cursor: cross, ForeGreen: 0xffff})
	c.sync()

	if recolored := s.Cursor(); !drain() || recolored == shape || !slices.Contains(recolored.Pix, 0xff00ff00) {
		t.Fatal("the cursor was not recolored")
	}

	s.Motion(50, 50)

	if !drain() || s.Cursor() != arrow {
		t.Fatal("the default cursor did not come back")
	}

	before := s.Windows()
	extra := c.window(root, 0, 0, 10, 10, 0)
	c.ok(&proto.MapWindowRequest{Window: extra})
	c.ok(&proto.MapWindowRequest{Window: c.window(extra, 0, 0, 5, 5, 0)})
	c.sync()

	if got := s.Windows(); got != before+1 {
		t.Fatalf("%d windows after one more was mapped on %d", got, before)
	}

	c.ok(&proto.UnmapWindowRequest{Window: extra})
	c.sync()

	if got := s.Windows(); got != before || !drain() {
		t.Fatalf("%d windows after it was unmapped again, %d before", got, before)
	}
}

func TestShape(t *testing.T) {
	s := New(Config{Width: 20, Height: 20})
	c := dial(t, s, binary.BigEndian, nil)
	root := c.setup.Roots[0].Root
	colors := map[uint32]byte{0: '.', 0x111111: 'a', 0xffffff: '#'}

	var ext proto.QueryExtensionReply

	c.reply(&proto.QueryExtensionRequest{Name: "SHAPE"}, &ext)
	if !ext.Present || ext.MajorOpcode != proto.ShapeMajorOpcode || ext.FirstEvent != proto.ShapeFirstEvent {
		t.Fatalf("extension %+v", ext)
	}

	var version proto.ShapeQueryVersionReply

	c.reply(&proto.ShapeQueryVersionRequest{}, &version)
	if version.MajorVersion != 1 || version.MinorVersion != 1 {
		t.Fatalf("version %+v", version)
	}

	w := proto.Window(c.id())
	c.ok(&proto.CreateWindowRequest{Wid: w, Parent: root, X: 1, Y: 1, Width: 6, Height: 4, BorderWidth: 1,
		ValueMask: proto.CWBackPixel | proto.CWBorderPixel, BackgroundPixel: 0x111111, BorderPixel: 0xffffff})
	c.ok(&proto.MapWindowRequest{Window: w})
	c.ok(&proto.ShapeSelectInputRequest{DestinationWindow: w, Enable: true})

	c.ok(&proto.ShapeRectanglesRequest{Operation: proto.ShapeSOSet, DestinationKind: proto.ShapeSKBounding, DestinationWindow: w,
		Rectangles: []proto.Rectangle{{X: -1, Y: -1, Width: 4, Height: 3}, {X: 2, Y: 1, Width: 3, Height: 2}}})
	c.input(&proto.ShapeNotifyEvent{ShapeKind: proto.ShapeSKBounding, AffectedWindow: w, ExtentsX: -1, ExtentsY: -1, ExtentsWidth: 6, ExtentsHeight: 4, Shaped: true})

	same(t, "shaped", c.picture(proto.Drawable(root), 0, 0, 10, 8, colors), ""+
		"..........\n"+
		".####.....\n"+
		".#aaa.....\n"+
		".#aaaaa...\n"+
		"....aaa...\n"+
		"..........\n"+
		"..........\n"+
		"..........")

	var pointer proto.QueryPointerReply

	s.Motion(6, 2)
	c.reply(&proto.QueryPointerRequest{Window: root}, &pointer)

	if pointer.Child != proto.WindowNone {
		t.Fatal("the pointer is in the window outside its shape")
	}

	s.Motion(6, 4)
	c.reply(&proto.QueryPointerRequest{Window: root}, &pointer)

	if pointer.Child != w {
		t.Fatal("the pointer is not in the window inside its shape")
	}

	c.ok(&proto.ShapeRectanglesRequest{Operation: proto.ShapeSOSet, DestinationKind: proto.ShapeSKInput, DestinationWindow: w})
	c.input(&proto.ShapeNotifyEvent{ShapeKind: proto.ShapeSKInput, AffectedWindow: w, Shaped: true})
	c.reply(&proto.QueryPointerRequest{Window: root}, &pointer)

	if pointer.Child != proto.WindowNone {
		t.Fatal("the pointer is in a window with an empty input shape")
	}

	var extents proto.ShapeQueryExtentsReply

	c.reply(&proto.ShapeQueryExtentsRequest{DestinationWindow: w}, &extents)
	if !extents.BoundingShaped || extents.ClipShaped || extents.BoundingShapeExtentsWidth != 6 || extents.ClipShapeExtentsWidth != 6 || extents.ClipShapeExtentsX != 0 {
		t.Fatalf("extents %+v", extents)
	}

	var rects proto.ShapeGetRectanglesReply

	c.reply(&proto.ShapeGetRectanglesRequest{Window: w, SourceKind: proto.ShapeSKBounding}, &rects)
	if !reflect.DeepEqual(rects.Rectangles, []proto.Rectangle{{X: -1, Y: -1, Width: 4, Height: 2}, {X: -1, Y: 1, Width: 6, Height: 1}, {X: 2, Y: 2, Width: 3, Height: 1}}) {
		t.Fatalf("rectangles %+v", rects.Rectangles)
	}

	mask := proto.Pixmap(c.id())
	c.ok(&proto.CreatePixmapRequest{Depth: 24, Pid: mask, Drawable: proto.Drawable(root), Width: 4, Height: 4})
	c.fail(&proto.ShapeMaskRequest{Operation: proto.ShapeSOSet, DestinationKind: proto.ShapeSKBounding, DestinationWindow: w, SourceBitmap: mask}, proto.BadMatch)
	c.fail(&proto.ShapeMaskRequest{Operation: 9, DestinationKind: proto.ShapeSKBounding, DestinationWindow: w}, proto.BadValue)

	c.ok(&proto.ShapeMaskRequest{Operation: proto.ShapeSOSet, DestinationKind: proto.ShapeSKBounding, DestinationWindow: w})
	c.input(&proto.ShapeNotifyEvent{ShapeKind: proto.ShapeSKBounding, AffectedWindow: w, ExtentsX: -1, ExtentsY: -1, ExtentsWidth: 8, ExtentsHeight: 6})

	same(t, "unshaped", c.picture(proto.Drawable(root), 0, 0, 10, 8, colors), ""+
		"..........\n"+
		".########.\n"+
		".#aaaaaa#.\n"+
		".#aaaaaa#.\n"+
		".#aaaaaa#.\n"+
		".#aaaaaa#.\n"+
		".########.\n"+
		"..........")

	var ids proto.XCMiscGetXIDRangeReply

	c.reply(&proto.XCMiscGetXIDRangeRequest{}, &ids)
	if ids.StartId != uint32(mask)+1 || ids.Count != c.setup.ResourceIdMask-(uint32(mask)&c.setup.ResourceIdMask) {
		t.Fatalf("free ids %+v after %x", ids, mask)
	}

	var list proto.XCMiscGetXIDListReply

	c.reply(&proto.XCMiscGetXIDListRequest{Count: 3}, &list)
	if len(list.Ids) != 3 || list.Ids[0] != c.setup.ResourceIdBase || slices.Contains(list.Ids, uint32(w)) {
		t.Fatalf("id list %x", list.Ids)
	}

	c.send(&proto.ShapeOffsetRequest{DestinationWindow: w})
	c.conn.Write([]byte{proto.ShapeMajorOpcode, 99, 0, 1})
	c.seq++

	if p := c.answer(); p[0] != 0 || p[1] != proto.BadRequest || p[10] != proto.ShapeMajorOpcode || c.order.Uint16(p[8:]) != 99 {
		t.Fatalf("unknown minor opcode: % x", p)
	}
}

func TestRender(t *testing.T) {
	s := New(Config{Width: 20, Height: 20})
	c := dial(t, s, binary.BigEndian, nil)
	root := proto.Drawable(c.setup.Roots[0].Root)
	fx := func(v float64) proto.RenderFixed { return proto.RenderFixed(v * 65536) }

	var ext proto.QueryExtensionReply

	c.reply(&proto.QueryExtensionRequest{Name: "RENDER"}, &ext)
	if !ext.Present || ext.MajorOpcode != proto.RenderMajorOpcode || ext.FirstError != proto.RenderFirstError {
		t.Fatalf("extension %+v", ext)
	}

	var version proto.RenderQueryVersionReply

	c.reply(&proto.RenderQueryVersionRequest{ClientMinorVersion: 11}, &version)
	if version.MajorVersion != 0 || version.MinorVersion != 11 {
		t.Fatalf("version %+v", version)
	}

	var formats proto.RenderQueryPictFormatsReply

	c.reply(&proto.RenderQueryPictFormatsRequest{}, &formats)

	format := map[uint8]proto.RenderPictformat{}
	for _, f := range formats.Formats {
		format[f.Depth] = f.Id
	}

	if len(format) != 5 || formats.Screens[0].Depths[0].Visuals[0].Format != format[24] || formats.Screens[0].Depths[0].Visuals[0].Visual != c.setup.Roots[0].RootVisual {
		t.Fatalf("formats %+v", formats)
	}

	surface := func(depth uint8, width, height uint16) (proto.Drawable, proto.RenderPicture) {
		pm, pic := proto.Pixmap(c.id()), proto.RenderPicture(c.id())
		c.ok(&proto.CreatePixmapRequest{Depth: depth, Pid: pm, Drawable: root, Width: width, Height: height})
		c.ok(&proto.RenderCreatePictureRequest{Pid: pic, Drawable: proto.Drawable(pm), Format: format[depth]})

		return proto.Drawable(pm), pic
	}

	solid := func(color proto.RenderColor) proto.RenderPicture {
		pic := proto.RenderPicture(c.id())
		c.ok(&proto.RenderCreateSolidFillRequest{Picture: pic, Color: color})

		return pic
	}

	alphas := func(d proto.Drawable, width, height uint16) []byte {
		var reply proto.GetImageReply

		c.reply(&proto.GetImageRequest{Format: proto.ImageFormatZPixmap, Drawable: d, Width: width, Height: height, PlaneMask: ^uint32(0)}, &reply)

		var out []byte

		for y := range int(height) {
			out = append(out, reply.Data[y*pad(int(width)):][:width]...)
		}

		return out
	}

	check := func(what string, got, want []uint32) {
		t.Helper()

		if !slices.Equal(got, want) {
			t.Fatalf("%s:\n got %08x\nwant %08x", what, got, want)
		}
	}

	white := solid(proto.RenderColor{Red: 0xffff, Green: 0xffff, Blue: 0xffff, Alpha: 0xffff})
	clear := proto.RenderColor{}

	argb, argbPic := surface(32, 4, 2)
	c.ok(&proto.RenderFillRectanglesRequest{Op: proto.RenderPictOpSrc, Dst: argbPic, Color: proto.RenderColor{Red: 0x8000, Alpha: 0x8000},
		Rects: []proto.Rectangle{{X: 1, Width: 2, Height: 1}}})
	check("fill", c.pixels(argb, 0, 0, 4, 2), []uint32{0, 0x80800000, 0x80800000, 0, 0, 0, 0, 0})

	w := proto.Window(c.id())
	c.ok(&proto.CreateWindowRequest{Wid: w, Parent: proto.Window(root), Width: 6, Height: 4, ValueMask: proto.CWBackPixel, BackgroundPixel: 0xffffff})
	c.ok(&proto.MapWindowRequest{Window: w})

	winPic := proto.RenderPicture(c.id())
	c.fail(&proto.RenderCreatePictureRequest{Pid: winPic, Drawable: proto.Drawable(w), Format: format[32]}, proto.BadMatch)
	c.fail(&proto.RenderCreatePictureRequest{Pid: winPic, Drawable: proto.Drawable(w), Format: 7}, proto.RenderBadPictFormat)
	c.ok(&proto.RenderCreatePictureRequest{Pid: winPic, Drawable: proto.Drawable(w), Format: format[24]})
	c.ok(&proto.RenderCompositeRequest{Op: proto.RenderPictOpOver, Src: argbPic, Dst: winPic, DstX: 1, DstY: 1, Width: 4, Height: 2})
	check("over", c.pixels(root, 0, 0, 6, 3), []uint32{
		0xffffff, 0xffffff, 0xffffff, 0xffffff, 0xffffff, 0xffffff,
		0xffffff, 0xffffff, 0xff7f7f, 0xff7f7f, 0xffffff, 0xffffff,
		0xffffff, 0xffffff, 0xffffff, 0xffffff, 0xffffff, 0xffffff,
	})

	c.fail(&proto.RenderCompositeRequest{Op: 14, Src: argbPic, Dst: winPic, Width: 1, Height: 1}, proto.RenderBadPictOp)
	c.fail(&proto.RenderCompositeRequest{Op: proto.RenderPictOpOver, Src: 12345, Dst: winPic, Width: 1, Height: 1}, proto.RenderBadPicture)
	c.fail(&proto.RenderCompositeRequest{Op: proto.RenderPictOpOver, Src: argbPic, Dst: white, Width: 1, Height: 1}, proto.BadMatch)

	a8, a8Pic := surface(8, 4, 4)
	c.ok(&proto.RenderTrapezoidsRequest{Op: proto.RenderPictOpSrc, Src: white, Dst: a8Pic, MaskFormat: format[8], Traps: []proto.RenderTrapezoid{{
		Top: fx(1), Bottom: fx(2.5),
		Left:  proto.RenderLinefix{P1: proto.RenderPointfix{X: fx(1.5), Y: fx(0)}, P2: proto.RenderPointfix{X: fx(1.5), Y: fx(4)}},
		Right: proto.RenderLinefix{P1: proto.RenderPointfix{X: fx(3), Y: fx(0)}, P2: proto.RenderPointfix{X: fx(3), Y: fx(4)}},
	}}})

	if got, want := alphas(a8, 4, 4), []byte{0, 0, 0, 0, 0, 128, 255, 0, 0, 64, 128, 0, 0, 0, 0, 0}; !slices.Equal(got, want) {
		t.Fatalf("trapezoid:\n got %v\nwant %v", got, want)
	}

	c.ok(&proto.RenderFillRectanglesRequest{Op: proto.RenderPictOpAdd, Dst: a8Pic, Color: proto.RenderColor{Alpha: 0x8000}, Rects: []proto.Rectangle{{X: 1, Y: 2, Width: 2, Height: 1}}})

	if got, want := alphas(a8, 4, 4)[8:12], []byte{0, 192, 255, 0}; !slices.Equal(got, want) {
		t.Fatalf("add: got %v, want %v", got, want)
	}

	c.ok(&proto.RenderFillRectanglesRequest{Op: proto.RenderPictOpSrc, Dst: argbPic, Color: clear, Rects: []proto.Rectangle{{Width: 4, Height: 2}}})
	c.ok(&proto.RenderCompositeRequest{Op: proto.RenderPictOpOver, Src: solid(proto.RenderColor{Blue: 0xffff, Alpha: 0xffff}), Mask: a8Pic, Dst: argbPic, MaskY: 1, Width: 4, Height: 2})
	check("masked", c.pixels(argb, 0, 0, 4, 2), []uint32{0, 0x80000080, 0xff0000ff, 0, 0, 0xc00000c0, 0xff0000ff, 0})

	set := proto.RenderGlyphset(c.id())
	c.ok(&proto.RenderCreateGlyphSetRequest{Gsid: set, Format: format[8]})
	c.ok(&proto.RenderAddGlyphsRequest{Glyphset: set, Glyphids: []uint32{65}, Glyphs: []proto.RenderGlyphinfo{{Width: 2, Height: 2, Y: 2, XOff: 2}},
		Data: []byte{255, 128, 0, 0, 0, 255, 0, 0}})

	text := []byte{2, 0, 0, 0, 0, 0, 0, 2, 65, 65, 0, 0}
	c.ok(&proto.RenderFillRectanglesRequest{Op: proto.RenderPictOpSrc, Dst: argbPic, Color: clear, Rects: []proto.Rectangle{{Width: 4, Height: 2}}})
	c.ok(&proto.RenderCompositeGlyphs8Request{Op: proto.RenderPictOpOver, Src: white, Dst: argbPic, Glyphset: set, Glyphcmds: text})
	check("glyphs", c.pixels(argb, 0, 0, 4, 2), []uint32{0xffffffff, 0x80808080, 0xffffffff, 0x80808080, 0, 0xffffffff, 0, 0xffffffff})

	c.ok(&proto.RenderFillRectanglesRequest{Op: proto.RenderPictOpSrc, Dst: argbPic, Color: clear, Rects: []proto.Rectangle{{Width: 4, Height: 2}}})
	c.ok(&proto.RenderSetPictureClipRectanglesRequest{Picture: argbPic, Rectangles: []proto.Rectangle{{X: 1, Width: 2, Height: 2}}})
	c.ok(&proto.RenderCompositeGlyphs8Request{Op: proto.RenderPictOpOver, Src: white, Dst: argbPic, MaskFormat: format[8], Glyphset: set, Glyphcmds: text})
	c.ok(&proto.RenderChangePictureRequest{Picture: argbPic, ValueMask: proto.RenderCPClipMask})
	check("clipped glyphs", c.pixels(argb, 0, 0, 4, 2), []uint32{0, 0x80808080, 0xffffffff, 0, 0, 0xffffffff, 0, 0})

	c.fail(&proto.RenderCompositeGlyphs8Request{Op: proto.RenderPictOpOver, Src: white, Dst: argbPic, Glyphset: set, Glyphcmds: []byte{1, 0, 0, 0, 0, 0, 0, 0, 66, 0, 0, 0}}, proto.RenderBadGlyph)
	c.ok(&proto.RenderFreeGlyphsRequest{Glyphset: set, Glyphs: []proto.RenderGlyph{65}})
	c.fail(&proto.RenderFreeGlyphsRequest{Glyphset: set, Glyphs: []proto.RenderGlyph{65}}, proto.RenderBadGlyph)
	c.ok(&proto.RenderFreeGlyphSetRequest{Glyphset: set})
	c.fail(&proto.RenderFreeGlyphSetRequest{Glyphset: set}, proto.RenderBadGlyphSet)

	rgb, rgbPic := surface(24, 4, 1)
	ramp := proto.RenderPicture(c.id())
	stops := []proto.RenderColor{{Alpha: 0xffff}, {Red: 0xffff, Green: 0xffff, Blue: 0xffff, Alpha: 0xffff}}
	c.fail(&proto.RenderCreateLinearGradientRequest{Picture: ramp, P2: proto.RenderPointfix{X: fx(4)}, Stops: []proto.RenderFixed{fx(1), fx(0)}, Colors: stops}, proto.BadValue)
	c.ok(&proto.RenderCreateLinearGradientRequest{Picture: ramp, P2: proto.RenderPointfix{X: fx(4)}, Stops: []proto.RenderFixed{fx(0), fx(1)}, Colors: stops})
	c.ok(&proto.RenderCompositeRequest{Op: proto.RenderPictOpSrc, Src: ramp, Dst: rgbPic, Width: 4, Height: 1})
	check("gradient", c.pixels(rgb, 0, 0, 4, 1), []uint32{0x202020, 0x606060, 0x9f9f9f, 0xdfdfdf})

	_, smallPic := surface(24, 2, 1)
	c.ok(&proto.RenderFillRectanglesRequest{Op: proto.RenderPictOpSrc, Dst: smallPic, Color: proto.RenderColor{Red: 0xffff, Alpha: 0xffff}, Rects: []proto.Rectangle{{Width: 1, Height: 1}}})
	c.ok(&proto.RenderFillRectanglesRequest{Op: proto.RenderPictOpSrc, Dst: smallPic, Color: proto.RenderColor{Green: 0xffff, Alpha: 0xffff}, Rects: []proto.Rectangle{{X: 1, Width: 1, Height: 1}}})
	c.ok(&proto.RenderSetPictureTransformRequest{Picture: smallPic, Transform: proto.RenderTransform{Matrix11: fx(0.5), Matrix22: fx(1), Matrix33: fx(1)}})
	c.ok(&proto.RenderCompositeRequest{Op: proto.RenderPictOpSrc, Src: smallPic, Dst: rgbPic, Width: 4, Height: 1})
	check("scaled", c.pixels(rgb, 0, 0, 4, 1), []uint32{0xff0000, 0xff0000, 0x00ff00, 0x00ff00})

	c.ok(&proto.RenderSetPictureTransformRequest{Picture: smallPic, Transform: proto.RenderTransform{Matrix11: fx(1), Matrix22: fx(1), Matrix33: fx(1)}})
	c.ok(&proto.RenderChangePictureRequest{Picture: smallPic, ValueMask: proto.RenderCPRepeat, Repeat: proto.RenderRepeatReflect})
	c.ok(&proto.RenderCompositeRequest{Op: proto.RenderPictOpSrc, Src: smallPic, Dst: rgbPic, SrcX: -1, Width: 4, Height: 1})
	check("reflected", c.pixels(rgb, 0, 0, 4, 1), []uint32{0xff0000, 0xff0000, 0x00ff00, 0x00ff00})
	c.fail(&proto.RenderSetPictureFilterRequest{Picture: smallPic, Filter: "sharpest"}, proto.BadName)
	c.ok(&proto.RenderSetPictureFilterRequest{Picture: smallPic, Filter: "good"})

	c.ok(&proto.RenderCompositeRequest{Op: proto.RenderPictOpSrc, Src: rgbPic, Dst: rgbPic, DstX: 1, Width: 3, Height: 1})
	check("overlapping", c.pixels(rgb, 0, 0, 4, 1), []uint32{0xff0000, 0xff0000, 0xff0000, 0x00ff00})

	c.ok(&proto.FreePixmapRequest{Pixmap: proto.Pixmap(rgb)})
	c.ok(&proto.RenderCompositeRequest{Op: proto.RenderPictOpSrc, Src: rgbPic, Dst: winPic, Width: 4, Height: 1})
	check("freed pixmap", c.pixels(root, 0, 0, 4, 1), []uint32{0xff0000, 0xff0000, 0xff0000, 0x00ff00})
	c.ok(&proto.RenderFreePictureRequest{Picture: rgbPic})
	c.fail(&proto.RenderFreePictureRequest{Picture: rgbPic}, proto.RenderBadPicture)

	pointer := proto.Cursor(c.id())
	c.fail(&proto.RenderCreateCursorRequest{Cid: pointer, Source: argbPic, X: 5}, proto.BadMatch)
	c.ok(&proto.RenderCompositeRequest{Op: proto.RenderPictOpSrc, Src: solid(proto.RenderColor{Red: 0x8000, Alpha: 0x8000}), Dst: argbPic, Width: 4, Height: 2})
	c.ok(&proto.RenderCreateCursorRequest{Cid: pointer, Source: argbPic, X: 3, Y: 1})
	c.ok(&proto.ChangeWindowAttributesRequest{Window: w, ValueMask: proto.CWCursor, Cursor: pointer})
	s.Motion(2, 2)
	c.sync()

	if cu := s.Cursor(); cu.Width != 4 || cu.Height != 2 || cu.HotX != 3 || cu.HotY != 1 || cu.Pix[0] != 0x80800000 {
		t.Fatalf("cursor %+v", cu)
	}

	c.ok(&proto.RenderCompositeRequest{Op: proto.RenderPictOpSrc, Src: solid(proto.RenderColor{Blue: 0xffff, Alpha: 0xffff}), Dst: argbPic, Width: 4, Height: 2})

	second, spinner, nested := proto.Cursor(c.id()), proto.Cursor(c.id()), proto.Cursor(c.id())
	c.ok(&proto.RenderCreateCursorRequest{Cid: second, Source: argbPic})
	c.fail(&proto.RenderCreateAnimCursorRequest{Cid: spinner}, proto.BadValue)
	c.ok(&proto.RenderCreateAnimCursorRequest{Cid: spinner, Cursors: []proto.RenderAnimcursorelt{{Cursor: pointer, Delay: 20}, {Cursor: second, Delay: 20}}})
	c.fail(&proto.RenderCreateAnimCursorRequest{Cid: nested, Cursors: []proto.RenderAnimcursorelt{{Cursor: spinner, Delay: 20}}}, proto.BadMatch)
	c.ok(&proto.FreeCursorRequest{Cursor: second})
	c.ok(&proto.ChangeWindowAttributesRequest{Window: w, ValueMask: proto.CWCursor, Cursor: spinner})
	c.sync()

	seen := map[uint32]int{}
	for range s.Updates() {
		cu := s.Cursor()
		if seen[cu.Pix[0]]++; len(seen) == 2 && seen[0x80800000] > 1 {
			break
		}
	}

	if seen[0xff0000ff] == 0 || len(seen) != 2 {
		t.Fatalf("animated cursor frames %x", seen)
	}

	var (
		fixes proto.XFixesQueryVersionReply
		shape proto.XFixesGetCursorImageReply
	)

	c.reply(&proto.XFixesQueryVersionRequest{ClientMajorVersion: 5}, &fixes)
	c.reply(&proto.XFixesGetCursorImageRequest{}, &shape)
	if shape.Width != 4 || shape.Height != 2 || seen[shape.CursorImage[0]] == 0 {
		t.Fatalf("GetCursorImage %+v", shape)
	}

	c.ok(&proto.ChangeWindowAttributesRequest{Window: w, ValueMask: proto.CWCursor, Cursor: pointer})
	c.sync()

	if cu := s.Cursor(); cu.Pix[0] != 0x80800000 || s.anim.timer != nil {
		t.Fatalf("cursor after the animation %+v", cu)
	}

	c.ok(&proto.DestroyWindowRequest{Window: w})
	c.fail(&proto.RenderFreePictureRequest{Picture: winPic}, proto.RenderBadPicture)
}

func TestOperators(t *testing.T) {
	for _, tc := range []struct {
		op      uint8
		s, d, r uint32
	}{
		{proto.RenderPictOpClear, 0xff112233, 0xff445566, 0},
		{proto.RenderPictOpOver, 0x80800000, 0xffffffff, 0xffff7f7f},
		{proto.RenderPictOpOverReverse, 0xffffffff, 0x80800000, 0xffff7f7f},
		{proto.RenderPictOpIn, 0xffffffff, 0x80000000, 0x80808080},
		{proto.RenderPictOpOut, 0xffffffff, 0x80000000, 0x7f7f7f7f},
		{proto.RenderPictOpAtop, 0xff0000ff, 0x80800000, 0x80000080},
		{proto.RenderPictOpXor, 0xff0000ff, 0xffff0000, 0},
		{proto.RenderPictOpAdd, 0x80808080, 0xc0c0c0c0, 0xffffffff},
		{proto.RenderPictOpSaturate, 0xffffffff, 0x80000000, 0xff7f7f7f},
		{proto.RenderPictOpDisjointOver, 0x40404040, 0x40000000, 0x80404040},
		{proto.RenderPictOpConjointOver, 0x40404040, 0x80000000, 0x80404040},
		{proto.RenderPictOpMultiply, 0xff808080, 0xff808080, 0xff404040},
		{proto.RenderPictOpScreen, 0xff808080, 0xff808080, 0xffc0c0c0},
		{proto.RenderPictOpDifference, 0xffff0000, 0xff800000, 0xff7f0000},
		{proto.RenderPictOpHSLLuminosity, 0xffffffff, 0xffff0000, 0xffffffff},
		{proto.RenderPictOpHSLColor, 0xffff0000, 0xff808080, 0xffff4a4a},
	} {
		if got := operate(tc.op, tc.s, tc.s>>24*0x01010101, tc.d); got != tc.r {
			t.Errorf("operator %d: %08x on %08x gives %08x, want %08x", tc.op, tc.s, tc.d, got, tc.r)
		}
	}
}

func TestFixes(t *testing.T) {
	s := New(Config{Width: 20, Height: 20})
	c := dial(t, s, binary.BigEndian, nil)
	root := c.setup.Roots[0].Root

	c.fail(&proto.XFixesCreateRegionRequest{Region: proto.XFixesRegion(c.id())}, proto.BadRequest)

	var version proto.XFixesQueryVersionReply

	c.reply(&proto.XFixesQueryVersionRequest{ClientMajorVersion: 6}, &version)
	if version.MajorVersion != 4 || version.MinorVersion != 0 {
		t.Fatalf("version %+v", version)
	}

	c.fail(&proto.XFixesDeletePointerBarrierRequest{Barrier: 1}, proto.BadRequest)

	region := func(rects ...proto.Rectangle) proto.XFixesRegion {
		id := proto.XFixesRegion(c.id())
		c.ok(&proto.XFixesCreateRegionRequest{Region: id, Rectangles: rects})

		return id
	}

	fetch := func(what string, id proto.XFixesRegion, extents proto.Rectangle, want ...proto.Rectangle) {
		t.Helper()

		var reply proto.XFixesFetchRegionReply

		c.reply(&proto.XFixesFetchRegionRequest{Region: id}, &reply)
		if reply.Extents != extents || !slices.Equal(reply.Rectangles, want) {
			t.Fatalf("%s: extents %+v, rectangles %+v", what, reply.Extents, reply.Rectangles)
		}
	}

	a := region(proto.Rectangle{Width: 4, Height: 4})
	b := region(proto.Rectangle{X: 2, Y: 2, Width: 4, Height: 4})
	out := region()

	c.ok(&proto.XFixesUnionRegionRequest{Source1: a, Source2: b, Destination: out})
	fetch("union", out, proto.Rectangle{Width: 6, Height: 6},
		proto.Rectangle{Width: 4, Height: 2}, proto.Rectangle{Y: 2, Width: 6, Height: 2}, proto.Rectangle{X: 2, Y: 4, Width: 4, Height: 2})
	c.ok(&proto.XFixesIntersectRegionRequest{Source1: a, Source2: b, Destination: out})
	fetch("intersection", out, proto.Rectangle{X: 2, Y: 2, Width: 2, Height: 2}, proto.Rectangle{X: 2, Y: 2, Width: 2, Height: 2})
	c.ok(&proto.XFixesSubtractRegionRequest{Source1: a, Source2: b, Destination: out})
	fetch("difference", out, proto.Rectangle{Width: 4, Height: 4}, proto.Rectangle{Width: 4, Height: 2}, proto.Rectangle{Y: 2, Width: 2, Height: 2})
	c.ok(&proto.XFixesRegionExtentsRequest{Source: out, Destination: out})
	fetch("extents", out, proto.Rectangle{Width: 4, Height: 4}, proto.Rectangle{Width: 4, Height: 4})
	c.ok(&proto.XFixesInvertRegionRequest{Source: b, Bounds: proto.Rectangle{Width: 6, Height: 3}, Destination: out})
	fetch("inverse", out, proto.Rectangle{Width: 6, Height: 3}, proto.Rectangle{Width: 6, Height: 2}, proto.Rectangle{Y: 2, Width: 2, Height: 1})
	c.ok(&proto.XFixesCopyRegionRequest{Source: a, Destination: out})
	c.ok(&proto.XFixesTranslateRegionRequest{Region: out, Dx: 3, Dy: -1})
	c.ok(&proto.XFixesExpandRegionRequest{Source: out, Destination: out, Left: 1, Right: 2, Bottom: 1})
	fetch("expanded", out, proto.Rectangle{X: 2, Y: -1, Width: 7, Height: 5}, proto.Rectangle{X: 2, Y: -1, Width: 7, Height: 5})
	c.ok(&proto.XFixesSetRegionRequest{Region: out})
	fetch("empty", out, proto.Rectangle{})
	c.fail(&proto.XFixesFetchRegionRequest{Region: 77}, proto.XFixesBadRegion)

	w := proto.Window(c.id())
	c.ok(&proto.CreateWindowRequest{Wid: w, Parent: root, Width: 8, Height: 6, ValueMask: proto.CWBackPixel, BackgroundPixel: 0x111111})
	c.ok(&proto.MapWindowRequest{Window: w})

	gc := c.gc(proto.Drawable(w), proto.GCForeground, proto.CreateGCRequest{Foreground: 0xffffff})
	c.fail(&proto.XFixesCreateRegionFromGCRequest{Region: proto.XFixesRegion(c.id()), Gc: gc}, proto.BadImplementation)
	c.ok(&proto.XFixesSetGCClipRegionRequest{Gc: gc, Region: b, XOrigin: -1})
	c.ok(&proto.PolyFillRectangleRequest{Drawable: proto.Drawable(w), Gc: gc, Rectangles: []proto.Rectangle{{Width: 8, Height: 6}}})

	colors := map[uint32]byte{0: '.', 0x111111: 'a', 0xffffff: '#'}

	same(t, "clipped by a region", c.picture(proto.Drawable(root), 0, 0, 9, 7, colors), ""+
		"aaaaaaaa.\n"+
		"aaaaaaaa.\n"+
		"a####aaa.\n"+
		"a####aaa.\n"+
		"a####aaa.\n"+
		"a####aaa.\n"+
		".........")

	fromGC := proto.XFixesRegion(c.id())
	c.ok(&proto.XFixesCreateRegionFromGCRequest{Region: fromGC, Gc: gc})
	fetch("from a GC", fromGC, proto.Rectangle{X: 2, Y: 2, Width: 4, Height: 4}, proto.Rectangle{X: 2, Y: 2, Width: 4, Height: 4})
	c.ok(&proto.XFixesDestroyRegionRequest{Region: fromGC})
	c.fail(&proto.XFixesDestroyRegionRequest{Region: fromGC}, proto.XFixesBadRegion)

	c.ok(&proto.XFixesSetWindowShapeRegionRequest{Dest: w, DestKind: proto.ShapeSKBounding, XOffset: 1, Region: a})

	fromWindow := proto.XFixesRegion(c.id())
	c.ok(&proto.XFixesCreateRegionFromWindowRequest{Region: fromWindow, Window: w, Kind: proto.ShapeSKBounding})
	fetch("from a window", fromWindow, proto.Rectangle{X: 1, Width: 4, Height: 4}, proto.Rectangle{X: 1, Width: 4, Height: 4})

	same(t, "shaped by a region", c.picture(proto.Drawable(root), 0, 0, 9, 5, colors), ""+
		".aaaa....\n"+
		".aaaa....\n"+
		".####....\n"+
		".####....\n"+
		".........")

	c.ok(&proto.XFixesSetWindowShapeRegionRequest{Dest: w, DestKind: proto.ShapeSKBounding})

	other := dial(t, s, binary.LittleEndian, nil)
	owner := other.window(root, 10, 10, 2, 2, 0)

	c.ok(&proto.XFixesSelectSelectionInputRequest{Window: w, Selection: proto.AtomPRIMARY, EventMask: 7})
	c.ok(&proto.XFixesSelectSelectionInputRequest{Window: w, Selection: proto.AtomSECONDARY, EventMask: proto.XFixesSelectionEventMaskSelectionClientClose})
	other.ok(&proto.SetSelectionOwnerRequest{Owner: owner, Selection: proto.AtomPRIMARY})
	c.input(&proto.XFixesSelectionNotifyEvent{Subtype: proto.XFixesSelectionEventSetSelectionOwner, Window: w, Owner: owner, Selection: proto.AtomPRIMARY})
	other.ok(&proto.SetSelectionOwnerRequest{Owner: owner, Selection: proto.AtomSECONDARY})

	second := other.window(root, 12, 12, 2, 2, 0)
	other.ok(&proto.SetSelectionOwnerRequest{Owner: second, Selection: proto.AtomPRIMARY})
	c.input(&proto.XFixesSelectionNotifyEvent{Subtype: proto.XFixesSelectionEventSetSelectionOwner, Window: w, Owner: second, Selection: proto.AtomPRIMARY})
	other.ok(&proto.DestroyWindowRequest{Window: second})
	c.input(&proto.XFixesSelectionNotifyEvent{Subtype: proto.XFixesSelectionEventSelectionWindowDestroy, Window: w, Owner: second, Selection: proto.AtomPRIMARY})

	kept := c.window(root, 14, 14, 2, 2, 0)
	holder := other.window(root, 16, 16, 3, 3, 0)
	other.ok(&proto.MapWindowRequest{Window: holder})
	c.ok(&proto.MapWindowRequest{Window: kept})
	other.ok(&proto.ReparentWindowRequest{Window: kept, Parent: holder})
	other.fail(&proto.XFixesChangeSaveSetRequest{Window: kept}, proto.BadRequest)
	other.reply(&proto.XFixesQueryVersionRequest{ClientMajorVersion: 1}, &version)

	if version.MajorVersion != 1 {
		t.Fatalf("version %+v", version)
	}

	other.fail(&proto.XFixesCreateRegionRequest{Region: proto.XFixesRegion(other.id())}, proto.BadRequest)
	other.ok(&proto.XFixesChangeSaveSetRequest{Mode: proto.XFixesSaveSetModeInsert, Target: proto.XFixesSaveSetTargetRoot, Map: proto.XFixesSaveSetMappingUnmap, Window: kept})
	other.conn.Close()
	time.Sleep(50 * time.Millisecond)

	c.input(&proto.XFixesSelectionNotifyEvent{Subtype: proto.XFixesSelectionEventSelectionClientClose, Window: w, Owner: owner, Selection: proto.AtomSECONDARY})

	var tree proto.QueryTreeReply

	c.reply(&proto.QueryTreeRequest{Window: kept}, &tree)

	var attrs proto.GetWindowAttributesReply

	c.reply(&proto.GetWindowAttributesRequest{Window: kept}, &attrs)

	if tree.Parent != root || attrs.MapState != proto.MapStateUnmapped {
		t.Fatalf("saved window: parent %x, map state %d", tree.Parent, attrs.MapState)
	}

	source := proto.Pixmap(c.id())
	c.ok(&proto.CreatePixmapRequest{Depth: 1, Pid: source, Drawable: proto.Drawable(root), Width: 2, Height: 1})

	hand, cross := proto.Cursor(c.id()), proto.Cursor(c.id())
	c.ok(&proto.CreateCursorRequest{Cid: hand, Source: source, ForeRed: 0xffff, X: 1})
	c.ok(&proto.CreateCursorRequest{Cid: cross, Source: source, BackBlue: 0xffff})
	c.ok(&proto.XFixesSetCursorNameRequest{Cursor: hand, Name: "hand"})

	var name proto.XFixesGetCursorNameReply

	c.reply(&proto.XFixesGetCursorNameRequest{Cursor: hand}, &name)
	if name.Name != "hand" || name.Atom != c.atom("hand") {
		t.Fatalf("cursor name %+v", name)
	}

	s.Motion(19, 19)
	c.ok(&proto.XFixesSelectCursorInputRequest{Window: w, EventMask: proto.XFixesCursorNotifyMaskDisplayCursor})
	c.ok(&proto.ChangeWindowAttributesRequest{Window: w, ValueMask: proto.CWCursor, Cursor: hand})
	s.Motion(3, 3)
	c.sync()

	var image proto.XFixesGetCursorImageAndNameReply

	c.reply(&proto.XFixesGetCursorImageAndNameRequest{}, &image)
	if image.X != 3 || image.Y != 3 || image.Width != 2 || image.Height != 1 || image.Xhot != 1 || image.Name != "hand" ||
		!slices.Equal(image.CursorImage, []uint32{0xff000000, 0xff000000}) {
		t.Fatalf("cursor image %+v", image)
	}

	c.input(&proto.XFixesCursorNotifyEvent{Window: w, CursorSerial: image.CursorSerial, Name: name.Atom})
	c.ok(&proto.XFixesChangeCursorByNameRequest{Src: cross, Name: "hand"})

	var plain proto.XFixesGetCursorImageReply

	c.reply(&proto.XFixesGetCursorImageRequest{}, &plain)
	if plain.Xhot != 0 || plain.CursorSerial == image.CursorSerial || !slices.Equal(plain.CursorImage, []uint32{0xff0000ff, 0xff0000ff}) {
		t.Fatalf("changed cursor image %+v", plain)
	}

	c.input(&proto.XFixesCursorNotifyEvent{Window: w, CursorSerial: plain.CursorSerial, Name: name.Atom})
	c.fail(&proto.XFixesShowCursorRequest{Window: root}, proto.BadMatch)
	c.ok(&proto.XFixesHideCursorRequest{Window: root})

	if cu := s.Cursor(); cu.Width != 0 || len(cu.Pix) != 0 {
		t.Fatalf("a hidden cursor has an image: %+v", cu)
	}

	c.ok(&proto.XFixesShowCursorRequest{Window: root})

	if cu := s.Cursor(); cu.Width != 2 {
		t.Fatalf("a shown cursor has no image: %+v", cu)
	}
}

func TestResizeSync(t *testing.T) {
	s := New(Config{Width: 400, Height: 300, WindowManager: true})
	c := dial(t, s, binary.LittleEndian, nil)
	root := c.setup.Roots[0].Root

	longs := func(values ...uint32) []byte {
		data := make([]byte, 4*len(values))
		for i, v := range values {
			c.order.PutUint32(data[i*4:], v)
		}

		return data
	}

	width := func(w proto.Window) uint16 {
		t.Helper()

		var reply proto.GetGeometryReply

		c.reply(&proto.GetGeometryRequest{Drawable: proto.Drawable(w)}, &reply)

		return reply.Width
	}

	counter := proto.SyncCounter(c.id())
	c.ok(&proto.SyncCreateCounterRequest{Id: counter, InitialValue: proto.SyncInt64{Lo: 7}})

	w := c.window(root, 0, 0, 100, 50, 0)
	c.ok(&proto.ChangePropertyRequest{Window: w, Property: c.atom("WM_PROTOCOLS"), Type: proto.AtomATOM, Format: 32, DataLen: 1,
		Data: longs(uint32(c.atom("_NET_WM_SYNC_REQUEST")))})
	c.ok(&proto.ChangePropertyRequest{Window: w, Property: c.atom("_NET_WM_SYNC_REQUEST_COUNTER"), Type: proto.AtomCARDINAL, Format: 32, DataLen: 1,
		Data: longs(uint32(counter))})
	c.ok(&proto.MapWindowRequest{Window: w})
	c.sync()
	c.events = nil

	x, y := wmCascade+2*wmBorder+100-1, wmCascade+wmTitle+wmBorder+50-1

	s.Motion(x, y)
	s.Button(1, true)
	s.Motion(x+10, y)
	c.sync()

	if len(c.events) != 1 || c.events[0][0] != proto.EvClientMessage|0x80 || proto.Atom(c.order.Uint32(c.events[0][8:])) != c.atom("WM_PROTOCOLS") ||
		proto.Atom(c.order.Uint32(c.events[0][12:])) != c.atom("_NET_WM_SYNC_REQUEST") || c.order.Uint32(c.events[0][20:]) != 8 || c.order.Uint32(c.events[0][24:]) != 0 {
		t.Fatalf("after the first resize step: % x", c.events)
	}

	c.events = nil

	if got := width(w); got != 110 {
		t.Fatalf("width %d after the first resize step", got)
	}

	s.Motion(x+20, y)
	s.Motion(x+30, y)

	if got := width(w); got != 110 {
		t.Fatalf("width %d while the client has not drawn", got)
	}

	c.ok(&proto.SyncSetCounterRequest{Counter: counter, Value: proto.SyncInt64{Lo: 8}})

	if got := width(w); got != 130 {
		t.Fatalf("width %d after the client drew", got)
	}

	if len(c.events) != 1 || c.order.Uint32(c.events[0][20:]) != 9 {
		t.Fatalf("after the second resize step: % x", c.events)
	}

	c.events = nil

	s.Motion(x+40, y)
	s.Button(1, false)

	if got := width(w); got != 140 {
		t.Fatalf("width %d after the button was released without an answer", got)
	}

	c.ok(&proto.DestroyWindowRequest{Window: w})
	c.ok(&proto.SyncDestroyCounterRequest{Counter: counter})
	c.sync()

	s.mu.Lock()
	alarms := 0

	for _, r := range s.res {
		if _, ok := r.(*syncAlarm); ok {
			alarms++
		}
	}
	s.mu.Unlock()

	if alarms != 0 {
		t.Fatalf("%d alarms left after the window went", alarms)
	}
}

func TestIconify(t *testing.T) {
	s := New(Config{Width: 400, Height: 300, WindowManager: true})
	c := dial(t, s, binary.LittleEndian, nil)
	root := c.setup.Roots[0].Root

	state := func(w proto.Window) (uint32, uint8, bool) {
		t.Helper()

		var prop proto.GetPropertyReply

		var attr proto.GetWindowAttributesReply

		c.reply(&proto.GetPropertyRequest{Window: w, Property: c.atom("WM_STATE"), Type: proto.AtomAny, LongLength: 2}, &prop)
		c.reply(&proto.GetWindowAttributesRequest{Window: w}, &attr)

		value := uint32(0)
		if len(prop.Value) >= 4 {
			value = c.order.Uint32(prop.Value)
		}

		c.reply(&proto.GetPropertyRequest{Window: w, Property: c.atom("_NET_WM_STATE"), Type: proto.AtomAny, LongLength: 8}, &prop)

		hidden := false
		for i := 0; i+4 <= len(prop.Value); i += 4 {
			hidden = hidden || proto.Atom(c.order.Uint32(prop.Value[i:])) == c.atom("_NET_WM_STATE_HIDDEN")
		}

		return value, attr.MapState, hidden
	}

	expect := func(what string, w proto.Window, value uint32, mapped uint8, hidden bool) {
		t.Helper()

		if v, m, h := state(w); v != value || m != mapped || h != hidden {
			t.Fatalf("%s: WM_STATE %d, map state %d, hidden %v", what, v, m, h)
		}
	}

	click := func(x, y int) {
		s.Motion(x, y)
		s.Button(1, true)
		s.Button(1, false)
	}

	w := c.window(root, 0, 0, 100, 50, proto.EventMaskStructureNotify)
	c.ok(&proto.MapWindowRequest{Window: w})
	expect("managed", w, 1, proto.MapStateViewable, false)
	c.events = nil

	button := wmCascade + 100 + 2*wmBorder - wmBorder - wmButton - 2 - 2*(wmButton+2) + wmButton/2
	icon := 300 - wmTitle - wmIconGap + wmTitle/2

	click(button, wmCascade+wmTitle/2)
	c.event(&proto.UnmapNotifyEvent{Event: w, Window: w})
	expect("after the minimise button", w, 3, proto.MapStateUnmapped, true)

	click(wmIconGap+10, icon)
	expect("after a click on the icon", w, 1, proto.MapStateViewable, false)

	change := &proto.ClientMessageEvent{Format: 32, Window: w, Type: c.atom("WM_CHANGE_STATE")}
	c.order.PutUint32(change.Data[:], 3)

	out := proto.NewWriter(c.order)
	change.Encode(out, 0)

	q := &proto.SendEventRequest{Destination: root, EventMask: proto.EventMaskSubstructureRedirect | proto.EventMaskSubstructureNotify}
	copy(q.Event[:], out.B)
	c.ok(q)
	expect("after WM_CHANGE_STATE", w, 3, proto.MapStateUnmapped, true)

	c.ok(&proto.MapWindowRequest{Window: w})
	expect("after the client mapped its window", w, 1, proto.MapStateViewable, false)

	other := c.window(root, 0, 0, 80, 40, 0)
	c.ok(&proto.MapWindowRequest{Window: other})
	c.ok(q)
	expect("iconic again", w, 3, proto.MapStateUnmapped, true)

	var focus proto.GetInputFocusReply

	c.reply(&proto.GetInputFocusRequest{}, &focus)

	if focus.Focus != other {
		t.Fatalf("focus %#x after the focused window was iconified, want %#x", focus.Focus, other)
	}

	gone := proto.NewWriter(c.order)
	(&proto.UnmapNotifyEvent{Event: root, Window: w}).Encode(gone, 0)
	copy(q.Event[:], gone.B)
	c.ok(q)

	var tree proto.QueryTreeReply

	var prop proto.GetPropertyReply

	c.reply(&proto.QueryTreeRequest{Window: w}, &tree)
	c.reply(&proto.GetPropertyRequest{Window: w, Property: c.atom("WM_STATE"), Type: proto.AtomAny, LongLength: 2}, &prop)

	if tree.Parent != root || len(prop.Value) != 0 {
		t.Fatalf("withdrawn from the iconic state: parent %#x, WM_STATE % x", tree.Parent, prop.Value)
	}

	s.mu.Lock()
	icons := len(s.wm.icons)
	s.mu.Unlock()

	if icons != 0 {
		t.Fatalf("%d icons left", icons)
	}
}

func TestWindowManager(t *testing.T) {
	s := New(Config{Width: 400, Height: 300, WindowManager: true})
	c := dial(t, s, binary.BigEndian, nil)
	root := c.setup.Roots[0].Root

	longs := func(values ...uint32) []byte {
		data := make([]byte, 4*len(values))
		for i, v := range values {
			c.order.PutUint32(data[i*4:], v)
		}

		return data
	}

	parent := func(w proto.Window) proto.Window {
		t.Helper()

		var tree proto.QueryTreeReply

		c.reply(&proto.QueryTreeRequest{Window: w}, &tree)

		return tree.Parent
	}

	at := func(w proto.Window) (int16, int16) {
		t.Helper()

		var reply proto.TranslateCoordinatesReply

		c.reply(&proto.TranslateCoordinatesRequest{SrcWindow: w, DstWindow: root}, &reply)

		return reply.DstX, reply.DstY
	}

	size := func(w proto.Window) (uint16, uint16) {
		t.Helper()

		var reply proto.GetGeometryReply

		c.reply(&proto.GetGeometryRequest{Drawable: proto.Drawable(w)}, &reply)

		return reply.Width, reply.Height
	}

	message := func(w proto.Window, kind string, values ...uint32) {
		t.Helper()

		ev := &proto.ClientMessageEvent{Format: 32, Window: w, Type: c.atom(kind)}
		copy(ev.Data[:], longs(values...))

		out := proto.NewWriter(c.order)
		ev.Encode(out, 0)

		q := &proto.SendEventRequest{Destination: root, EventMask: proto.EventMaskSubstructureRedirect | proto.EventMaskSubstructureNotify}
		copy(q.Event[:], out.B)
		c.ok(q)
	}

	var check proto.GetPropertyReply

	c.reply(&proto.GetPropertyRequest{Window: root, Property: c.atom("_NET_SUPPORTING_WM_CHECK"), Type: proto.AtomWINDOW, LongLength: 1}, &check)
	if check.Format != 32 || len(check.Value) != 4 {
		t.Fatalf("_NET_SUPPORTING_WM_CHECK %+v", check)
	}

	w := c.window(root, 0, 0, 100, 50, proto.EventMaskButtonPress)
	c.ok(&proto.ChangePropertyRequest{Window: w, Property: c.atom("WM_PROTOCOLS"), Type: proto.AtomATOM, Format: 32, DataLen: 1, Data: longs(uint32(c.atom("WM_DELETE_WINDOW")))})
	c.ok(&proto.ChangePropertyRequest{Window: w, Property: proto.AtomWMNAME, Type: proto.AtomSTRING, Format: 8, DataLen: 5, Data: []byte("title")})
	c.ok(&proto.MapWindowRequest{Window: w})

	frame := parent(w)
	if frame == root || parent(frame) != root {
		t.Fatalf("the window was not framed: parent %x", frame)
	}

	if x, y := at(w); x != wmCascade+wmBorder || y != wmCascade+wmTitle {
		t.Fatalf("client at %d,%d", x, y)
	}

	if got := c.pixels(proto.Drawable(root), wmCascade+1, wmCascade+1, 1, 1); got[0] != wmActive {
		t.Fatalf("title pixel %06x", got[0])
	}

	c.ok(&proto.ChangePropertyRequest{Window: w, Property: c.atom("_NET_WM_NAME"), Type: c.atom("UTF8_STRING"), Format: 8, DataLen: 3, Data: []byte{0xe2, 0x80, 0x94}})

	rows := map[int]int{}

	for i, px := range c.pixels(proto.Drawable(root), wmCascade, wmCascade, 16, wmTitle) {
		if px == wmText {
			rows[i/16]++
		}
	}

	if len(rows) != 1 {
		t.Fatalf("a dash in the title covers rows %v", rows)
	}

	c.ok(&proto.DeletePropertyRequest{Window: w, Property: c.atom("_NET_WM_NAME")})

	var extents proto.GetPropertyReply

	c.reply(&proto.GetPropertyRequest{Window: w, Property: c.atom("_NET_FRAME_EXTENTS"), Type: proto.AtomCARDINAL, LongLength: 4}, &extents)
	if !bytes.Equal(extents.Value, longs(wmBorder, wmBorder, wmTitle, wmBorder)) {
		t.Fatalf("frame extents % x", extents.Value)
	}

	other := c.window(root, 0, 0, 40, 40, 0)
	c.ok(&proto.MapWindowRequest{Window: other})

	var focus proto.GetInputFocusReply

	c.reply(&proto.GetInputFocusRequest{}, &focus)
	if focus.Focus != other {
		t.Fatalf("focus %x, want the new window %x", focus.Focus, other)
	}

	s.Motion(120, 60)
	s.Button(1, true)
	c.input(&proto.ButtonPressEvent{Detail: 1, Root: root, Event: w, RootX: 120, RootY: 60, EventX: 120 - wmCascade - wmBorder, EventY: 60 - wmCascade - wmTitle, SameScreen: true})
	s.Button(1, false)
	c.reply(&proto.GetInputFocusRequest{}, &focus)

	if focus.Focus != w {
		t.Fatalf("focus %x after a click, want %x", focus.Focus, w)
	}

	s.Motion(wmCascade+30, wmCascade+8)
	s.Button(1, true)
	s.Motion(wmCascade+80, wmCascade+58)
	s.Motion(wmCascade+130, wmCascade+108)
	s.Button(1, false)

	if x, y := at(w); x != wmCascade+wmBorder+100 || y != wmCascade+wmTitle+100 {
		t.Fatalf("client at %d,%d after a move", x, y)
	}

	plain := s.Cursor()

	s.Motion(wmCascade+100+2*wmBorder+100-1, wmCascade+100+wmTitle+wmBorder+50-1)
	c.sync()

	corner := s.Cursor()
	if corner == plain {
		t.Fatal("no resize cursor on the frame corner")
	}

	s.Button(1, true)
	s.Motion(wmCascade+100+2*wmBorder+100-1+20, wmCascade+100+wmTitle+wmBorder+50-1+10)
	s.Button(1, false)

	if width, height := size(w); width != 120 || height != 60 {
		t.Fatalf("client %dx%d after a resize by the corner", width, height)
	}

	s.Motion(wmCascade+100+wmBorder+60, wmCascade+100+wmTitle+30)
	c.sync()

	if s.Cursor() == corner {
		t.Fatal("the resize cursor stays over the client")
	}

	c.ok(&proto.ConfigureWindowRequest{Window: w, ValueMask: proto.ConfigWindowWidth | proto.ConfigWindowHeight, Width: 140, Height: 70})

	if width, height := size(frame); width != 140+2*wmBorder || height != 70+wmTitle+wmBorder {
		t.Fatalf("frame %dx%d", width, height)
	}

	message(w, "_NET_WM_STATE", 1, uint32(c.atom("_NET_WM_STATE_FULLSCREEN")))

	x, y := at(w)
	if width, height := size(w); x != 0 || y != 0 || width != 400 || height != 300 {
		t.Fatalf("fullscreen client %dx%d at %d,%d", width, height, x, y)
	}

	message(w, "_NET_WM_STATE", 0, uint32(c.atom("_NET_WM_STATE_FULLSCREEN")))

	x, y = at(w)
	if width, height := size(w); x != wmCascade+wmBorder+100 || y != wmCascade+wmTitle+100 || width != 140 || height != 70 {
		t.Fatalf("restored client %dx%d at %d,%d", width, height, x, y)
	}

	c.sync()
	c.events = nil

	s.Motion(wmCascade+100+140+2*wmBorder-wmBorder-wmButton/2-2, wmCascade+100+wmTitle/2)
	s.Button(1, true)
	s.Button(1, false)
	c.sync()

	if len(c.events) != 1 || c.events[0][0] != proto.EvClientMessage|0x80 || proto.Atom(c.order.Uint32(c.events[0][8:])) != c.atom("WM_PROTOCOLS") ||
		proto.Atom(c.order.Uint32(c.events[0][12:])) != c.atom("WM_DELETE_WINDOW") {
		t.Fatalf("after a click on the close button: % x", c.events)
	}

	c.events = nil

	manager := dial(t, s, binary.LittleEndian, nil)
	manager.ok(&proto.ChangeWindowAttributesRequest{Window: root, ValueMask: proto.CWEventMask, EventMask: proto.EventMaskSubstructureRedirect})

	if parent(w) != root || parent(other) != root {
		t.Fatal("the windows are still framed while another window manager runs")
	}

	if x, y := at(w); x != wmCascade+wmBorder+100 || y != wmCascade+wmTitle+100 {
		t.Fatalf("client at %d,%d after the frames went", x, y)
	}

	manager.ok(&proto.ChangeWindowAttributesRequest{Window: root, ValueMask: proto.CWEventMask})

	if parent(w) == root {
		t.Fatal("the window is not framed again after the other window manager let go")
	}

	manager.ok(&proto.ChangeWindowAttributesRequest{Window: root, ValueMask: proto.CWEventMask, EventMask: proto.EventMaskSubstructureRedirect})

	if parent(w) != root {
		t.Fatal("the window is still framed after the other window manager came back")
	}

	var owner proto.GetSelectionOwnerReply

	manager.reply(&proto.GetSelectionOwnerRequest{Selection: manager.atom("WM_S0")}, &owner)

	if owner.Owner != proto.WindowNone {
		t.Fatalf("WM_S0 still owned by %#x after the window manager stood down", owner.Owner)
	}

	manager.ok(&proto.ChangeWindowAttributesRequest{Window: root, ValueMask: proto.CWEventMask})
	manager.reply(&proto.GetSelectionOwnerRequest{Selection: manager.atom("WM_S0")}, &owner)

	if owner.Owner == proto.WindowNone || parent(w) == root {
		t.Fatal("the window manager does not own WM_S0 while it runs")
	}

	replacing := manager.window(root, -5, -5, 1, 1, 0)
	manager.ok(&proto.SetSelectionOwnerRequest{Owner: replacing, Selection: manager.atom("WM_S0")})
	manager.fail(&proto.GetWindowAttributesRequest{Window: owner.Owner}, proto.BadWindow)

	if parent(w) != root {
		t.Fatal("the window is still framed after WM_S0 was taken")
	}

	manager.ok(&proto.ChangeWindowAttributesRequest{Window: root, ValueMask: proto.CWEventMask, EventMask: proto.EventMaskSubstructureRedirect})

	destroy := proto.NewWriter(c.order)
	(&proto.DestroyNotifyEvent{Event: root, Window: w}).Encode(destroy, 0)

	forged := &proto.SendEventRequest{Destination: root, EventMask: proto.EventMaskSubstructureNotify}
	copy(forged.Event[:], destroy.B)

	manager.conn.Close()
	time.Sleep(50 * time.Millisecond)
	c.ok(forged)

	if parent(w) == root {
		t.Fatal("the window is not framed again after the other window manager left")
	}

	c.ok(&proto.UnmapWindowRequest{Window: w})

	if parent(w) != root {
		t.Fatal("a withdrawn window is still framed")
	}

	c.ok(&proto.DestroyWindowRequest{Window: other})
	c.ok(&proto.MapWindowRequest{Window: w})
	c.ok(&proto.DestroyWindowRequest{Window: w})

	var tree proto.QueryTreeReply

	c.reply(&proto.QueryTreeRequest{Window: root}, &tree)
	if len(tree.Children) != 1 {
		t.Fatalf("%d windows left on the root, want only the window manager's", len(tree.Children))
	}
}

func TestInput2(t *testing.T) {
	s := New(Config{Width: 200, Height: 100})
	c := dial(t, s, binary.BigEndian, nil)
	root := c.setup.Roots[0].Root

	var ext proto.QueryExtensionReply

	c.reply(&proto.QueryExtensionRequest{Name: proto.InputName}, &ext)
	if !ext.Present || ext.MajorOpcode != proto.InputMajorOpcode || ext.FirstEvent != proto.InputFirstEvent || ext.FirstError != proto.InputFirstError {
		t.Fatalf("QueryExtension %+v", ext)
	}

	var version proto.InputXIQueryVersionReply

	c.reply(&proto.InputXIQueryVersionRequest{MajorVersion: 2, MinorVersion: 4}, &version)
	if version.MajorVersion != 2 || version.MinorVersion != 2 {
		t.Fatalf("XIQueryVersion %+v", version)
	}

	c.fail(&proto.InputXIQueryVersionRequest{MajorVersion: 1}, proto.BadValue)
	c.ok(&proto.InputSelectExtensionEventRequest{Window: root, Classes: []proto.InputEventClass{256<<8 | 15}})
	c.fail(&proto.InputSelectExtensionEventRequest{Window: root, Classes: []proto.InputEventClass{256<<8 | 15, xiKeyboard<<8 | 1}}, proto.InputBadClass)

	var devices proto.InputXIQueryDeviceReply

	c.reply(&proto.InputXIQueryDeviceRequest{Deviceid: proto.InputDeviceAllMaster}, &devices)
	if len(devices.Infos) != 2 || devices.Infos[0].Name != "Virtual core pointer" || devices.Infos[1].Name != "Virtual core keyboard" ||
		len(devices.Infos[0].Classes) != 3 || len(devices.Infos[1].Classes) != 1 || len(devices.Infos[1].Classes[0].Key.Keys) != maxKeycode-minKeycode+1 ||
		devices.Infos[0].Classes[0].Button.NumButtons == 0 || devices.Infos[0].Classes[2].Valuator.Number != 1 {
		t.Fatalf("XIQueryDevice %+v", devices)
	}

	c.fail(&proto.InputXIQueryDeviceRequest{Deviceid: 9}, proto.InputBadDevice)
	c.fail(&proto.InputOpenDeviceRequest{DeviceId: xiPointer}, proto.InputBadDevice)

	var listed proto.InputListInputDevicesReply

	c.reply(&proto.InputListInputDevicesRequest{}, &listed)
	if len(listed.Devices) != 2 || len(listed.Infos) != 3 || listed.Names[1].Name != "Virtual core keyboard" || len(listed.Infos[1].Valuator.Axes) != 2 {
		t.Fatalf("ListInputDevices %+v", listed)
	}

	w := c.window(root, 10, 10, 50, 50, 0)
	c.ok(&proto.MapWindowRequest{Window: w})

	const mask = proto.InputXIEventMaskMotion | proto.InputXIEventMaskButtonPress | proto.InputXIEventMaskButtonRelease | proto.InputXIEventMaskKeyPress |
		proto.InputXIEventMaskEnter | proto.InputXIEventMaskLeave

	c.ok(&proto.InputXISelectEventsRequest{Window: w, Masks: []proto.InputEventMask{{Deviceid: proto.InputDeviceAllMaster, Mask: []uint32{mask}}}})
	c.ok(&proto.InputXISelectEventsRequest{Window: root, Masks: []proto.InputEventMask{{Deviceid: xiPointer, Mask: []uint32{proto.InputXIEventMaskRawMotion}}}})
	c.fail(&proto.InputXISelectEventsRequest{Window: w, Masks: []proto.InputEventMask{{Deviceid: xiPointer, Mask: []uint32{proto.InputXIEventMaskRawMotion}}}}, proto.BadValue)
	c.fail(&proto.InputXISelectEventsRequest{Window: w, Masks: []proto.InputEventMask{{Deviceid: 7, Mask: []uint32{mask}}}}, proto.InputBadDevice)
	c.fail(&proto.InputXISelectEventsRequest{Window: w, Masks: []proto.InputEventMask{{Deviceid: xiPointer, Mask: []uint32{1 << 27}}}}, proto.BadValue)

	var selected proto.InputXIGetSelectedEventsReply

	c.reply(&proto.InputXIGetSelectedEventsRequest{Window: w}, &selected)
	if len(selected.Masks) != 1 || selected.Masks[0].Deviceid != proto.InputDeviceAllMaster || selected.Masks[0].Mask[0] != mask {
		t.Fatalf("XIGetSelectedEvents %+v", selected)
	}

	other := dial(t, s, binary.LittleEndian, nil)
	other.selectInput(w, proto.EventMaskPointerMotion|proto.EventMaskKeyPress)
	other.fail(&proto.InputXISelectEventsRequest{Window: w, Masks: []proto.InputEventMask{{Deviceid: xiPointer, Mask: []uint32{proto.InputXIEventMaskButtonPress}}}}, proto.BadAccess)

	plainWindow := other.window(root, 100, 10, 50, 50, proto.EventMaskButtonPress)
	other.ok(&proto.MapWindowRequest{Window: plainWindow})

	raw := func(dx, dy int32) *proto.InputRawMotionEvent {
		axes := []proto.InputFp3232{{Integral: dx}, {Integral: dy}}
		return &proto.InputRawMotionEvent{Deviceid: xiPointer, Sourceid: xiPointer, ValuatorMask: []uint32{3}, Axisvalues: axes, AxisvaluesRaw: axes}
	}

	pointer := func(x, y int, buttons uint32) proto.InputButtonPressEvent {
		return proto.InputButtonPressEvent{
			Deviceid: xiPointer, Sourceid: xiPointer, Root: root, Event: w, RootX: fp(x), RootY: fp(y), EventX: fp(x - 10), EventY: fp(y - 10),
			ButtonMask: []uint32{buttons}, ValuatorMask: []uint32{3}, Axisvalues: []proto.InputFp3232{{Integral: int32(x)}, {Integral: int32(y)}},
		}
	}

	motion := func(x, y int, buttons uint32) *proto.InputMotionEvent {
		ev := proto.InputMotionEvent(pointer(x, y, buttons))
		return &ev
	}

	s.Motion(20, 30)
	c.extended(raw(20, 30))
	c.extended(&proto.InputEnterEvent{
		Deviceid: xiPointer, Sourceid: xiPointer, Root: root, Event: w, RootX: fp(20), RootY: fp(30), EventX: fp(10), EventY: fp(20),
		SameScreen: true, Focus: true, Buttons: []uint32{0},
	})
	c.extended(motion(20, 30, 0))
	other.quiet()

	press := pointer(20, 30, 0)
	press.Detail = 1
	s.Button(1, true)
	c.extended(&press)

	s.Motion(150, 80)
	c.extended(raw(130, 50))

	leave := proto.InputLeaveEvent{
		Deviceid: xiPointer, Sourceid: xiPointer, Root: root, Event: w, RootX: fp(150), RootY: fp(80), EventX: fp(140), EventY: fp(70),
		SameScreen: true, Focus: true, Mods: proto.InputModifierInfo{}, Buttons: []uint32{2},
	}
	c.extended(&leave)
	c.extended(motion(150, 80, 2))

	release := proto.InputButtonReleaseEvent(pointer(150, 80, 2))
	release.Detail = 1
	s.Button(1, false)
	c.extended(&release)
	c.sync()
	c.events = nil

	s.Motion(20, 30)
	c.sync()
	c.events = nil

	s.Key(38, true)
	c.extended(&proto.InputKeyPressEvent{
		Deviceid: xiKeyboard, Sourceid: xiKeyboard, Detail: 38, Root: root, Event: w, RootX: fp(20), RootY: fp(30), EventX: fp(10), EventY: fp(20),
		ButtonMask: []uint32{0}, ValuatorMask: []uint32{0},
	})
	s.Key(38, false)
	c.quiet()
	other.quiet()

	var grabbed proto.InputXIGrabDeviceReply

	c.reply(&proto.InputXIGrabDeviceRequest{
		Window: w, Deviceid: xiPointer, Mode: proto.InputGrabMode22Async, PairedDeviceMode: proto.InputGrabMode22Async, Mask: []uint32{proto.InputXIEventMaskMotion},
	}, &grabbed)
	if grabbed.Status != proto.GrabStatusSuccess {
		t.Fatalf("XIGrabDevice status %d", grabbed.Status)
	}

	other.reply(&proto.InputXIGrabDeviceRequest{Window: plainWindow, Deviceid: xiPointer, Mode: proto.InputGrabMode22Async, PairedDeviceMode: proto.InputGrabMode22Async}, &grabbed)
	if grabbed.Status != proto.GrabStatusAlreadyGrabbed {
		t.Fatalf("XIGrabDevice by another client: status %d", grabbed.Status)
	}

	c.sync()
	c.events = nil

	s.Motion(120, 20)
	c.extended(raw(100, -10))
	c.extended(motion(120, 20, 0))
	s.Button(1, true)
	s.Button(1, false)
	c.quiet()
	other.quiet()

	c.ok(&proto.InputXIUngrabDeviceRequest{Deviceid: xiPointer})
	c.sync()
	c.events = nil

	s.Button(1, true)
	other.input(&proto.ButtonPressEvent{Detail: 1, Root: root, Event: plainWindow, RootX: 120, RootY: 20, EventX: 20, EventY: 10, SameScreen: true})
	s.Button(1, false)

	var where proto.InputXIQueryPointerReply

	c.reply(&proto.InputXIQueryPointerRequest{Window: w, Deviceid: xiPointer}, &where)
	if where.RootX != fp(120) || where.WinY != fp(10) || where.Child != 0 || !where.SameScreen {
		t.Fatalf("XIQueryPointer %+v", where)
	}

	c.fail(&proto.InputXIQueryPointerRequest{Window: w, Deviceid: xiKeyboard}, proto.InputBadDevice)

	name := c.atom("Some Property")
	c.ok(&proto.InputXIChangePropertyRequest{Deviceid: xiPointer, Mode: proto.PropModeReplace, Format: 32, Property: name, Type: proto.AtomCARDINAL, NumItems: 2, Data32: []uint32{7, 9}})
	c.ok(&proto.InputXIChangePropertyRequest{Deviceid: xiPointer, Mode: proto.PropModeAppend, Format: 32, Property: name, Type: proto.AtomCARDINAL, NumItems: 1, Data32: []uint32{11}})
	c.fail(&proto.InputXIChangePropertyRequest{Deviceid: xiPointer, Mode: proto.PropModeAppend, Format: 8, Property: name, Type: proto.AtomCARDINAL}, proto.BadMatch)

	var value proto.InputXIGetPropertyReply

	c.reply(&proto.InputXIGetPropertyRequest{Deviceid: xiPointer, Property: name, Offset: 1, Len: 1}, &value)
	if value.Type != proto.AtomCARDINAL || value.Format != 32 || value.BytesAfter != 4 || !slices.Equal(value.Data32, []uint32{9}) {
		t.Fatalf("XIGetProperty %+v", value)
	}

	var names proto.InputXIListPropertiesReply

	c.reply(&proto.InputXIListPropertiesRequest{Deviceid: xiPointer}, &names)
	if !slices.Equal(names.Properties, []proto.Atom{name}) {
		t.Fatalf("XIListProperties %+v", names)
	}

	c.ok(&proto.InputXIDeletePropertyRequest{Deviceid: xiPointer, Property: name})
	c.reply(&proto.InputXIGetPropertyRequest{Deviceid: xiPointer, Property: name, Len: 4}, &value)

	if value.Type != 0 || value.NumItems != 0 {
		t.Fatalf("XIGetProperty after a delete %+v", value)
	}

	var passive proto.InputXIPassiveGrabDeviceReply

	c.reply(&proto.InputXIPassiveGrabDeviceRequest{
		GrabWindow: root, Detail: 3, Deviceid: xiPointer, GrabType: proto.InputGrabTypeButton, GrabMode: proto.InputGrabMode22Async,
		PairedDeviceMode: proto.InputGrabMode22Async, Mask: []uint32{proto.InputXIEventMaskButtonPress | proto.InputXIEventMaskButtonRelease}, Modifiers: []uint32{xiAnyMods},
	}, &passive)
	if len(passive.Modifiers) != 0 {
		t.Fatalf("XIPassiveGrabDevice %+v", passive)
	}

	c.sync()
	c.events = nil

	s.Button(3, true)

	grab := pointer(120, 20, 0)
	grab.Detail, grab.Event, grab.Child, grab.EventX, grab.EventY = 3, root, plainWindow, fp(120), fp(20)
	c.extended(&grab)
	s.Button(3, false)

	up := proto.InputButtonReleaseEvent(grab)
	up.ButtonMask = []uint32{8}
	c.extended(&up)
	c.ok(&proto.InputXIPassiveUngrabDeviceRequest{GrabWindow: root, Detail: 3, Deviceid: xiPointer, GrabType: proto.InputGrabTypeButton, Modifiers: []uint32{xiAnyMods}})

	s.Button(3, true)
	s.Button(3, false)
	c.quiet()
}

func TestKeyboardExtension(t *testing.T) {
	s := New(Config{Width: 200, Height: 100})
	c := dial(t, s, binary.BigEndian, nil)
	root := c.setup.Roots[0].Root

	var ext proto.QueryExtensionReply

	c.reply(&proto.QueryExtensionRequest{Name: proto.XkbName}, &ext)
	if !ext.Present || ext.MajorOpcode != proto.XkbMajorOpcode || ext.FirstEvent != proto.XkbFirstEvent || ext.FirstError != proto.XkbFirstError {
		t.Fatalf("QueryExtension %+v", ext)
	}

	c.fail(&proto.XkbGetStateRequest{DeviceSpec: proto.XkbIDUseCoreKbd}, proto.BadAccess)

	var use proto.XkbUseExtensionReply

	c.reply(&proto.XkbUseExtensionRequest{WantedMajor: 2}, &use)
	if use.Supported {
		t.Fatalf("UseExtension 2.0 %+v", use)
	}

	c.fail(&proto.XkbGetStateRequest{DeviceSpec: proto.XkbIDUseCoreKbd}, proto.BadAccess)

	c.reply(&proto.XkbUseExtensionRequest{WantedMajor: 1}, &use)
	if !use.Supported || use.ServerMajor != 1 || use.ServerMinor != 0 {
		t.Fatalf("UseExtension %+v", use)
	}

	c.fail(&proto.XkbGetStateRequest{DeviceSpec: 9}, proto.XkbBadKeyboard)
	c.fail(&proto.XkbSetMapRequest{DeviceSpec: xiKeyboard}, proto.BadImplementation)

	const all = proto.XkbMapPartKeyTypes | proto.XkbMapPartKeySyms | proto.XkbMapPartModifierMap | proto.XkbMapPartExplicitComponents |
		proto.XkbMapPartKeyActions | proto.XkbMapPartKeyBehaviors | proto.XkbMapPartVirtualMods | proto.XkbMapPartVirtualModMap

	var m proto.XkbGetMapReply

	c.reply(&proto.XkbGetMapRequest{DeviceSpec: proto.XkbIDUseCoreKbd, Full: all}, &m)

	key := func(code int) proto.XkbKeySymMap { return m.SymsRtrn[code-minKeycode] }

	if m.DeviceID != xiKeyboard || m.MinKeyCode != minKeycode || m.MaxKeyCode != maxKeycode || m.Present != all ||
		m.NTypes != xkbTypes || m.TotalTypes != xkbTypes || len(m.TypesRtrn) != xkbTypes || len(m.SymsRtrn) != keycodes ||
		m.FirstKeyAction != minKeycode || len(m.ActsRtrnCount) != keycodes || m.VirtualMods != 1<<xkbVmods-1 || len(m.VmodsRtrn) != xkbVmods {
		t.Fatalf("GetMap %+v", m)
	}

	if a := key(38); a.KtIndex[0] != xkbTypeAlpha || a.GroupInfo != 1 || a.Width != 2 || !slices.Equal(a.Syms, []proto.Keysym{'a', 'A'}) {
		t.Fatalf("key a %+v", a)
	}

	if one := key(10); one.KtIndex[0] != xkbTypeTwo || !slices.Equal(one.Syms, []proto.Keysym{'1', '!'}) {
		t.Fatalf("key 1 %+v", one)
	}

	if esc := key(9); esc.KtIndex[0] != xkbTypeOne || esc.Width != 1 || !slices.Equal(esc.Syms, []proto.Keysym{0xff1b}) {
		t.Fatalf("key Escape %+v", esc)
	}

	if pad := key(79); pad.KtIndex[0] != xkbTypeOne || !slices.Equal(pad.Syms, []proto.Keysym{0xffb7}) {
		t.Fatalf("key KP_7 %+v", pad)
	}

	if none := key(200); none.GroupInfo != 0 || none.Width != 0 || len(none.Syms) != 0 {
		t.Fatalf("unused key %+v", none)
	}

	if keypad := m.TypesRtrn[xkbTypeKeypad]; keypad.NumLevels != 2 || keypad.ModsMask != proto.ModMaskShift|proto.ModMask2 || len(keypad.Map) != 2 ||
		!keypad.Map[1].Active || keypad.Map[1].ModsMask != proto.ModMask2 {
		t.Fatalf("KEYPAD %+v", keypad)
	}

	if m.VmodsRtrn[xkbNumLock] != proto.ModMask2 || m.VmodsRtrn[xkbAlt] != proto.ModMask1 || m.VmodsRtrn[xkbSuper] != proto.ModMask4 {
		t.Fatalf("virtual modifiers %v", m.VmodsRtrn)
	}

	if !slices.Contains(m.ModmapRtrn, proto.XkbKeyModMap{Keycode: 50, Mods: proto.ModMaskShift}) ||
		!slices.Contains(m.VmodmapRtrn, proto.XkbKeyVModMap{Keycode: 64, Vmods: 1 << xkbAlt}) || int(m.TotalModMapKeys) != len(m.ModmapRtrn) {
		t.Fatalf("modifier map %+v %+v", m.ModmapRtrn, m.VmodmapRtrn)
	}

	if m.ActsRtrnCount[50-minKeycode] != 1 || m.ActsRtrnCount[66-minKeycode] != 1 || m.ActsRtrnCount[38-minKeycode] != 0 || int(m.TotalActions) != len(m.ActsRtrnActs) ||
		!slices.Contains(m.ActsRtrnActs, proto.XkbAction{proto.XkbSATypeLockMods, 0, proto.ModMaskLock, proto.ModMaskLock}) {
		t.Fatalf("actions %v %v", m.ActsRtrnCount, m.ActsRtrnActs)
	}

	c.reply(&proto.XkbGetMapRequest{DeviceSpec: xiKeyboard, Partial: proto.XkbMapPartKeySyms, FirstKeySym: 38, NKeySyms: 2}, &m)
	if m.FirstKeySym != 38 || m.NKeySyms != 2 || len(m.SymsRtrn) != 2 || m.TotalSyms != 4 || m.NTypes != 0 || m.SymsRtrn[1].Syms[0] != 's' {
		t.Fatalf("partial GetMap %+v", m)
	}

	c.fail(&proto.XkbGetMapRequest{DeviceSpec: xiKeyboard, Partial: proto.XkbMapPartKeySyms, FirstKeySym: 250, NKeySyms: 9}, proto.BadValue)
	c.fail(&proto.XkbGetMapRequest{DeviceSpec: xiKeyboard, Partial: proto.XkbMapPartKeySyms, Full: proto.XkbMapPartKeySyms}, proto.BadMatch)

	var names proto.XkbGetNamesReply

	c.reply(&proto.XkbGetNamesRequest{DeviceSpec: xiKeyboard, Which: 1<<14 - 1}, &names)
	if names.Which != 0x1bfd || len(names.TypeNames) != xkbTypes || !slices.Equal(names.NLevelsPerType, []uint8{1, 2, 2, 2}) || len(names.KtLevelNames) != 7 ||
		names.TypeNames[xkbTypeAlpha] != c.atom("ALPHABETIC") || names.VirtualModNames[xkbNumLock] != c.atom("NumLock") ||
		names.IndicatorNames[0] != c.atom("Caps Lock") || names.GroupNames != 1 || len(names.Groups) != 1 || len(names.KeyNames) != keycodes ||
		string(names.KeyNames[38-minKeycode].Name[:]) != "I038" || names.KeycodesName == 0 {
		t.Fatalf("GetNames %+v", names)
	}

	var controls proto.XkbGetControlsReply

	c.reply(&proto.XkbGetControlsRequest{DeviceSpec: xiKeyboard}, &controls)
	if controls.NumGroups != 1 || controls.RepeatDelay != 660 || controls.EnabledControls != proto.XkbBoolCtrlRepeatKeys|proto.XkbBoolCtrlAudibleBellMask ||
		controls.PerKeyRepeat[5] != 0xff {
		t.Fatalf("GetControls %+v", controls)
	}

	var compat proto.XkbGetCompatMapReply

	c.reply(&proto.XkbGetCompatMapRequest{DeviceSpec: xiKeyboard, Groups: 3, GetAllSI: true}, &compat)
	if compat.GroupsRtrn != 3 || len(compat.GroupRtrn) != 2 || compat.NTotalSI != 5 || len(compat.SiRtrn) != 5 ||
		compat.SiRtrn[0].Action.Type != proto.XkbSATypeLockMods || compat.SiRtrn[4].Action.Type != proto.XkbSATypeSetMods || compat.SiRtrn[4].Mods != 0xff {
		t.Fatalf("GetCompatMap %+v", compat)
	}

	c.reply(&proto.XkbGetCompatMapRequest{DeviceSpec: xiKeyboard, FirstSI: 4, NSI: 1}, &compat)
	if len(compat.SiRtrn) != 1 || compat.FirstSIRtrn != 4 || compat.SiRtrn[0].Sym != 0 {
		t.Fatalf("GetCompatMap from 4: %+v", compat)
	}

	c.fail(&proto.XkbGetCompatMapRequest{DeviceSpec: xiKeyboard, FirstSI: 4, NSI: 2}, proto.BadValue)

	var leds proto.XkbGetIndicatorMapReply

	c.reply(&proto.XkbGetIndicatorMapRequest{DeviceSpec: xiKeyboard, Which: 0xffffffff}, &leds)
	if len(leds.Maps) != 32 || leds.Maps[0].Mods != proto.ModMaskLock || leds.Maps[0].WhichMods != proto.XkbIMModsWhichUseLocked ||
		leds.Maps[1].Mods != proto.ModMask2 || leds.Maps[1].Vmods != 1<<xkbNumLock || leds.Maps[5] != (proto.XkbIndicatorMap{}) {
		t.Fatalf("GetIndicatorMap %+v", leds)
	}

	var flags proto.XkbPerClientFlagsReply

	c.reply(&proto.XkbPerClientFlagsRequest{
		DeviceSpec: xiKeyboard, Change: proto.XkbPerClientFlagDetectableAutoRepeat, Value: proto.XkbPerClientFlagDetectableAutoRepeat,
	}, &flags)

	if flags.Value != proto.XkbPerClientFlagDetectableAutoRepeat || flags.Supported != xkbPerClient {
		t.Fatalf("PerClientFlags %+v", flags)
	}

	c.fail(&proto.XkbPerClientFlagsRequest{DeviceSpec: xiKeyboard, Change: 1 << 9}, proto.BadValue)
	c.fail(&proto.XkbSelectEventsRequest{DeviceSpec: xiKeyboard, AffectWhich: 1 << 12}, proto.BadValue)
	c.fail(&proto.XkbSelectEventsRequest{DeviceSpec: xiKeyboard, AffectWhich: 4, Clear: 4, SelectAll: 4}, proto.BadMatch)

	c.ok(&proto.XkbSelectEventsRequest{
		DeviceSpec: proto.XkbIDUseCoreKbd, AffectWhich: proto.XkbEventTypeStateNotify | proto.XkbEventTypeMapNotify | proto.XkbEventTypeIndicatorStateNotify,
		SelectAll: proto.XkbEventTypeIndicatorStateNotify, AffectMap: proto.XkbMapPartKeySyms, Map: proto.XkbMapPartKeySyms,
		AffectState:  proto.XkbStatePartModifierState | proto.XkbStatePartModifierLock | proto.XkbStatePartPointerButtons,
		StateDetails: proto.XkbStatePartModifierState | proto.XkbStatePartModifierLock,
	})

	plain := dial(t, s, binary.LittleEndian, nil)
	w := plain.window(root, 0, 0, 50, 50, proto.EventMaskKeyPress)
	plain.ok(&proto.MapWindowRequest{Window: w})
	plain.ok(&proto.SetInputFocusRequest{Focus: w})
	plain.sync()

	const modState = proto.XkbStatePartModifierState | proto.XkbStatePartCompatState | proto.XkbStatePartGrabMods | proto.XkbStatePartCompatGrabMods |
		proto.XkbStatePartLookupMods | proto.XkbStatePartCompatLookupMods

	state := func(base, locked uint8, changed uint16, code proto.Keycode, kind uint8) *proto.XkbStateNotifyEvent {
		mods := base | locked

		return &proto.XkbStateNotifyEvent{
			DeviceID: xiKeyboard, Mods: mods, BaseMods: base, LockedMods: locked, CompatState: mods, GrabMods: mods, CompatGrabMods: mods,
			LookupMods: mods, CompatLoockupMods: mods, Changed: changed, Keycode: code, EventType: kind,
		}
	}

	press := func(code proto.Keycode, mods uint16) *proto.KeyPressEvent {
		return &proto.KeyPressEvent{Detail: code, Root: root, Event: w, RootX: 0, RootY: 0, State: mods, SameScreen: true}
	}

	s.Key(50, true)
	c.input(state(proto.ModMaskShift, 0, modState|proto.XkbStatePartModifierBase, 50, proto.EvKeyPress))
	plain.input(press(50, 0))

	s.Button(1, true)
	s.Button(1, false)
	s.Key(50, false)
	c.input(state(0, 0, modState|proto.XkbStatePartModifierBase, 50, proto.EvKeyRelease))

	s.Key(66, true)
	c.input(state(proto.ModMaskLock, proto.ModMaskLock, modState|proto.XkbStatePartModifierBase|proto.XkbStatePartModifierLock, 66, proto.EvKeyPress))
	c.input(&proto.XkbIndicatorStateNotifyEvent{DeviceID: xiKeyboard, State: 1, StateChanged: 1})
	plain.input(press(66, 0))

	s.Key(66, true)
	s.Key(66, false)
	plain.input(press(66, proto.ModMaskLock))

	s.Key(38, true)
	plain.input(press(38, proto.ModMaskLock))
	s.Key(38, false)

	var st proto.XkbGetStateReply

	c.reply(&proto.XkbGetStateRequest{DeviceSpec: xiKeyboard}, &st)
	if st.Mods != proto.ModMaskLock || st.BaseMods != 0 || st.LockedMods != proto.ModMaskLock || st.Group != 0 {
		t.Fatalf("GetState %+v", st)
	}

	var led proto.XkbGetIndicatorStateReply

	c.reply(&proto.XkbGetIndicatorStateRequest{DeviceSpec: xiKeyboard}, &led)
	if led.State != 1 {
		t.Fatalf("GetIndicatorState %+v", led)
	}

	var named proto.XkbGetNamedIndicatorReply

	c.reply(&proto.XkbGetNamedIndicatorRequest{
		DeviceSpec: xiKeyboard, LedClass: proto.XkbLedClassDfltXIClass, LedID: proto.XkbIDDfltXIId, Indicator: c.atom("Caps Lock"),
	}, &named)

	if !named.Found || !named.On || named.Ndx != 0 || named.MapMods != proto.ModMaskLock {
		t.Fatalf("GetNamedIndicator %+v", named)
	}

	var core proto.GetKeyboardControlReply

	c.reply(&proto.GetKeyboardControlRequest{}, &core)
	if core.LedMask != 1 {
		t.Fatalf("GetKeyboardControl leds %#x", core.LedMask)
	}

	c.ok(&proto.XkbLatchLockStateRequest{DeviceSpec: xiKeyboard, AffectModLocks: proto.ModMaskLock})

	unlocked := state(0, 0, modState|proto.XkbStatePartModifierLock, 0, 0)
	unlocked.RequestMajor, unlocked.RequestMinor = proto.XkbMajorOpcode, proto.XkbOpLatchLockState
	c.input(unlocked)
	c.input(&proto.XkbIndicatorStateNotifyEvent{DeviceID: xiKeyboard, StateChanged: 1})

	scroll := proto.XkbSetNamedIndicatorRequest{
		DeviceSpec: xiKeyboard, LedClass: proto.XkbLedClassDfltXIClass, LedID: proto.XkbIDDfltXIId, Indicator: c.atom("Scroll Lock"), SetState: true, On: true,
	}

	c.ok(&scroll)
	c.input(&proto.XkbIndicatorStateNotifyEvent{DeviceID: xiKeyboard, State: 4, StateChanged: 4})
	c.ok(&scroll)

	c.reply(&proto.XkbGetNamedIndicatorRequest{
		DeviceSpec: xiKeyboard, LedClass: proto.XkbLedClassDfltXIClass, LedID: proto.XkbIDDfltXIId, Indicator: scroll.Indicator,
	}, &named)
	c.reply(&proto.GetKeyboardControlRequest{}, &core)

	if !named.On || named.Ndx != 2 || core.LedMask != 4 {
		t.Fatalf("Scroll Lock set by name: %+v, core leds %#x", named, core.LedMask)
	}

	c.ok(&proto.ChangeKeyboardControlRequest{ValueMask: proto.KBLed | proto.KBLedMode, Led: 3, LedMode: proto.LedModeOff})
	c.input(&proto.XkbIndicatorStateNotifyEvent{DeviceID: xiKeyboard, StateChanged: 4})

	scroll.Indicator = c.atom("No Such Indicator")
	c.ok(&scroll)
	scroll.CreateMap = true
	c.fail(&scroll, proto.BadImplementation)
	c.quiet()

	var geometry proto.XkbGetGeometryReply

	c.reply(&proto.XkbGetGeometryRequest{DeviceSpec: xiKeyboard}, &geometry)
	if geometry != (proto.XkbGetGeometryReply{DeviceID: xiKeyboard}) {
		t.Fatalf("GetGeometry %+v", geometry)
	}

	c.fail(&proto.XkbGetGeometryRequest{DeviceSpec: xiKeyboard, Name: 9999}, proto.BadAtom)

	var rules proto.GetPropertyReply

	c.reply(&proto.GetPropertyRequest{Window: c.setup.Roots[0].Root, Property: c.atom("_XKB_RULES_NAMES"), LongLength: 100}, &rules)
	if rules.Type != proto.AtomSTRING || rules.Format != 8 || string(rules.Value) != "evdev\x00pc105\x00us\x00\x00\x00" {
		t.Fatalf("_XKB_RULES_NAMES %+v", rules)
	}

	c.ok(&proto.XkbLatchLockStateRequest{DeviceSpec: xiKeyboard, LockGroup: true, GroupLock: 1})
	c.fail(&proto.XkbLatchLockStateRequest{DeviceSpec: xiKeyboard, LockGroup: true, GroupLock: 4}, proto.BadValue)

	c.reply(&proto.XkbGetStateRequest{DeviceSpec: xiKeyboard}, &st)
	if st.LockedGroup != 1 || st.Group != 0 {
		t.Fatalf("GetState with one group %+v", st)
	}

	c.ok(&proto.ChangeKeyboardMappingRequest{KeycodeCount: 1, FirstKeycode: 200, KeysymsPerKeycode: 4, Keysyms: []proto.Keysym{'x', 'X', 'y', 'Y'}})
	c.input(&proto.XkbMapNotifyEvent{
		DeviceID: xiKeyboard, Changed: proto.XkbMapPartKeySyms, MinKeyCode: minKeycode, MaxKeyCode: maxKeycode,
		FirstKeySym: 200, NKeySyms: 1, FirstKeyAct: 200, NKeyActs: 1,
	})
	c.input(&proto.MappingNotifyEvent{Request: proto.MappingKeyboard, FirstKeycode: 200, Count: 1})
	plain.input(&proto.MappingNotifyEvent{Request: proto.MappingKeyboard, FirstKeycode: 200, Count: 1})

	c.reply(&proto.XkbGetMapRequest{DeviceSpec: xiKeyboard, Partial: proto.XkbMapPartKeySyms, FirstKeySym: 200, NKeySyms: 1}, &m)
	if two := m.SymsRtrn[0]; two.GroupInfo != 2 || two.Width != 2 || two.KtIndex != [4]uint8{xkbTypeAlpha, xkbTypeAlpha} ||
		!slices.Equal(two.Syms, []proto.Keysym{'x', 'X', 'y', 'Y'}) {
		t.Fatalf("key with two groups %+v", two)
	}

	c.reply(&proto.XkbGetStateRequest{DeviceSpec: xiKeyboard}, &st)
	c.reply(&proto.XkbGetControlsRequest{DeviceSpec: xiKeyboard}, &controls)

	if st.Group != 1 || controls.NumGroups != 2 {
		t.Fatalf("second group: state %+v, %d groups", st, controls.NumGroups)
	}

	s.Key(38, true)
	plain.input(press(38, 1<<13))
	s.Key(38, false)

	c.ok(&proto.SetModifierMappingRequest{KeycodesPerModifier: 1, Keycodes: []proto.Keycode{50, 66, 37, 64, 77, 0, 133, 0}})
	plain.input(&proto.MappingNotifyEvent{Request: proto.MappingModifier})
	c.quiet()

	other := dial(t, s, binary.LittleEndian, nil)
	other.reply(&proto.XkbUseExtensionRequest{WantedMajor: 1}, &use)
	other.ok(&proto.XkbSelectEventsRequest{
		DeviceSpec: xiKeyboard, AffectWhich: proto.XkbEventTypeBellNotify | proto.XkbEventTypeControlsNotify,
		SelectAll: proto.XkbEventTypeBellNotify | proto.XkbEventTypeControlsNotify,
	})

	c.ok(&proto.XkbBellRequest{DeviceSpec: xiKeyboard, BellClass: proto.XkbBellClassDfltXIClass, BellID: proto.XkbIDDfltXIId, Percent: 100, Window: w})
	other.input(&proto.XkbBellNotifyEvent{DeviceID: xiKeyboard, Percent: 100, Pitch: 400, Duration: 100, Window: w})
	c.fail(&proto.XkbBellRequest{DeviceSpec: xiKeyboard, Percent: 101}, proto.BadValue)

	c.ok(&proto.XkbSetControlsRequest{
		DeviceSpec: xiKeyboard, ChangeControls: proto.XkbBoolCtrlRepeatKeys | proto.XkbControlControlsEnabled, RepeatDelay: 300, RepeatInterval: 20,
		AffectEnabledControls: proto.XkbBoolCtrlRepeatKeys,
	})
	other.input(&proto.XkbControlsNotifyEvent{
		DeviceID: xiKeyboard, NumGroups: 2, ChangedControls: proto.XkbBoolCtrlRepeatKeys | proto.XkbControlControlsEnabled,
		EnabledControls: proto.XkbBoolCtrlAudibleBellMask, EnabledControlChanges: proto.XkbBoolCtrlRepeatKeys,
		RequestMajor: proto.XkbMajorOpcode, RequestMinor: proto.XkbOpSetControls,
	})

	c.reply(&proto.GetKeyboardControlRequest{}, &core)
	if core.GlobalAutoRepeat != proto.AutoRepeatModeOff {
		t.Fatal("RepeatKeys off left the core auto-repeat on")
	}

	c.fail(&proto.XkbSetControlsRequest{DeviceSpec: xiKeyboard, ChangeControls: proto.XkbBoolCtrlRepeatKeys}, proto.BadValue)

	var info proto.XkbGetDeviceInfoReply

	c.reply(&proto.XkbGetDeviceInfoRequest{DeviceSpec: xiKeyboard, Wanted: 0x1f}, &info)
	if info.Name != "Virtual core keyboard" || info.Supported != proto.XkbXIFeatureKeyboards || info.Unsupported != 0x1e {
		t.Fatalf("GetDeviceInfo %+v", info)
	}

	var found proto.XkbGetKbdByNameReply

	c.reply(&proto.XkbGetKbdByNameRequest{DeviceSpec: xiKeyboard, Need: 0xff, Load: true, KeycodesSpec: "evdev", SymbolsSpec: "pc+us"}, &found)
	if found.Loaded || found.Found != 0 || found.Reported != 0 {
		t.Fatalf("GetKbdByName %+v", found)
	}

	c.ok(&proto.ChangeKeyboardMappingRequest{KeycodeCount: 1, FirstKeycode: 201, KeysymsPerKeycode: 2, Keysyms: []proto.Keysym{0xff95, 0xffb7}})
	c.reply(&proto.XkbGetMapRequest{DeviceSpec: xiKeyboard, Partial: proto.XkbMapPartKeySyms, FirstKeySym: 201, NKeySyms: 1}, &m)

	if pad := m.SymsRtrn[0]; pad.KtIndex[0] != xkbTypeKeypad || !slices.Equal(pad.Syms, []proto.Keysym{0xff95, 0xffb7}) {
		t.Fatalf("keypad key %+v", pad)
	}
}

func TestRandR(t *testing.T) {
	s := New(Config{Width: 200, Height: 100, WindowManager: true})
	c := dial(t, s, binary.BigEndian, nil)
	root := c.setup.Roots[0].Root

	var ext proto.QueryExtensionReply

	c.reply(&proto.QueryExtensionRequest{Name: proto.RandRName}, &ext)
	if !ext.Present || ext.MajorOpcode != proto.RandRMajorOpcode || ext.FirstEvent != proto.RandRFirstEvent || ext.FirstError != proto.RandRFirstError {
		t.Fatalf("QueryExtension %+v", ext)
	}

	var version proto.RandRQueryVersionReply

	c.reply(&proto.RandRQueryVersionRequest{MajorVersion: 1, MinorVersion: 6}, &version)
	if version.MajorVersion != 1 || version.MinorVersion != 5 {
		t.Fatalf("QueryVersion %+v", version)
	}

	c.reply(&proto.RandRQueryVersionRequest{MajorVersion: 1, MinorVersion: 2}, &version)
	if version.MajorVersion != 1 || version.MinorVersion != 2 {
		t.Fatalf("QueryVersion 1.2 %+v", version)
	}

	var res proto.RandRGetScreenResourcesCurrentReply

	c.reply(&proto.RandRGetScreenResourcesCurrentRequest{Window: root}, &res)
	if !slices.Equal(res.Crtcs, []proto.RandRCrtc{crtcID}) || !slices.Equal(res.Outputs, []proto.RandROutput{outputID}) || len(res.Modes) != 1 ||
		res.Modes[0].Id != uint32(modeBase) || res.Modes[0].Width != 200 || res.Modes[0].Height != 100 || string(res.Names) != "200x100" ||
		res.Modes[0].DotClock/(uint32(res.Modes[0].Htotal)*uint32(res.Modes[0].Vtotal)) != 60 {
		t.Fatalf("GetScreenResourcesCurrent %+v", res)
	}

	var output proto.RandRGetOutputInfoReply

	c.reply(&proto.RandRGetOutputInfoRequest{Output: outputID}, &output)
	if output.Crtc != crtcID || output.Connection != proto.RandRConnectionConnected || string(output.Name) != outputName || output.NumPreferred != 1 ||
		!slices.Equal(output.Modes, []proto.RandRMode{modeBase}) || output.MmWidth != uint32(c.setup.Roots[0].WidthInMillimeters) {
		t.Fatalf("GetOutputInfo %+v", output)
	}

	c.fail(&proto.RandRGetOutputInfoRequest{Output: 5}, proto.RandRBadOutput)
	c.fail(&proto.RandRGetCrtcInfoRequest{Crtc: 5}, proto.RandRBadCrtc)
	c.fail(&proto.RandRGetProviderInfoRequest{Provider: 5}, proto.RandRBadProvider)
	c.fail(&proto.RandRGetScreenResourcesRequest{Window: 5}, proto.BadWindow)

	var crtc proto.RandRGetCrtcInfoReply

	c.reply(&proto.RandRGetCrtcInfoRequest{Crtc: crtcID}, &crtc)
	if crtc.Width != 200 || crtc.Height != 100 || crtc.Mode != modeBase || crtc.Rotation != 1 || !slices.Equal(crtc.Outputs, []proto.RandROutput{outputID}) {
		t.Fatalf("GetCrtcInfo %+v", crtc)
	}

	var monitors proto.RandRGetMonitorsReply

	c.reply(&proto.RandRGetMonitorsRequest{Window: root, GetActive: true}, &monitors)
	if len(monitors.Monitors) != 1 || !monitors.Monitors[0].Primary || monitors.Monitors[0].Width != 200 || monitors.Monitors[0].Name != c.atom(outputName) ||
		!slices.Equal(monitors.Monitors[0].Outputs, []proto.RandROutput{outputID}) {
		t.Fatalf("GetMonitors %+v", monitors)
	}

	var primary proto.RandRGetOutputPrimaryReply

	c.reply(&proto.RandRGetOutputPrimaryRequest{Window: root}, &primary)
	if primary.Output != outputID {
		t.Fatalf("GetOutputPrimary %+v", primary)
	}

	var size proto.RandRGetScreenSizeRangeReply

	c.reply(&proto.RandRGetScreenSizeRangeRequest{Window: root}, &size)
	if size != (proto.RandRGetScreenSizeRangeReply{MinWidth: 200, MinHeight: 100, MaxWidth: 200, MaxHeight: 100}) {
		t.Fatalf("GetScreenSizeRange %+v", size)
	}

	c.ok(&proto.RandRSelectInputRequest{Window: root, Enable: proto.RandRNotifyMaskScreenChange})
	c.ok(&proto.RandRSetScreenSizeRequest{Window: root, Width: 200, Height: 100, MmWidth: 50, MmHeight: 25})
	c.input(&proto.RandRScreenChangeNotifyEvent{Rotation: 1, Root: root, RequestWindow: root, Width: 200, Height: 100, Mwidth: 50, Mheight: 25})
	c.ok(&proto.RandRSetScreenSizeRequest{Window: root, Width: 200, Height: 100, MmWidth: 50, MmHeight: 25})
	c.ok(&proto.RandRSelectInputRequest{Window: root})
	c.fail(&proto.RandRSetScreenSizeRequest{Window: root, Width: 300, Height: 100, MmWidth: 50, MmHeight: 25}, proto.BadValue)
	c.fail(&proto.RandRSetScreenSizeRequest{Window: root, Width: 200, Height: 100, MmWidth: 1 << 16, MmHeight: 25}, proto.BadValue)

	if late := dial(t, s, binary.LittleEndian, nil).setup.Roots[0]; late.WidthInMillimeters != 50 || late.HeightInMillimeters != 25 {
		t.Fatalf("screen is %dx%d mm", late.WidthInMillimeters, late.HeightInMillimeters)
	}

	var set proto.RandRSetCrtcConfigReply

	c.reply(&proto.RandRSetCrtcConfigRequest{Crtc: crtcID, ConfigTimestamp: res.ConfigTimestamp, Mode: modeBase, Rotation: 1, Outputs: []proto.RandROutput{outputID}}, &set)
	if set.Status != proto.RandRSetConfigSuccess {
		t.Fatalf("SetCrtcConfig %+v", set)
	}

	c.reply(&proto.RandRSetCrtcConfigRequest{Crtc: crtcID, ConfigTimestamp: res.ConfigTimestamp, X: 5, Mode: modeBase, Rotation: 1, Outputs: []proto.RandROutput{outputID}}, &set)
	if set.Status != proto.RandRSetConfigFailed {
		t.Fatalf("SetCrtcConfig with an offset %+v", set)
	}

	c.fail(&proto.RandRSetCrtcConfigRequest{Crtc: crtcID, Mode: modeBase + 7, Rotation: 1, Outputs: []proto.RandROutput{outputID}}, proto.RandRBadMode)
	c.fail(&proto.RandRSetCrtcConfigRequest{Crtc: crtcID, Mode: modeBase, Rotation: 2, Outputs: []proto.RandROutput{outputID}}, proto.BadMatch)
	c.fail(&proto.RandRSelectInputRequest{Window: root, Enable: 1 << 8}, proto.BadValue)

	var info proto.RandRGetScreenInfoReply

	c.reply(&proto.RandRGetScreenInfoRequest{Window: root}, &info)
	if len(info.Sizes) != 1 || info.Sizes[0].Width != 200 || info.Rate != 60 || info.NInfo != 2 || !slices.Equal(info.Rates[0].Rates, []uint16{60}) {
		t.Fatalf("GetScreenInfo %+v", info)
	}

	w := c.window(root, 0, 0, 80, 60, proto.EventMaskStructureNotify)
	c.ok(&proto.ChangePropertyRequest{
		Window: w, Property: c.atom("_NET_WM_STATE"), Type: proto.AtomATOM, Format: 32, DataLen: 1, Data: c.order.AppendUint32(nil, uint32(c.atom("_NET_WM_STATE_FULLSCREEN"))),
	})
	c.ok(&proto.MapWindowRequest{Window: w})
	c.sync()
	c.events = nil

	watcher := dial(t, s, binary.LittleEndian, nil)
	watcher.selectInput(root, proto.EventMaskStructureNotify)

	gone := watcher.window(root, 0, 0, 5, 5, 0)
	watcher.ok(&proto.RandRSelectInputRequest{Window: gone, Enable: proto.RandRNotifyMaskScreenChange})
	watcher.ok(&proto.DestroyWindowRequest{Window: gone})

	asked := watcher.window(root, 0, 0, 5, 5, 0)
	watcher.ok(&proto.RandRSelectInputRequest{Window: root, Enable: proto.RandRNotifyMaskScreenChange})
	watcher.ok(&proto.RandRSelectInputRequest{Window: root})
	watcher.ok(&proto.RandRSelectInputRequest{
		Window: asked, Enable: proto.RandRNotifyMaskScreenChange | proto.RandRNotifyMaskCrtcChange | proto.RandRNotifyMaskOutputChange | proto.RandRNotifyMaskResourceChange,
	})
	watcher.sync()

	s.Resize(320, 240)

	watcher.input(&proto.ConfigureNotifyEvent{Event: root, Window: root, Width: 320, Height: 240})
	watcher.input(&proto.RandRScreenChangeNotifyEvent{
		Rotation: 1, Root: root, RequestWindow: asked, SizeID: 1, Width: 320, Height: 240, Mwidth: s.mm(320), Mheight: s.mm(240),
	})

	union := func(body interface{ Write(*proto.Writer) }) (u proto.RandRNotifyData) {
		wr := proto.NewWriter(watcher.order)
		body.Write(wr)
		copy(u[:], wr.B)

		return u
	}

	notify := func(code uint8, body interface{ Write(*proto.Writer) }) {
		t.Helper()
		watcher.sync()

		if len(watcher.events) == 0 {
			t.Fatalf("no RANDR notify %d", code)
		}

		p := slices.Clone(watcher.events[0])
		watcher.events = watcher.events[1:]
		clear(p[4:8])

		if code == proto.RandRNotifyOutputChange {
			clear(p[8:12])
		}

		want := proto.NewWriter(watcher.order)
		(&proto.RandRNotifyEvent{SubCode: code, U: union(body)}).Encode(want, 0)
		clear(p[2:4])

		if !bytes.Equal(p, want.B) {
			t.Fatalf("RANDR notify %d\n got % x\nwant % x", code, p, want.B)
		}
	}

	notify(proto.RandRNotifyCrtcChange, &proto.RandRCrtcChange{Window: asked, Crtc: crtcID, Mode: modeBase + 1, Rotation: 1, Width: 320, Height: 240})
	notify(proto.RandRNotifyOutputChange, &proto.RandROutputChange{Window: asked, Output: outputID, Crtc: crtcID, Mode: modeBase + 1, Rotation: 1})
	notify(proto.RandRNotifyResourceChange, &proto.RandRResourceChange{Window: asked})

	var geometry proto.GetGeometryReply

	c.reply(&proto.GetGeometryRequest{Drawable: proto.Drawable(root)}, &geometry)
	if geometry.Width != 320 || geometry.Height != 240 {
		t.Fatalf("root after Resize %+v", geometry)
	}

	c.reply(&proto.GetGeometryRequest{Drawable: proto.Drawable(w)}, &geometry)
	if geometry.Width != 320 || geometry.Height != 240 {
		t.Fatalf("fullscreen window after Resize %+v", geometry)
	}

	c.reply(&proto.RandRGetScreenResourcesCurrentRequest{Window: root}, &res)
	c.reply(&proto.RandRGetCrtcInfoRequest{Crtc: crtcID}, &crtc)
	c.reply(&proto.RandRGetOutputInfoRequest{Output: outputID}, &output)

	if len(res.Modes) != 2 || string(res.Names) != "200x100320x240" || crtc.Mode != modeBase+1 || crtc.Width != 320 ||
		!slices.Equal(output.Modes, []proto.RandRMode{modeBase + 1, modeBase}) {
		t.Fatalf("after Resize: %+v\n%+v\n%+v", res, crtc, output)
	}

	if px := c.pixels(proto.Drawable(root), 310, 230, 1, 1); len(px) != 1 {
		t.Fatalf("GetImage in the new area %v", px)
	}

	s.Resize(200, 100)
	c.reply(&proto.RandRGetScreenResourcesCurrentRequest{Window: root}, &res)
	c.reply(&proto.RandRGetCrtcInfoRequest{Crtc: crtcID}, &crtc)

	if len(res.Modes) != 2 || crtc.Mode != modeBase || s.fb.width != 200 {
		t.Fatalf("after shrinking back: %+v\n%+v", res, crtc)
	}

	s.Motion(500, 500)
	if x, y := s.Pointer(); x != 199 || y != 99 {
		t.Fatalf("pointer at %d,%d", x, y)
	}
}

func TestSync(t *testing.T) {
	s := New(Config{Width: 100, Height: 100})
	c := dial(t, s, binary.LittleEndian, nil)
	d := dial(t, s, binary.BigEndian, nil)
	root := c.setup.Roots[0].Root

	wide := func(v int64) proto.SyncInt64 { return proto.SyncInt64{Hi: int32(v >> 32), Lo: uint32(v)} }

	waiting := func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()

		for _, o := range s.clients {
			if o != nil && o.await != nil {
				return true
			}
		}

		return false
	}

	blocked := func(what string) {
		t.Helper()

		for range 200 {
			if waiting() {
				return
			}

			time.Sleep(time.Millisecond)
		}

		t.Fatalf("%s: the client is not waiting", what)
	}

	var ext proto.QueryExtensionReply

	c.reply(&proto.QueryExtensionRequest{Name: proto.SyncName}, &ext)

	if !ext.Present || ext.MajorOpcode != proto.SyncMajorOpcode || ext.FirstEvent != proto.SyncFirstEvent || ext.FirstError != proto.SyncFirstError {
		t.Fatalf("extension %+v", ext)
	}

	var version proto.SyncInitializeReply

	c.reply(&proto.SyncInitializeRequest{DesiredMajorVersion: 3, DesiredMinorVersion: 1}, &version)

	if version.MajorVersion != 3 || version.MinorVersion != 1 {
		t.Fatalf("version %+v", version)
	}

	var system proto.SyncListSystemCountersReply

	c.reply(&proto.SyncListSystemCountersRequest{}, &system)

	if len(system.Counters) != 2 || system.Counters[0].Name != "SERVERTIME" || system.Counters[1].Name != "IDLETIME" {
		t.Fatalf("system counters %+v", system.Counters)
	}

	serverTime, idleTime := system.Counters[0].Counter, system.Counters[1].Counter

	c.fail(&proto.SyncSetCounterRequest{Counter: serverTime}, proto.BadAccess)
	c.fail(&proto.SyncDestroyCounterRequest{Counter: idleTime}, proto.BadAccess)

	value := func(id proto.SyncCounter) int64 {
		t.Helper()

		var reply proto.SyncQueryCounterReply

		c.reply(&proto.SyncQueryCounterRequest{Counter: id}, &reply)

		return int64(reply.CounterValue.Hi)<<32 | int64(reply.CounterValue.Lo)
	}

	counter := proto.SyncCounter(c.id())
	c.ok(&proto.SyncCreateCounterRequest{Id: counter, InitialValue: wide(5)})
	c.fail(&proto.SyncCreateCounterRequest{Id: counter}, proto.BadIDChoice)
	c.fail(&proto.SyncQueryCounterRequest{Counter: proto.SyncCounter(root)}, proto.SyncBadCounter)
	c.ok(&proto.SyncChangeCounterRequest{Counter: counter, Amount: wide(3)})
	c.fail(&proto.SyncChangeCounterRequest{Counter: counter, Amount: wide(math.MaxInt64)}, proto.BadValue)

	if v := value(counter); v != 8 {
		t.Fatalf("counter %d", v)
	}

	all := uint32(proto.SyncCACounter | proto.SyncCAValue | proto.SyncCATestType | proto.SyncCADelta)

	alarm := proto.SyncAlarm(c.id())
	c.fail(&proto.SyncCreateAlarmRequest{Id: alarm, ValueMask: all, Counter: counter, Value: wide(10), TestType: proto.SyncTESTTYPEPositiveComparison, Delta: wide(-1)}, proto.BadMatch)
	c.fail(&proto.SyncCreateAlarmRequest{Id: alarm, ValueMask: proto.SyncCAValueType | proto.SyncCAValue, ValueType: proto.SyncVALUETYPERelative}, proto.BadMatch)
	c.ok(&proto.SyncCreateAlarmRequest{Id: alarm, ValueMask: all, Counter: counter, Value: wide(10), TestType: proto.SyncTESTTYPEPositiveComparison, Delta: wide(5)})
	c.quiet()

	d.ok(&proto.SyncChangeAlarmRequest{Id: alarm, ValueMask: proto.SyncCAEvents, Events: 1})

	c.ok(&proto.SyncSetCounterRequest{Counter: counter, Value: wide(22)})

	fired := &proto.SyncAlarmNotifyEvent{Alarm: alarm, CounterValue: wide(22), AlarmValue: wide(10), State: proto.SyncALARMSTATEActive}
	c.input(fired)
	d.input(fired)

	var query proto.SyncQueryAlarmReply

	c.reply(&proto.SyncQueryAlarmRequest{Alarm: alarm}, &query)

	if query.Trigger.Counter != counter || query.Trigger.WaitValue != wide(25) || query.Delta != wide(5) || !query.Events || query.State != proto.SyncALARMSTATEActive {
		t.Fatalf("alarm %+v", query)
	}

	c.ok(&proto.SyncChangeAlarmRequest{Id: alarm, ValueMask: proto.SyncCADelta | proto.SyncCAValue, Value: wide(22)})
	c.input(&proto.SyncAlarmNotifyEvent{Alarm: alarm, CounterValue: wide(22), AlarmValue: wide(22), State: proto.SyncALARMSTATEInactive})
	d.input(&proto.SyncAlarmNotifyEvent{Alarm: alarm, CounterValue: wide(22), AlarmValue: wide(22), State: proto.SyncALARMSTATEInactive})
	c.ok(&proto.SyncSetCounterRequest{Counter: counter, Value: wide(30)})
	c.quiet()

	c.ok(&proto.SyncChangeAlarmRequest{Id: alarm, ValueMask: proto.SyncCATestType | proto.SyncCAValue, Value: wide(40), TestType: proto.SyncTESTTYPEPositiveTransition})
	c.ok(&proto.SyncSetCounterRequest{Counter: counter, Value: wide(40)})
	c.input(&proto.SyncAlarmNotifyEvent{Alarm: alarm, CounterValue: wide(40), AlarmValue: wide(40), State: proto.SyncALARMSTATEActive})
	d.input(&proto.SyncAlarmNotifyEvent{Alarm: alarm, CounterValue: wide(40), AlarmValue: wide(40), State: proto.SyncALARMSTATEActive})
	c.ok(&proto.SyncSetCounterRequest{Counter: counter, Value: wide(41)})
	c.quiet()

	d.fail(&proto.SyncAwaitRequest{}, proto.BadValue)
	d.fail(&proto.SyncAwaitRequest{WaitList: []proto.SyncWaitcondition{{}}}, proto.SyncBadCounter)

	d.send(&proto.SyncAwaitRequest{WaitList: []proto.SyncWaitcondition{
		{Trigger: proto.SyncTrigger{Counter: counter, WaitValue: wide(50), TestType: proto.SyncTESTTYPEPositiveComparison}, EventThreshold: wide(10)},
		{Trigger: proto.SyncTrigger{Counter: counter, WaitType: proto.SyncVALUETYPERelative, WaitValue: wide(4), TestType: proto.SyncTESTTYPEPositiveComparison}},
	}})
	blocked("Await")

	c.ok(&proto.SyncSetCounterRequest{Counter: counter, Value: wide(44)})

	if !waiting() {
		t.Fatal("Await ended below both test values")
	}

	c.ok(&proto.SyncSetCounterRequest{Counter: counter, Value: wide(51)})
	d.input(&proto.SyncCounterNotifyEvent{Counter: counter, WaitValue: wide(45), CounterValue: wide(51)})
	d.quiet()

	d.send(&proto.SyncAwaitRequest{WaitList: []proto.SyncWaitcondition{
		{Trigger: proto.SyncTrigger{Counter: counter, WaitValue: wide(100), TestType: proto.SyncTESTTYPEPositiveComparison}},
	}})
	blocked("Await before the counter is destroyed")

	c.ok(&proto.SyncDestroyCounterRequest{Counter: counter})
	d.input(&proto.SyncAlarmNotifyEvent{Alarm: alarm, CounterValue: wide(51), AlarmValue: wide(40), State: proto.SyncALARMSTATEInactive})
	d.input(&proto.SyncCounterNotifyEvent{Counter: counter, WaitValue: wide(100), CounterValue: wide(51), Destroyed: true})
	c.input(&proto.SyncAlarmNotifyEvent{Alarm: alarm, CounterValue: wide(51), AlarmValue: wide(40), State: proto.SyncALARMSTATEInactive})
	c.ok(&proto.SyncDestroyAlarmRequest{Alarm: alarm})
	c.input(&proto.SyncAlarmNotifyEvent{Alarm: alarm, AlarmValue: wide(40), State: proto.SyncALARMSTATEDestroyed})
	d.input(&proto.SyncAlarmNotifyEvent{Alarm: alarm, AlarmValue: wide(40), State: proto.SyncALARMSTATEDestroyed})
	c.fail(&proto.SyncQueryAlarmRequest{Alarm: alarm}, proto.SyncBadAlarm)

	before := value(serverTime)

	timed := proto.SyncAlarm(c.id())
	c.ok(&proto.SyncCreateAlarmRequest{
		Id: timed, ValueMask: all | proto.SyncCAValueType, Counter: serverTime, ValueType: proto.SyncVALUETYPERelative, Value: wide(30),
		TestType: proto.SyncTESTTYPEPositiveComparison,
	})
	c.quiet()
	time.Sleep(120 * time.Millisecond)

	if len(c.events) != 0 {
		t.Fatal("an event arrived unread")
	}

	c.sync()

	if len(c.events) != 1 {
		t.Fatalf("%d events from the SERVERTIME alarm", len(c.events))
	}

	tick := &proto.SyncAlarmNotifyEvent{}
	tick.Decode(proto.NewReader(c.order, c.events[0]))
	c.events = nil

	at := int64(tick.AlarmValue.Hi)<<32 | int64(tick.AlarmValue.Lo)
	if now := int64(tick.CounterValue.Hi)<<32 | int64(tick.CounterValue.Lo); tick.Alarm != timed || tick.State != proto.SyncALARMSTATEInactive || at < before+30 || now < at {
		t.Fatalf("SERVERTIME alarm %+v, armed at %d", tick, before)
	}

	c.ok(&proto.SyncDestroyAlarmRequest{Alarm: timed})
	c.events = nil

	idle := proto.SyncAlarm(c.id())
	c.ok(&proto.SyncCreateAlarmRequest{Id: idle, ValueMask: all, Counter: idleTime, Value: wide(5), TestType: proto.SyncTESTTYPENegativeTransition})
	time.Sleep(30 * time.Millisecond)
	c.quiet()
	s.Motion(3, 3)
	c.input(&proto.SyncAlarmNotifyEvent{Alarm: idle, AlarmValue: wide(5), State: proto.SyncALARMSTATEActive})

	if v := value(idleTime); v > 25 {
		t.Fatalf("idle for %d ms right after input", v)
	}

	fence := proto.SyncFence(c.id())
	c.fail(&proto.SyncCreateFenceRequest{Drawable: proto.Drawable(fence), Fence: fence}, proto.BadDrawable)
	c.ok(&proto.SyncCreateFenceRequest{Drawable: proto.Drawable(root), Fence: fence})
	c.fail(&proto.SyncResetFenceRequest{Fence: fence}, proto.BadMatch)
	d.fail(&proto.SyncAwaitFenceRequest{FenceList: []proto.SyncFence{proto.SyncFence(root)}}, proto.SyncBadFence)

	d.send(&proto.SyncAwaitFenceRequest{FenceList: []proto.SyncFence{fence}})
	blocked("AwaitFence")

	c.ok(&proto.SyncTriggerFenceRequest{Fence: fence})

	var triggered proto.SyncQueryFenceReply

	d.reply(&proto.SyncQueryFenceRequest{Fence: fence}, &triggered)

	if !triggered.Triggered || waiting() {
		t.Fatalf("fence %+v, waiting %v", triggered, waiting())
	}

	d.ok(&proto.SyncAwaitFenceRequest{FenceList: []proto.SyncFence{fence}})
	c.ok(&proto.SyncResetFenceRequest{Fence: fence})

	var priority proto.SyncGetPriorityReply

	c.ok(&proto.SyncSetPriorityRequest{Id: uint32(fence), Priority: -3})
	c.reply(&proto.SyncGetPriorityRequest{}, &priority)

	if priority.Priority != -3 {
		t.Fatalf("priority %d", priority.Priority)
	}

	d.send(&proto.SyncAwaitFenceRequest{FenceList: []proto.SyncFence{fence}})
	blocked("AwaitFence before the owner leaves")
	c.conn.Close()

	d.fail(&proto.SyncQueryFenceRequest{Fence: fence}, proto.SyncBadFence)
}

func TestComposite(t *testing.T) {
	s := New(Config{Width: 40, Height: 30})
	c := dial(t, s, binary.LittleEndian, nil)
	m := dial(t, s, binary.LittleEndian, nil)
	root := c.setup.Roots[0].Root
	colors := map[uint32]byte{0: '.', 0x111111: 'a', 0x222222: 'b', 0xffffff: '#'}

	var version proto.CompositeQueryVersionReply

	m.reply(&proto.CompositeQueryVersionRequest{ClientMinorVersion: 9}, &version)
	if version.MajorVersion != 0 || version.MinorVersion != 4 {
		t.Fatalf("version %+v", version)
	}

	a := proto.Window(c.id())
	c.ok(&proto.CreateWindowRequest{Wid: a, Parent: root, X: 1, Y: 1, Width: 4, Height: 2, BorderWidth: 1,
		ValueMask: proto.CWBackPixel | proto.CWBorderPixel | proto.CWEventMask, BackgroundPixel: 0x111111, BorderPixel: 0xffffff,
		EventMask: proto.EventMaskExposure})
	c.ok(&proto.MapWindowRequest{Window: a})
	c.event(&proto.ExposeEvent{Window: a, Width: 4, Height: 2})

	shown := "" +
		"........\n" +
		".######.\n" +
		".#aaaa#.\n" +
		".#aaaa#.\n" +
		".######.\n" +
		"........"
	same(t, "before", c.picture(proto.Drawable(root), 0, 0, 8, 6, colors), shown)

	m.fail(&proto.CompositeRedirectWindowRequest{Window: root, Update: proto.CompositeRedirectManual}, proto.BadMatch)
	m.fail(&proto.CompositeRedirectSubwindowsRequest{Window: root, Update: 2}, proto.BadValue)
	m.fail(&proto.CompositeNameWindowPixmapRequest{Window: a, Pixmap: proto.Pixmap(m.id())}, proto.BadMatch)
	m.ok(&proto.CompositeRedirectSubwindowsRequest{Window: root, Update: proto.CompositeRedirectManual})
	c.fail(&proto.CompositeRedirectSubwindowsRequest{Window: root, Update: proto.CompositeRedirectManual}, proto.BadAccess)
	c.fail(&proto.CompositeRedirectWindowRequest{Window: a, Update: proto.CompositeRedirectManual}, proto.BadAccess)
	c.fail(&proto.CompositeUnredirectSubwindowsRequest{Window: root, Update: proto.CompositeRedirectManual}, proto.BadValue)
	c.event(&proto.ExposeEvent{Window: a, Width: 4, Height: 2})

	g := c.gc(proto.Drawable(a), proto.GCForeground, proto.CreateGCRequest{Foreground: 0x222222})
	c.ok(&proto.PolyFillRectangleRequest{Drawable: proto.Drawable(a), Gc: g, Rectangles: []proto.Rectangle{{X: 1, Width: 2, Height: 1}}})

	same(t, "the screen keeps what it had", c.picture(proto.Drawable(root), 0, 0, 8, 6, colors), shown)
	same(t, "the window has its own pixels", c.picture(proto.Drawable(a), 0, 0, 4, 2, colors), "abba\naaaa")

	pm := proto.Pixmap(m.id())
	m.ok(&proto.CompositeNameWindowPixmapRequest{Window: a, Pixmap: pm})

	stored := "" +
		"######\n" +
		"#abba#\n" +
		"#aaaa#\n" +
		"######"
	same(t, "the named pixmap", m.picture(proto.Drawable(pm), 0, 0, 6, 4, colors), stored)

	var clip proto.XFixesQueryVersionReply

	m.reply(&proto.XFixesQueryVersionRequest{ClientMajorVersion: 6}, &clip)

	border := proto.XFixesRegion(m.id())
	m.ok(&proto.CompositeCreateRegionFromBorderClipRequest{Region: border, Window: a})

	var fetched proto.XFixesFetchRegionReply

	m.reply(&proto.XFixesFetchRegionRequest{Region: border}, &fetched)
	if want := (proto.Rectangle{X: -1, Y: -1, Width: 6, Height: 4}); fetched.Extents != want {
		t.Fatalf("border clip %+v", fetched.Extents)
	}

	mg := m.gc(proto.Drawable(root), proto.GCSubwindowMode, proto.CreateGCRequest{SubwindowMode: proto.SubwindowModeIncludeInferiors})
	m.ok(&proto.CopyAreaRequest{SrcDrawable: proto.Drawable(pm), DstDrawable: proto.Drawable(root), Gc: mg, DstX: 2, DstY: 1, Width: 6, Height: 4})
	same(t, "painted by the manager", c.picture(proto.Drawable(root), 0, 0, 8, 6, colors), ""+
		"........\n"+
		".#######\n"+
		".##abba#\n"+
		".##aaaa#\n"+
		".#######\n"+
		"........")

	c.ok(&proto.ConfigureWindowRequest{Window: a, ValueMask: proto.ConfigWindowWidth, Width: 5})
	c.event(&proto.ExposeEvent{Window: a, Width: 5, Height: 2})
	same(t, "the old pixmap outlives the resize", m.picture(proto.Drawable(pm), 0, 0, 6, 4, colors), stored)
	m.fail(&proto.GetImageRequest{Format: proto.ImageFormatZPixmap, Drawable: proto.Drawable(pm), Width: 7, Height: 4}, proto.BadMatch)
	m.ok(&proto.FreePixmapRequest{Pixmap: pm})
	m.ok(&proto.CompositeNameWindowPixmapRequest{Window: a, Pixmap: pm})
	same(t, "the new pixmap", m.picture(proto.Drawable(pm), 0, 0, 7, 4, colors), ""+
		"#######\n"+
		"#aaaaa#\n"+
		"#aaaaa#\n"+
		"#######")
	c.ok(&proto.ConfigureWindowRequest{Window: a, ValueMask: proto.ConfigWindowWidth, Width: 4})
	c.event(&proto.ExposeEvent{Window: a, Width: 4, Height: 2})

	c.ok(&proto.ChangeWindowAttributesRequest{Window: a, ValueMask: proto.CWBitGravity, BitGravity: proto.GravityNorthWest})
	c.ok(&proto.PolyFillRectangleRequest{Drawable: proto.Drawable(a), Gc: g, Rectangles: []proto.Rectangle{{X: 1, Width: 2, Height: 1}}})
	c.ok(&proto.ConfigureWindowRequest{Window: a, ValueMask: proto.ConfigWindowWidth | proto.ConfigWindowHeight, Width: 6, Height: 3})
	c.event(&proto.ExposeEvent{Window: a, X: 4, Width: 2, Height: 2, Count: 1})
	c.event(&proto.ExposeEvent{Window: a, Y: 2, Width: 6, Height: 1})
	m.ok(&proto.FreePixmapRequest{Pixmap: pm})
	m.ok(&proto.CompositeNameWindowPixmapRequest{Window: a, Pixmap: pm})
	same(t, "contents kept over a resize", m.picture(proto.Drawable(pm), 0, 0, 8, 5, colors), ""+
		"########\n"+
		"#abbaaa#\n"+
		"#aaaaaa#\n"+
		"#aaaaaa#\n"+
		"########")
	c.ok(&proto.ConfigureWindowRequest{Window: a, ValueMask: proto.ConfigWindowWidth | proto.ConfigWindowHeight, Width: 4, Height: 2})
	m.ok(&proto.FreePixmapRequest{Pixmap: pm})
	m.ok(&proto.CompositeNameWindowPixmapRequest{Window: a, Pixmap: pm})
	same(t, "contents kept when shrinking", m.picture(proto.Drawable(pm), 0, 0, 6, 4, colors), stored)
	c.quiet()
	c.ok(&proto.ChangeWindowAttributesRequest{Window: a, ValueMask: proto.CWBitGravity, BitGravity: proto.GravityBitForget})
	c.ok(&proto.ClearAreaRequest{Window: a})

	m.ok(&proto.CompositeUnredirectSubwindowsRequest{Window: root, Update: proto.CompositeRedirectManual})
	c.event(&proto.ExposeEvent{Window: a, Width: 4, Height: 2})
	same(t, "back on the screen", c.picture(proto.Drawable(root), 0, 0, 8, 6, colors), shown)
	m.fail(&proto.CompositeNameWindowPixmapRequest{Window: a, Pixmap: proto.Pixmap(m.id())}, proto.BadMatch)

	c.ok(&proto.ClearAreaRequest{Window: root, Width: 8, Height: 6})
	c.ok(&proto.CompositeRedirectWindowRequest{Window: a, Update: proto.CompositeRedirectAutomatic})
	c.event(&proto.ExposeEvent{Window: a, Width: 4, Height: 2})
	same(t, "automatic", c.picture(proto.Drawable(root), 0, 0, 8, 6, colors), shown)

	c.ok(&proto.PolyFillRectangleRequest{Drawable: proto.Drawable(a), Gc: g, Rectangles: []proto.Rectangle{{X: 3, Y: 1, Width: 5, Height: 1}}})
	same(t, "automatic drawing reaches the screen", c.picture(proto.Drawable(root), 0, 0, 8, 6, colors), ""+
		"........\n"+
		".######.\n"+
		".#aaaa#.\n"+
		".#aaab#.\n"+
		".######.\n"+
		"........")

	c.ok(&proto.ConfigureWindowRequest{Window: a, ValueMask: proto.ConfigWindowX, X: 2})
	same(t, "automatic window moved with its pixels", c.picture(proto.Drawable(root), 0, 0, 8, 6, colors), ""+
		"........\n"+
		"..######\n"+
		"..#aaaa#\n"+
		"..#aaab#\n"+
		"..######\n"+
		"........")
	c.quiet()

	m.ok(&proto.CompositeRedirectWindowRequest{Window: a, Update: proto.CompositeRedirectManual})
	m.conn.Close()
	c.ok(&proto.CompositeUnredirectWindowRequest{Window: a, Update: proto.CompositeRedirectAutomatic})
	c.fail(&proto.CompositeUnredirectWindowRequest{Window: a, Update: proto.CompositeRedirectAutomatic}, proto.BadValue)
	c.event(&proto.ExposeEvent{Window: a, Width: 4, Height: 2})
	c.fail(&proto.CompositeNameWindowPixmapRequest{Window: a, Pixmap: proto.Pixmap(c.id())}, proto.BadMatch)

	var overlay proto.CompositeGetOverlayWindowReply

	c.fail(&proto.CompositeReleaseOverlayWindowRequest{Window: root}, proto.BadMatch)
	c.selectInput(root, proto.EventMaskSubstructureNotify)
	c.reply(&proto.CompositeGetOverlayWindowRequest{Window: root}, &overlay)
	c.event(&proto.CreateNotifyEvent{Parent: root, Window: overlay.OverlayWin, Width: 40, Height: 30, OverrideRedirect: true})
	c.event(&proto.MapNotifyEvent{Event: root, Window: overlay.OverlayWin, OverrideRedirect: true})
	c.ok(&proto.CompositeRedirectWindowRequest{Window: overlay.OverlayWin, Update: proto.CompositeRedirectManual})
	c.fail(&proto.CompositeNameWindowPixmapRequest{Window: overlay.OverlayWin, Pixmap: proto.Pixmap(c.id())}, proto.BadMatch)

	late := c.window(root, 0, 0, 3, 3, 0)
	c.event(&proto.CreateNotifyEvent{Parent: root, Window: late, Width: 3, Height: 3})
	c.ok(&proto.MapWindowRequest{Window: late})
	c.event(&proto.MapNotifyEvent{Event: root, Window: late})

	var tree proto.QueryTreeReply

	c.reply(&proto.QueryTreeRequest{Window: root}, &tree)
	if want := []proto.Window{a, late, overlay.OverlayWin}; !slices.Equal(tree.Children, want) {
		t.Fatalf("children %v, want %v", tree.Children, want)
	}

	s.Resize(50, 35)

	var geometry proto.GetGeometryReply

	c.reply(&proto.GetGeometryRequest{Drawable: proto.Drawable(overlay.OverlayWin)}, &geometry)
	if geometry.Width != 50 || geometry.Height != 35 {
		t.Fatalf("overlay %dx%d after the resize", geometry.Width, geometry.Height)
	}

	c.ok(&proto.CompositeReleaseOverlayWindowRequest{Window: root})
	c.fail(&proto.GetGeometryRequest{Drawable: proto.Drawable(overlay.OverlayWin)}, proto.BadDrawable)
	c.fail(&proto.CompositeReleaseOverlayWindowRequest{Window: root}, proto.BadMatch)
}

func TestDamage(t *testing.T) {
	s := New(Config{Width: 40, Height: 30})
	c := dial(t, s, binary.BigEndian, nil)
	root := c.setup.Roots[0].Root

	var version proto.DamageQueryVersionReply

	c.reply(&proto.DamageQueryVersionRequest{ClientMajorVersion: 1, ClientMinorVersion: 5}, &version)
	if version.MajorVersion != 1 || version.MinorVersion != 1 {
		t.Fatalf("version %+v", version)
	}

	var fixes proto.XFixesQueryVersionReply

	c.reply(&proto.XFixesQueryVersionRequest{ClientMajorVersion: 6}, &fixes)

	notify := func(want proto.DamageNotifyEvent) {
		t.Helper()

		if len(c.events) == 0 {
			c.sync()
		}

		if len(c.events) == 0 {
			t.Fatalf("no event, want %+v", want)
		}

		got, ok := newEvent(c.events[0]).(*proto.DamageNotifyEvent)
		if !ok {
			t.Fatalf("event %d, want DamageNotify", c.events[0][0])
		}

		got.Decode(proto.NewReader(c.order, c.events[0]))
		c.events = c.events[1:]

		if got.Timestamp == 0 {
			t.Fatal("no timestamp")
		}

		got.Timestamp = 0
		if *got != want {
			t.Fatalf("event\n got %+v\nwant %+v", *got, want)
		}
	}

	region := func(rects ...proto.Rectangle) proto.XFixesRegion {
		id := proto.XFixesRegion(c.id())
		c.ok(&proto.XFixesCreateRegionRequest{Region: id, Rectangles: rects})

		return id
	}

	fetch := func(what string, id proto.XFixesRegion, want ...proto.Rectangle) {
		t.Helper()

		var reply proto.XFixesFetchRegionReply

		c.reply(&proto.XFixesFetchRegionRequest{Region: id}, &reply)
		if !slices.Equal(reply.Rectangles, want) {
			t.Fatalf("%s: rectangles %+v", what, reply.Rectangles)
		}
	}

	w := proto.Window(c.id())
	c.ok(&proto.CreateWindowRequest{Wid: w, Parent: root, X: 5, Y: 4, Width: 20, Height: 10, ValueMask: proto.CWBackPixel, BackgroundPixel: 0x111111})
	c.ok(&proto.MapWindowRequest{Window: w})

	child := proto.Window(c.id())
	c.ok(&proto.CreateWindowRequest{Wid: child, Parent: w, X: 10, Y: 5, Width: 4, Height: 4})
	c.ok(&proto.MapWindowRequest{Window: child})

	g := c.gc(proto.Drawable(w), proto.GCForeground, proto.CreateGCRequest{Foreground: 0x222222})
	fill := func(d proto.Drawable, x, y int16, width, height uint16) {
		t.Helper()
		c.ok(&proto.PolyFillRectangleRequest{Drawable: d, Gc: g, Rectangles: []proto.Rectangle{{X: x, Y: y, Width: width, Height: height}}})
	}

	c.fail(&proto.DamageCreateRequest{Damage: proto.DamageDamage(c.id()), Drawable: proto.Drawable(w), Level: 4}, proto.BadValue)
	c.fail(&proto.DamageCreateRequest{Damage: proto.DamageDamage(c.id()), Drawable: 0x999, Level: 0}, proto.BadDrawable)
	c.fail(&proto.DamageDestroyRequest{Damage: 0x999}, proto.DamageBadDamage)

	geometry := proto.Rectangle{X: 5, Y: 4, Width: 20, Height: 10}

	some := proto.DamageDamage(c.id())
	c.ok(&proto.DamageCreateRequest{Damage: some, Drawable: proto.Drawable(w), Level: proto.DamageReportLevelNonEmpty})
	notify(proto.DamageNotifyEvent{Level: proto.DamageReportLevelNonEmpty, Drawable: proto.Drawable(w), Damage: some,
		Area: proto.Rectangle{Width: 20, Height: 10}, Geometry: geometry})
	c.ok(&proto.DamageSubtractRequest{Damage: some})

	fill(proto.Drawable(w), 2, 2, 5, 3)
	notify(proto.DamageNotifyEvent{Level: proto.DamageReportLevelNonEmpty, Drawable: proto.Drawable(w), Damage: some,
		Area: proto.Rectangle{Width: 20, Height: 10}, Geometry: geometry})
	fill(proto.Drawable(w), 1, 1, 2, 2)
	fill(proto.Drawable(child), 1, 1, 9, 2)
	c.quiet()

	parts := region()
	c.ok(&proto.DamageSubtractRequest{Damage: some, Parts: parts})
	fetch("everything drawn, the child's drawing included", parts,
		proto.Rectangle{X: 1, Y: 1, Width: 2, Height: 1}, proto.Rectangle{X: 1, Y: 2, Width: 6, Height: 1},
		proto.Rectangle{X: 2, Y: 3, Width: 5, Height: 2}, proto.Rectangle{X: 11, Y: 6, Width: 3, Height: 2})

	fill(proto.Drawable(w), 30, 30, 5, 5)
	c.quiet()
	fill(proto.Drawable(w), 0, 0, 1, 1)
	notify(proto.DamageNotifyEvent{Level: proto.DamageReportLevelNonEmpty, Drawable: proto.Drawable(w), Damage: some,
		Area: proto.Rectangle{Width: 20, Height: 10}, Geometry: geometry})

	c.ok(&proto.DamageSubtractRequest{Damage: some, Repair: region(proto.Rectangle{Width: 1, Height: 1})})
	c.quiet()
	fill(proto.Drawable(w), 0, 0, 2, 1)
	notify(proto.DamageNotifyEvent{Level: proto.DamageReportLevelNonEmpty, Drawable: proto.Drawable(w), Damage: some,
		Area: proto.Rectangle{Width: 20, Height: 10}, Geometry: geometry})
	c.ok(&proto.DamageSubtractRequest{Damage: some, Repair: region(proto.Rectangle{Width: 1, Height: 1}), Parts: parts})
	fetch("the repaired part", parts, proto.Rectangle{Width: 1, Height: 1})
	notify(proto.DamageNotifyEvent{Level: proto.DamageReportLevelNonEmpty, Drawable: proto.Drawable(w), Damage: some,
		Area: proto.Rectangle{Width: 20, Height: 10}, Geometry: geometry})
	c.ok(&proto.DamageDestroyRequest{Damage: some})
	c.fail(&proto.DamageDestroyRequest{Damage: some}, proto.DamageBadDamage)

	pm := proto.Pixmap(c.id())
	c.ok(&proto.CreatePixmapRequest{Pid: pm, Drawable: proto.Drawable(root), Width: 8, Height: 8, Depth: 24})

	whole := proto.Rectangle{Width: 8, Height: 8}
	delta := proto.DamageDamage(c.id())
	c.ok(&proto.DamageCreateRequest{Damage: delta, Drawable: proto.Drawable(pm), Level: proto.DamageReportLevelDeltaRectangles})
	fill(proto.Drawable(pm), 1, 1, 2, 2)
	notify(proto.DamageNotifyEvent{Level: proto.DamageReportLevelDeltaRectangles, Drawable: proto.Drawable(pm), Damage: delta,
		Area: proto.Rectangle{X: 1, Y: 1, Width: 2, Height: 2}, Geometry: whole})
	fill(proto.Drawable(pm), 1, 1, 2, 2)
	c.quiet()
	fill(proto.Drawable(pm), 2, 2, 2, 2)
	notify(proto.DamageNotifyEvent{Level: proto.DamageReportLevelDeltaRectangles | 0x80, Drawable: proto.Drawable(pm), Damage: delta,
		Area: proto.Rectangle{X: 3, Y: 2, Width: 1, Height: 1}, Geometry: whole})
	notify(proto.DamageNotifyEvent{Level: proto.DamageReportLevelDeltaRectangles, Drawable: proto.Drawable(pm), Damage: delta,
		Area: proto.Rectangle{X: 2, Y: 3, Width: 2, Height: 1}, Geometry: whole})

	c.ok(&proto.DamageSubtractRequest{Damage: delta, Repair: region(proto.Rectangle{Width: 8, Height: 3})})
	notify(proto.DamageNotifyEvent{Level: proto.DamageReportLevelDeltaRectangles, Drawable: proto.Drawable(pm), Damage: delta,
		Area: proto.Rectangle{X: 2, Y: 3, Width: 2, Height: 1}, Geometry: whole})
	c.ok(&proto.DamageDestroyRequest{Damage: delta})

	box := proto.DamageDamage(c.id())
	c.ok(&proto.DamageCreateRequest{Damage: box, Drawable: proto.Drawable(pm), Level: proto.DamageReportLevelBoundingBox})
	fill(proto.Drawable(pm), 1, 1, 2, 2)
	notify(proto.DamageNotifyEvent{Level: proto.DamageReportLevelBoundingBox, Drawable: proto.Drawable(pm), Damage: box,
		Area: proto.Rectangle{X: 1, Y: 1, Width: 2, Height: 2}, Geometry: whole})
	fill(proto.Drawable(pm), 2, 2, 1, 1)
	c.quiet()
	fill(proto.Drawable(pm), 5, 6, 1, 1)
	notify(proto.DamageNotifyEvent{Level: proto.DamageReportLevelBoundingBox, Drawable: proto.Drawable(pm), Damage: box,
		Area: proto.Rectangle{X: 1, Y: 1, Width: 5, Height: 6}, Geometry: whole})
	c.ok(&proto.DamageDestroyRequest{Damage: box})

	raw := proto.DamageDamage(c.id())
	c.ok(&proto.DamageCreateRequest{Damage: raw, Drawable: proto.Drawable(w), Level: proto.DamageReportLevelRawRectangles})
	notify(proto.DamageNotifyEvent{Level: proto.DamageReportLevelRawRectangles, Drawable: proto.Drawable(w), Damage: raw,
		Area: proto.Rectangle{Width: 20, Height: 10}, Geometry: geometry})

	for range 2 {
		fill(proto.Drawable(w), 3, 3, 2, 2)
		notify(proto.DamageNotifyEvent{Level: proto.DamageReportLevelRawRectangles, Drawable: proto.Drawable(w), Damage: raw,
			Area: proto.Rectangle{X: 3, Y: 3, Width: 2, Height: 2}, Geometry: geometry})
	}

	c.ok(&proto.DamageAddRequest{Drawable: proto.Drawable(w), Region: region(proto.Rectangle{X: 18, Y: 8, Width: 9, Height: 9})})
	notify(proto.DamageNotifyEvent{Level: proto.DamageReportLevelRawRectangles, Drawable: proto.Drawable(w), Damage: raw,
		Area: proto.Rectangle{X: 18, Y: 8, Width: 2, Height: 2}, Geometry: geometry})
	c.fail(&proto.DamageAddRequest{Drawable: proto.Drawable(w), Region: 0x999}, proto.XFixesBadRegion)

	c.ok(&proto.ClearAreaRequest{Window: w, X: 6, Y: 6, Width: 2, Height: 2})
	notify(proto.DamageNotifyEvent{Level: proto.DamageReportLevelRawRectangles, Drawable: proto.Drawable(w), Damage: raw,
		Area: proto.Rectangle{X: 6, Y: 6, Width: 2, Height: 2}, Geometry: geometry})

	onRoot := proto.DamageDamage(c.id())
	c.ok(&proto.DamageCreateRequest{Damage: onRoot, Drawable: proto.Drawable(root), Level: proto.DamageReportLevelRawRectangles})
	notify(proto.DamageNotifyEvent{Level: proto.DamageReportLevelRawRectangles, Drawable: proto.Drawable(root), Damage: onRoot,
		Area: proto.Rectangle{Width: 40, Height: 30}, Geometry: proto.Rectangle{Width: 40, Height: 30}})
	c.ok(&proto.CompositeRedirectWindowRequest{Window: w, Update: proto.CompositeRedirectManual})
	notify(proto.DamageNotifyEvent{Level: proto.DamageReportLevelRawRectangles, Drawable: proto.Drawable(w), Damage: raw,
		Area: proto.Rectangle{Width: 20, Height: 10}, Geometry: geometry})
	fill(proto.Drawable(w), 3, 3, 2, 2)
	notify(proto.DamageNotifyEvent{Level: proto.DamageReportLevelRawRectangles, Drawable: proto.Drawable(w), Damage: raw,
		Area: proto.Rectangle{X: 3, Y: 3, Width: 2, Height: 2}, Geometry: geometry})
	c.quiet()

	c.ok(&proto.DestroyWindowRequest{Window: w})
	c.fail(&proto.DamageDestroyRequest{Damage: raw}, proto.DamageBadDamage)
	c.ok(&proto.FreePixmapRequest{Pixmap: pm})
}

func TestVisuals(t *testing.T) {
	s := New(Config{Width: 20, Height: 20})
	c := dial(t, s, binary.LittleEndian, nil)
	screen := c.setup.Roots[0]
	root := screen.Root

	var argb proto.Visualid

	for _, d := range screen.AllowedDepths {
		if d.Depth == 32 && len(d.Visuals) == 1 && d.Visuals[0].Class == proto.VisualClassTrueColor && d.Visuals[0].RedMask == 0xff0000 {
			argb = d.Visuals[0].VisualId
		}
	}

	if argb == 0 || argb == screen.RootVisual {
		t.Fatalf("no depth 32 visual in %+v", screen.AllowedDepths)
	}

	cm := proto.Colormap(c.id())
	c.fail(&proto.CreateColormapRequest{Mid: cm, Window: root, Visual: 0x99}, proto.BadMatch)
	c.ok(&proto.CreateColormapRequest{Mid: cm, Window: root, Visual: argb})

	w := proto.Window(c.id())
	create := proto.CreateWindowRequest{
		Wid: w, Parent: root, X: 2, Y: 2, Width: 6, Height: 6, Depth: 32, Visual: argb,
		ValueMask: proto.CWBackPixel | proto.CWBorderPixel | proto.CWColormap, BackgroundPixel: 0x80402010, Colormap: cm,
	}

	for what, change := range map[string]func(q *proto.CreateWindowRequest){
		"the parent's visual":  func(q *proto.CreateWindowRequest) { q.Visual = 0 },
		"the parent's depth":   func(q *proto.CreateWindowRequest) { q.Depth = 0 },
		"no colormap":          func(q *proto.CreateWindowRequest) { q.ValueMask &^= proto.CWColormap },
		"no border":            func(q *proto.CreateWindowRequest) { q.ValueMask &^= proto.CWBorderPixel },
		"the default colormap": func(q *proto.CreateWindowRequest) { q.Colormap = screen.DefaultColormap },
		"a parent's background": func(q *proto.CreateWindowRequest) {
			q.ValueMask |= proto.CWBackPixmap
			q.BackgroundPixmap = proto.BackPixmapParentRelative
		},
		"a visual that is not":   func(q *proto.CreateWindowRequest) { q.Visual = 0x99 },
		"the other depth's pair": func(q *proto.CreateWindowRequest) { q.Depth = 24 },
	} {
		q := create
		change(&q)

		t.Log(what)
		c.fail(&q, proto.BadMatch)
	}

	c.ok(&create)
	c.ok(&proto.MapWindowRequest{Window: w})

	var geometry proto.GetGeometryReply

	c.reply(&proto.GetGeometryRequest{Drawable: proto.Drawable(w)}, &geometry)
	if geometry.Depth != 32 {
		t.Fatalf("depth %d", geometry.Depth)
	}

	var attributes proto.GetWindowAttributesReply

	c.reply(&proto.GetWindowAttributesRequest{Window: w}, &attributes)
	if attributes.Visual != argb || attributes.Colormap != cm {
		t.Fatalf("attributes %+v", attributes)
	}

	c.fail(&proto.ChangeWindowAttributesRequest{Window: w, ValueMask: proto.CWColormap}, proto.BadMatch)
	c.fail(&proto.ChangeWindowAttributesRequest{Window: w, ValueMask: proto.CWColormap, Colormap: screen.DefaultColormap}, proto.BadMatch)
	c.fail(&proto.ChangeWindowAttributesRequest{Window: w, ValueMask: proto.CWBorderPixmap}, proto.BadMatch)
	c.fail(&proto.ChangeWindowAttributesRequest{Window: w, ValueMask: proto.CWBackPixmap, BackgroundPixmap: proto.BackPixmapParentRelative}, proto.BadMatch)

	if got := c.pixels(proto.Drawable(w), 0, 0, 1, 1); got[0] != 0x80402010 {
		t.Fatalf("background %#x", got)
	}

	if got := c.pixels(proto.Drawable(root), 2, 2, 1, 1); got[0] != 0x402010 {
		t.Fatalf("the root sees %#x", got)
	}

	g := c.gc(proto.Drawable(w), proto.GCForeground, proto.CreateGCRequest{Foreground: 0x11223344})
	plain := c.gc(proto.Drawable(root), 0, proto.CreateGCRequest{})

	c.fail(&proto.PolyPointRequest{Drawable: proto.Drawable(w), Gc: plain, Points: []proto.Point{{}}}, proto.BadMatch)
	c.ok(&proto.PolyFillRectangleRequest{Drawable: proto.Drawable(w), Gc: g, Rectangles: []proto.Rectangle{{X: 1, Width: 2, Height: 1}}})
	c.fail(&proto.PutImageRequest{Format: proto.ImageFormatZPixmap, Drawable: proto.Drawable(w), Gc: g, Width: 1, Height: 1, Depth: 24, Data: []byte{1, 2, 3, 4}}, proto.BadMatch)
	c.ok(&proto.PutImageRequest{Format: proto.ImageFormatZPixmap, Drawable: proto.Drawable(w), Gc: g, Width: 1, Height: 1, DstX: 3, Depth: 32, Data: []byte{1, 2, 3, 4}})

	if got := c.pixels(proto.Drawable(w), 0, 0, 5, 1); !slices.Equal(got, []uint32{0x80402010, 0x11223344, 0x11223344, 0x04030201, 0x80402010}) {
		t.Fatalf("drawn %#x", got)
	}

	var image proto.GetImageReply

	c.reply(&proto.GetImageRequest{Format: proto.ImageFormatZPixmap, Drawable: proto.Drawable(w), Width: 1, Height: 1, PlaneMask: ^uint32(0)}, &image)
	if image.Depth != 32 || image.Visual != argb {
		t.Fatalf("image depth %d visual %#x", image.Depth, image.Visual)
	}

	deep, flat := proto.Pixmap(c.id()), proto.Pixmap(c.id())
	c.ok(&proto.CreatePixmapRequest{Depth: 32, Pid: deep, Drawable: proto.Drawable(root), Width: 2, Height: 1})
	c.ok(&proto.CreatePixmapRequest{Depth: 24, Pid: flat, Drawable: proto.Drawable(root), Width: 2, Height: 1})
	c.fail(&proto.CopyAreaRequest{SrcDrawable: proto.Drawable(flat), DstDrawable: proto.Drawable(w), Gc: g, Width: 2, Height: 1}, proto.BadMatch)
	c.fail(&proto.CopyAreaRequest{SrcDrawable: proto.Drawable(w), DstDrawable: proto.Drawable(flat), Gc: plain, Width: 2, Height: 1}, proto.BadMatch)
	c.ok(&proto.CopyAreaRequest{SrcDrawable: proto.Drawable(w), DstDrawable: proto.Drawable(deep), Gc: g, SrcX: 2, Width: 2, Height: 1})

	if got := c.pixels(proto.Drawable(deep), 0, 0, 2, 1); !slices.Equal(got, []uint32{0x11223344, 0x04030201}) {
		t.Fatalf("copied %#x", got)
	}

	child := proto.Window(c.id())
	c.ok(&proto.CreateWindowRequest{Wid: child, Parent: w, Width: 2, Height: 2})
	c.reply(&proto.GetGeometryRequest{Drawable: proto.Drawable(child)}, &geometry)
	c.reply(&proto.GetWindowAttributesRequest{Window: child}, &attributes)

	if geometry.Depth != 32 || attributes.Visual != argb || attributes.Colormap != cm {
		t.Fatalf("child: depth %d, %+v", geometry.Depth, attributes)
	}

	inside := proto.Window(c.id())
	c.ok(&proto.CreateWindowRequest{
		Wid: inside, Parent: w, Width: 2, Height: 2, Depth: 24, Visual: screen.RootVisual,
		ValueMask: proto.CWBorderPixel | proto.CWColormap, Colormap: screen.DefaultColormap,
	})

	var formats proto.RenderQueryPictFormatsReply

	c.reply(&proto.RenderQueryPictFormatsRequest{}, &formats)

	var alpha, opaque proto.RenderPictformat

	for _, d := range formats.Screens[0].Depths {
		for _, v := range d.Visuals {
			switch v.Visual {
			case argb:
				alpha = v.Format
			case screen.RootVisual:
				opaque = v.Format
			}
		}
	}

	if formats.NumVisuals != 2 || alpha == 0 || opaque == 0 || alpha == opaque {
		t.Fatalf("picture formats %+v", formats.Screens[0].Depths)
	}

	pic := proto.RenderPicture(c.id())
	c.fail(&proto.RenderCreatePictureRequest{Pid: pic, Drawable: proto.Drawable(w), Format: opaque}, proto.BadMatch)
	c.ok(&proto.RenderCreatePictureRequest{Pid: pic, Drawable: proto.Drawable(w), Format: alpha})

	target := proto.RenderPicture(c.id())
	c.ok(&proto.RenderCreatePictureRequest{Pid: target, Drawable: proto.Drawable(deep), Format: alpha})
	c.ok(&proto.RenderCompositeRequest{Op: proto.RenderPictOpSrc, Src: pic, Dst: target, SrcX: 3, Width: 2, Height: 1})

	if got := c.pixels(proto.Drawable(deep), 0, 0, 2, 1); !slices.Equal(got, []uint32{0x04030201, 0x80402010}) {
		t.Fatalf("composited %#x", got)
	}

	c.ok(&proto.CompositeRedirectWindowRequest{Window: w, Update: proto.CompositeRedirectManual})

	named := proto.Pixmap(c.id())
	c.ok(&proto.CompositeNameWindowPixmapRequest{Window: w, Pixmap: named})
	c.reply(&proto.GetGeometryRequest{Drawable: proto.Drawable(named)}, &geometry)

	if geometry.Depth != 32 {
		t.Fatalf("window pixmap depth %d", geometry.Depth)
	}

	c.ok(&proto.PolyFillRectangleRequest{Drawable: proto.Drawable(w), Gc: g, Rectangles: []proto.Rectangle{{Width: 1, Height: 1}}})

	if got := c.pixels(proto.Drawable(named), 0, 0, 1, 1); got[0] != 0x11223344 {
		t.Fatalf("window pixmap %#x", got)
	}
}

func TestFakeInput(t *testing.T) {
	s := New(Config{Width: 100, Height: 100})
	c := dial(t, s, binary.LittleEndian, nil)
	d := dial(t, s, binary.BigEndian, nil)
	root := c.setup.Roots[0].Root

	var version proto.TestGetVersionReply

	c.reply(&proto.TestGetVersionRequest{MajorVersion: 2, MinorVersion: 2}, &version)
	if version.MajorVersion != 2 || version.MinorVersion != 2 {
		t.Fatalf("version %+v", version)
	}

	w := c.window(root, 10, 10, 50, 50, proto.EventMaskKeyPress|proto.EventMaskKeyRelease|proto.EventMaskButtonPress|proto.EventMaskButtonRelease|proto.EventMaskPointerMotion)
	c.ok(&proto.MapWindowRequest{Window: w})
	c.ok(&proto.SetInputFocusRequest{Focus: w})

	d.ok(&proto.TestFakeInputRequest{Type: proto.EvMotionNotify, RootX: 20, RootY: 30})
	c.input(&proto.MotionNotifyEvent{Root: root, Event: w, RootX: 20, RootY: 30, EventX: 10, EventY: 20, SameScreen: true})
	d.ok(&proto.TestFakeInputRequest{Type: proto.EvMotionNotify, Detail: 1, Root: root, RootX: 5, RootY: -4})
	c.input(&proto.MotionNotifyEvent{Root: root, Event: w, RootX: 25, RootY: 26, EventX: 15, EventY: 16, SameScreen: true})

	d.ok(&proto.TestFakeInputRequest{Type: proto.EvButtonPress, Detail: 1})
	c.input(&proto.ButtonPressEvent{Detail: 1, Root: root, Event: w, RootX: 25, RootY: 26, EventX: 15, EventY: 16, SameScreen: true})
	d.ok(&proto.TestFakeInputRequest{Type: proto.EvButtonRelease, Detail: 1})
	c.input(&proto.ButtonReleaseEvent{Detail: 1, Root: root, Event: w, RootX: 25, RootY: 26, EventX: 15, EventY: 16, State: proto.KeyButMaskButton1, SameScreen: true})

	d.ok(&proto.TestFakeInputRequest{Type: proto.EvKeyPress, Detail: 38})
	c.input(&proto.KeyPressEvent{Detail: 38, Root: root, Event: w, RootX: 25, RootY: 26, EventX: 15, EventY: 16, SameScreen: true})

	start := time.Now()
	d.send(&proto.TestFakeInputRequest{Type: proto.EvKeyRelease, Detail: 38, Time: 300})
	c.quiet()
	d.sync()

	if waited := time.Since(start); waited < 250*time.Millisecond {
		t.Fatalf("the delayed release let the client go on after %v", waited)
	}

	c.input(&proto.KeyReleaseEvent{Detail: 38, Root: root, Event: w, RootX: 25, RootY: 26, EventX: 15, EventY: 16, SameScreen: true})

	d.fail(&proto.TestFakeInputRequest{Type: proto.EvKeyPress, Detail: 3}, proto.BadValue)
	d.fail(&proto.TestFakeInputRequest{Type: proto.EvButtonPress}, proto.BadValue)
	d.fail(&proto.TestFakeInputRequest{Type: proto.EvButtonPress, Detail: 200}, proto.BadValue)
	d.fail(&proto.TestFakeInputRequest{Type: proto.EvMotionNotify, Detail: 2}, proto.BadValue)
	d.fail(&proto.TestFakeInputRequest{Type: proto.EvMotionNotify, Root: w}, proto.BadValue)
	d.fail(&proto.TestFakeInputRequest{Type: proto.EvMotionNotify, Root: 99}, proto.BadWindow)
	d.fail(&proto.TestFakeInputRequest{Type: proto.EvExpose}, proto.BadValue)
	d.fail(&proto.TestFakeInputRequest{Type: proto.EvKeyPress, Detail: 38, Deviceid: 3}, proto.BadValue)

	var same proto.TestCompareCursorReply

	cu := proto.Cursor(c.id())
	font := proto.Font(c.id())
	c.ok(&proto.OpenFontRequest{Fid: font, Name: "cursor"})
	c.ok(&proto.CreateGlyphCursorRequest{Cid: cu, SourceFont: font, MaskFont: font, SourceChar: 68, MaskChar: 69})

	c.reply(&proto.TestCompareCursorRequest{Window: w, Cursor: proto.TestCursorNone}, &same)
	if !same.Same {
		t.Fatal("a window without a cursor does not compare to None")
	}

	c.reply(&proto.TestCompareCursorRequest{Window: w, Cursor: proto.TestCursorCurrent}, &same)
	if !same.Same {
		t.Fatal("the default cursor is not the current one")
	}

	c.ok(&proto.ChangeWindowAttributesRequest{Window: w, ValueMask: proto.CWCursor, Cursor: cu})

	for cursor, want := range map[proto.Cursor]bool{cu: true, proto.TestCursorNone: false, proto.TestCursorCurrent: true} {
		c.reply(&proto.TestCompareCursorRequest{Window: w, Cursor: cursor}, &same)
		if same.Same != want {
			t.Fatalf("cursor %d: %v", cursor, same.Same)
		}
	}

	c.fail(&proto.TestCompareCursorRequest{Window: w, Cursor: 77}, proto.BadCursor)

	d.ok(&proto.TestGrabControlRequest{Impervious: true})
	c.ok(&proto.GrabServerRequest{})
	d.ok(&proto.TestFakeInputRequest{Type: proto.EvKeyPress, Detail: 39})
	c.input(&proto.KeyPressEvent{Detail: 39, Root: root, Event: w, RootX: 25, RootY: 26, EventX: 15, EventY: 16, SameScreen: true})
	c.ok(&proto.UngrabServerRequest{})
}

func TestXinerama(t *testing.T) {
	s := New(Config{Width: 300, Height: 200})
	c := dial(t, s, binary.BigEndian, nil)
	root := c.setup.Roots[0].Root

	var version proto.XineramaQueryVersionReply

	c.reply(&proto.XineramaQueryVersionRequest{Major: 1, MinorField: 1}, &version)
	if version.Major != 1 || version.Minor != 1 {
		t.Fatalf("version %+v", version)
	}

	var active proto.XineramaIsActiveReply

	c.reply(&proto.XineramaIsActiveRequest{}, &active)
	if active.State != 1 {
		t.Fatal("not active")
	}

	var state proto.XineramaGetStateReply

	c.reply(&proto.XineramaGetStateRequest{Window: root}, &state)
	if state.State != 1 || state.Window != root {
		t.Fatalf("state %+v", state)
	}

	var count proto.XineramaGetScreenCountReply

	c.reply(&proto.XineramaGetScreenCountRequest{Window: root}, &count)
	if count.ScreenCount != 1 || count.Window != root {
		t.Fatalf("count %+v", count)
	}

	var size proto.XineramaGetScreenSizeReply

	c.reply(&proto.XineramaGetScreenSizeRequest{Window: root}, &size)
	if size != (proto.XineramaGetScreenSizeReply{Width: 300, Height: 200, Window: root}) {
		t.Fatalf("size %+v", size)
	}

	c.fail(&proto.XineramaGetScreenSizeRequest{Window: root, Screen: 1}, proto.BadValue)
	c.fail(&proto.XineramaGetStateRequest{Window: 99}, proto.BadWindow)

	var screens proto.XineramaQueryScreensReply

	s.Resize(400, 250)
	c.reply(&proto.XineramaQueryScreensRequest{}, &screens)

	if !slices.Equal(screens.ScreenInfo, []proto.XineramaScreenInfo{{Width: 400, Height: 250}}) {
		t.Fatalf("screens %+v", screens.ScreenInfo)
	}
}

func TestPresent(t *testing.T) {
	s := New(Config{Width: 40, Height: 30})
	c := dial(t, s, binary.BigEndian, nil)
	root := c.setup.Roots[0].Root

	var ext proto.QueryExtensionReply

	c.reply(&proto.QueryExtensionRequest{Name: proto.PresentName}, &ext)
	if !ext.Present || ext.MajorOpcode != proto.PresentMajorOpcode {
		t.Fatalf("extension %+v", ext)
	}

	var version proto.PresentQueryVersionReply

	c.reply(&proto.PresentQueryVersionRequest{MajorVersion: 1, MinorVersion: 4}, &version)
	if version.MajorVersion != 1 || version.MinorVersion != 2 {
		t.Fatalf("version %+v", version)
	}

	c.reply(&proto.PresentQueryVersionRequest{MajorVersion: 1}, &version)
	if version.MajorVersion != 1 || version.MinorVersion != 0 {
		t.Fatalf("old version %+v", version)
	}

	var caps proto.PresentQueryCapabilitiesReply

	c.reply(&proto.PresentQueryCapabilitiesRequest{Target: uint32(root)}, &caps)
	c.reply(&proto.PresentQueryCapabilitiesRequest{Target: uint32(crtcID)}, &caps)
	if caps.Capabilities != 0 {
		t.Fatalf("capabilities %+v", caps)
	}

	c.fail(&proto.PresentQueryCapabilitiesRequest{Target: 99}, proto.RandRBadCrtc)

	next := func() proto.Event {
		t.Helper()

		for range 200 {
			if len(c.events) > 0 {
				break
			}

			time.Sleep(5 * time.Millisecond)
			c.sync()
		}

		if len(c.events) == 0 {
			t.Fatal("no event")
		}

		p := c.events[0]
		c.events = c.events[1:]

		if p[0] != proto.EvGeneric || p[1] != proto.PresentMajorOpcode {
			t.Fatalf("event %d of extension %d", p[0], p[1])
		}

		ev := proto.NewPresentGenericEvent(c.order.Uint16(p[8:]))
		ev.Decode(proto.NewReader(c.order, p))

		return ev
	}

	complete := func(kind, mode uint8, w proto.Window, serial uint32, after uint64) uint64 {
		t.Helper()

		got, ok := next().(*proto.PresentCompleteNotifyEvent)
		if !ok {
			t.Fatal("not a CompleteNotify")
		}

		msc := got.Msc
		if got.Ust == 0 || msc < after {
			t.Fatalf("complete at %d (%d), want from %d", msc, got.Ust, after)
		}

		got.Ust, got.Msc = 0, 0
		if want := (proto.PresentCompleteNotifyEvent{KindField: kind, Mode: mode, Event: got.Event, Window: w, Serial: serial}); *got != want {
			t.Fatalf("complete\n got %+v\nwant %+v", *got, want)
		}

		return msc
	}

	idle := func(w proto.Window, serial uint32, pm proto.Pixmap, fence proto.SyncFence) {
		t.Helper()

		got, ok := next().(*proto.PresentIdleNotifyEvent)
		if !ok {
			t.Fatal("not an IdleNotify")
		}

		if want := (proto.PresentIdleNotifyEvent{Event: got.Event, Window: w, Serial: serial, Pixmap: pm, IdleFence: fence}); *got != want {
			t.Fatalf("idle\n got %+v\nwant %+v", *got, want)
		}
	}

	w := c.window(root, 0, 0, 20, 10, 0)
	other := c.window(root, 20, 0, 5, 5, 0)
	c.ok(&proto.MapWindowRequest{Window: w})

	fill := func(pm proto.Pixmap, color uint32) {
		t.Helper()

		g := c.gc(proto.Drawable(pm), proto.GCForeground, proto.CreateGCRequest{Foreground: color})
		c.ok(&proto.PolyFillRectangleRequest{Drawable: proto.Drawable(pm), Gc: g, Rectangles: []proto.Rectangle{{Width: 20, Height: 10}}})
		c.ok(&proto.FreeGCRequest{Gc: g})
	}

	red, blue := proto.Pixmap(c.id()), proto.Pixmap(c.id())

	for pm, color := range map[proto.Pixmap]uint32{red: 0xcc0000, blue: 0x0000cc} {
		c.ok(&proto.CreatePixmapRequest{Depth: 24, Pid: pm, Drawable: proto.Drawable(root), Width: 20, Height: 10})
		fill(pm, color)
	}

	eid, far := proto.PresentEvent(c.id()), proto.PresentEvent(c.id())
	mask := uint32(proto.PresentEventMaskConfigureNotify | proto.PresentEventMaskCompleteNotify | proto.PresentEventMaskIdleNotify)

	c.fail(&proto.PresentSelectInputRequest{Eid: eid, Window: w, EventMask: 1 << 8}, proto.BadValue)
	c.fail(&proto.PresentSelectInputRequest{Eid: eid, Window: 99, EventMask: mask}, proto.BadWindow)
	c.ok(&proto.PresentSelectInputRequest{Eid: eid, Window: w})
	c.ok(&proto.PresentSelectInputRequest{Eid: eid, Window: w, EventMask: mask})
	c.fail(&proto.PresentSelectInputRequest{Eid: eid, Window: other, EventMask: mask}, proto.BadMatch)
	c.ok(&proto.PresentSelectInputRequest{Eid: far, Window: other, EventMask: proto.PresentEventMaskCompleteNotify})

	c.ok(&proto.PresentPixmapRequest{Window: w, Pixmap: red, Serial: 7, Options: proto.PresentOptionAsync})
	msc := complete(proto.PresentCompleteKindPixmap, proto.PresentCompleteModeCopy, w, 7, 0)
	idle(w, 7, red, 0)

	if got := c.pixels(proto.Drawable(w), 0, 0, 20, 10); got[0] != 0xcc0000 || got[199] != 0xcc0000 {
		t.Fatalf("presented %06x %06x", got[0], got[199])
	}

	update := proto.XFixesRegion(c.id())
	c.ok(&proto.XFixesQueryVersionRequest{ClientMajorVersion: 6})
	c.ok(&proto.XFixesCreateRegionRequest{Region: update, Rectangles: []proto.Rectangle{{Width: 5, Height: 5}}})

	c.ok(&proto.PresentPixmapRequest{Window: w, Pixmap: blue, Serial: 8, Update: update, XOff: 2, YOff: 1, Notifies: []proto.PresentNotify{{Window: other, Serial: 80}}})
	msc = complete(proto.PresentCompleteKindPixmap, proto.PresentCompleteModeCopy, w, 8, msc+1)
	complete(proto.PresentCompleteKindPixmap, proto.PresentCompleteModeCopy, other, 80, msc)
	idle(w, 8, blue, 0)

	if got := c.pixels(proto.Drawable(w), 0, 0, 20, 10); got[20+2] != 0x0000cc || got[5*20+6] != 0x0000cc || got[20+1] != 0xcc0000 || got[6*20+6] != 0xcc0000 || got[20+7] != 0xcc0000 {
		t.Fatalf("update region not kept: %06x", got[:40])
	}

	wait, done := proto.SyncFence(c.id()), proto.SyncFence(c.id())
	c.ok(&proto.SyncInitializeRequest{DesiredMajorVersion: 3, DesiredMinorVersion: 1})
	c.ok(&proto.SyncCreateFenceRequest{Drawable: proto.Drawable(root), Fence: wait})
	c.ok(&proto.SyncCreateFenceRequest{Drawable: proto.Drawable(root), Fence: done})

	c.ok(&proto.PresentPixmapRequest{Window: w, Pixmap: blue, Serial: 9, WaitFence: wait, IdleFence: done, Options: proto.PresentOptionAsync})
	c.quiet()
	c.ok(&proto.SyncTriggerFenceRequest{Fence: wait})
	complete(proto.PresentCompleteKindPixmap, proto.PresentCompleteModeCopy, w, 9, msc)
	idle(w, 9, blue, done)

	var fence proto.SyncQueryFenceReply

	c.reply(&proto.SyncQueryFenceRequest{Fence: done}, &fence)
	if !fence.Triggered {
		t.Fatal("idle fence not triggered")
	}

	c.ok(&proto.PresentNotifyMSCRequest{Window: w, Serial: 10, TargetMsc: msc + 4})
	msc = complete(proto.PresentCompleteKindNotifyMSC, proto.PresentCompleteModeCopy, w, 10, msc+4)

	for _, tc := range []struct{ target, now, divisor, remainder, want uint64 }{
		{20, 7, 5, 3, 20}, {0, 7, 0, 0, 8}, {0, 7, 5, 3, 8}, {0, 8, 5, 3, 13}, {0, 9, 5, 3, 13}, {4, 9, 5, 0, 10},
	} {
		if got := presentTarget(tc.target, tc.now, tc.divisor, tc.remainder, 0); got != tc.want {
			t.Fatalf("target %d at %d with %d/%d: %d, want %d", tc.target, tc.now, tc.remainder, tc.divisor, got, tc.want)
		}
	}

	due := presentTarget(0, msc, 5, 3, 0)
	c.ok(&proto.PresentNotifyMSCRequest{Window: w, Serial: 11, Divisor: 5, Remainder: 3})
	msc = complete(proto.PresentCompleteKindNotifyMSC, proto.PresentCompleteModeCopy, w, 11, due)

	c.ok(&proto.PresentPixmapRequest{Window: w, Pixmap: red, Serial: 12, TargetMsc: msc + 12})
	c.ok(&proto.PresentPixmapRequest{Window: w, Pixmap: blue, Serial: 13, TargetMsc: msc + 12})
	idle(w, 12, red, 0)
	complete(proto.PresentCompleteKindPixmap, proto.PresentCompleteModeSkip, w, 12, msc+12)
	complete(proto.PresentCompleteKindPixmap, proto.PresentCompleteModeCopy, w, 13, msc+12)
	idle(w, 13, blue, 0)

	if got := c.pixels(proto.Drawable(w), 0, 0, 1, 1); got[0] != 0x0000cc {
		t.Fatalf("after the skipped one %06x", got[0])
	}

	gone := proto.SyncFence(c.id())
	c.ok(&proto.SyncCreateFenceRequest{Drawable: proto.Drawable(root), Fence: gone})
	c.ok(&proto.PresentPixmapRequest{Window: w, Pixmap: red, Serial: 16, WaitFence: gone, Options: proto.PresentOptionAsync})
	c.quiet()
	c.ok(&proto.SyncDestroyFenceRequest{Fence: gone})
	complete(proto.PresentCompleteKindPixmap, proto.PresentCompleteModeCopy, w, 16, msc)
	idle(w, 16, red, 0)

	c.ok(&proto.ConfigureWindowRequest{Window: w, ValueMask: proto.ConfigWindowWidth, Width: 12})

	got, ok := next().(*proto.PresentConfigureNotifyEvent)
	if want := (proto.PresentConfigureNotifyEvent{Event: eid, Window: w, Width: 12, Height: 10, PixmapWidth: 12, PixmapHeight: 10}); !ok || *got != want {
		t.Fatalf("configure %+v, want %+v", got, want)
	}

	bitmap := proto.Pixmap(c.id())
	c.ok(&proto.CreatePixmapRequest{Depth: 1, Pid: bitmap, Drawable: proto.Drawable(root), Width: 4, Height: 4})

	c.fail(&proto.PresentPixmapRequest{Window: w, Pixmap: bitmap}, proto.BadMatch)
	c.fail(&proto.PresentPixmapRequest{Window: w, Pixmap: proto.Pixmap(w)}, proto.BadPixmap)
	c.fail(&proto.PresentPixmapRequest{Window: w, Pixmap: red, Update: 99}, proto.XFixesBadRegion)
	c.fail(&proto.PresentPixmapRequest{Window: w, Pixmap: red, TargetCrtc: 99}, proto.RandRBadCrtc)
	c.fail(&proto.PresentPixmapRequest{Window: w, Pixmap: red, IdleFence: 99}, proto.SyncBadFence)
	c.fail(&proto.PresentPixmapRequest{Window: w, Pixmap: red, Options: 1 << 9}, proto.BadValue)
	c.fail(&proto.PresentPixmapRequest{Window: w, Pixmap: red, Remainder: 1}, proto.BadValue)
	c.fail(&proto.PresentPixmapRequest{Window: w, Pixmap: red, Notifies: []proto.PresentNotify{{Window: 99}}}, proto.BadWindow)
	c.fail(&proto.PresentNotifyMSCRequest{Window: w, Divisor: 2, Remainder: 2}, proto.BadValue)

	c.ok(&proto.PresentPixmapRequest{Window: w, Pixmap: red, Serial: 14, TargetMsc: msc + 100000, Notifies: []proto.PresentNotify{{Window: other, Serial: 81}}})
	c.ok(&proto.PresentPixmapRequest{Window: other, Pixmap: red, Serial: 15, TargetMsc: 1 << 62})
	c.ok(&proto.FreePixmapRequest{Pixmap: red})
	c.ok(&proto.DestroyWindowRequest{Window: other})
	c.ok(&proto.PresentSelectInputRequest{Eid: far, Window: w, EventMask: mask})
	c.ok(&proto.PresentSelectInputRequest{Eid: far, Window: w})
	c.ok(&proto.DestroyWindowRequest{Window: w})
	c.fail(&proto.PresentSelectInputRequest{Eid: eid, Window: w, EventMask: mask}, proto.BadWindow)
	c.quiet()

	s.mu.Lock()
	left := len(s.pres.jobs) + len(s.pres.events)
	s.mu.Unlock()

	if left != 0 {
		t.Fatalf("%d presents left", left)
	}
}

func TestDPMS(t *testing.T) {
	s := New(Config{Width: 20, Height: 20})
	c := dial(t, s, binary.BigEndian, nil)

	var version proto.DPMSGetVersionReply

	c.reply(&proto.DPMSGetVersionRequest{ClientMajorVersion: 1, ClientMinorVersion: 2}, &version)
	if version.ServerMajorVersion != 1 || version.ServerMinorVersion != 2 {
		t.Fatalf("version %+v", version)
	}

	var capable proto.DPMSCapableReply

	c.reply(&proto.DPMSCapableRequest{}, &capable)
	if !capable.Capable {
		t.Fatal("not capable")
	}

	info := func(what string, level uint16, state bool) {
		t.Helper()

		var reply proto.DPMSInfoReply

		c.reply(&proto.DPMSInfoRequest{}, &reply)
		if reply.PowerLevel != level || reply.State != state {
			t.Fatalf("%s: %+v", what, reply)
		}
	}

	info("at the start", proto.DPMSDPMSModeOn, false)
	c.fail(&proto.DPMSForceLevelRequest{PowerLevel: proto.DPMSDPMSModeOff}, proto.BadMatch)
	c.fail(&proto.DPMSSetTimeoutsRequest{StandbyTimeout: 20, SuspendTimeout: 10, OffTimeout: 30}, proto.BadValue)
	c.fail(&proto.DPMSSetTimeoutsRequest{StandbyTimeout: 10, SuspendTimeout: 20, OffTimeout: 15}, proto.BadValue)
	c.ok(&proto.DPMSSetTimeoutsRequest{StandbyTimeout: 10, SuspendTimeout: 20})

	var timeouts proto.DPMSGetTimeoutsReply

	c.reply(&proto.DPMSGetTimeoutsRequest{}, &timeouts)
	if timeouts != (proto.DPMSGetTimeoutsReply{StandbyTimeout: 10, SuspendTimeout: 20}) {
		t.Fatalf("timeouts %+v", timeouts)
	}

	c.fail(&proto.DPMSSelectInputRequest{EventMask: 2}, proto.BadValue)
	c.ok(&proto.DPMSSelectInputRequest{EventMask: proto.DPMSEventMaskInfoNotify})
	c.ok(&proto.DPMSEnableRequest{})
	c.extended(&proto.DPMSInfoNotifyEvent{PowerLevel: proto.DPMSDPMSModeOn, State: true})
	c.ok(&proto.DPMSEnableRequest{})
	c.fail(&proto.DPMSForceLevelRequest{PowerLevel: 4}, proto.BadValue)
	c.ok(&proto.DPMSForceLevelRequest{PowerLevel: proto.DPMSDPMSModeOff})
	c.extended(&proto.DPMSInfoNotifyEvent{PowerLevel: proto.DPMSDPMSModeOff, State: true})
	info("forced off", proto.DPMSDPMSModeOff, true)

	s.Motion(3, 3)
	c.extended(&proto.DPMSInfoNotifyEvent{PowerLevel: proto.DPMSDPMSModeOn, State: true})

	c.ok(&proto.DPMSSelectInputRequest{})
	c.ok(&proto.DPMSDisableRequest{})
	info("disabled", proto.DPMSDPMSModeOn, false)
	c.quiet()
}

func TestScreenSaver(t *testing.T) {
	s := New(Config{Width: 20, Height: 20})
	c := dial(t, s, binary.BigEndian, nil)
	d := dial(t, s, binary.LittleEndian, nil)
	root := c.setup.Roots[0].Root

	var version proto.ScreenSaverQueryVersionReply

	c.reply(&proto.ScreenSaverQueryVersionRequest{ClientMajorVersion: 1, ClientMinorVersion: 1}, &version)
	if version.ServerMajorVersion != 1 || version.ServerMinorVersion != 1 {
		t.Fatalf("version %+v", version)
	}

	info := func(what string) proto.ScreenSaverQueryInfoReply {
		t.Helper()

		var reply proto.ScreenSaverQueryInfoReply

		c.reply(&proto.ScreenSaverQueryInfoRequest{Drawable: proto.Drawable(root)}, &reply)
		reply.MsSinceUserInput = 0

		if reply.State != proto.ScreenSaverStateOff {
			reply.MsUntilServer = 0
		}

		return reply
	}

	c.fail(&proto.ScreenSaverQueryInfoRequest{Drawable: 99}, proto.BadDrawable)
	c.fail(&proto.ScreenSaverSelectInputRequest{Drawable: 99}, proto.BadDrawable)

	if got := info("at the start"); got != (proto.ScreenSaverQueryInfoReply{State: proto.ScreenSaverStateDisabled, Kind: proto.ScreenSaverKindInternal}) {
		t.Fatalf("at the start: %+v", got)
	}

	c.ok(&proto.ScreenSaverSelectInputRequest{Drawable: proto.Drawable(root), EventMask: proto.ScreenSaverEventNotifyMask})
	c.ok(&proto.SetScreenSaverRequest{Timeout: 600, PreferBlanking: proto.BlankingPreferred})

	got := info("with a timeout")
	if got.MsUntilServer < 590000 || got.MsUntilServer > 600000 {
		t.Fatalf("time until the saver: %d", got.MsUntilServer)
	}

	got.MsUntilServer = 0
	if got != (proto.ScreenSaverQueryInfoReply{State: proto.ScreenSaverStateOff, EventMask: proto.ScreenSaverEventNotifyMask, Kind: proto.ScreenSaverKindBlanked}) {
		t.Fatalf("with a timeout: %+v", got)
	}

	c.ok(&proto.ForceScreenSaverRequest{Mode: proto.ScreenSaverActive})
	c.input(&proto.ScreenSaverNotifyEvent{State: proto.ScreenSaverStateOn, Root: root, Kind: proto.ScreenSaverKindBlanked, Forced: true})

	if got := info("forced"); got.State != proto.ScreenSaverStateOn {
		t.Fatalf("forced: %+v", got)
	}

	s.Motion(4, 4)
	c.input(&proto.ScreenSaverNotifyEvent{State: proto.ScreenSaverStateOff, Root: root, Kind: proto.ScreenSaverKindBlanked})

	c.ok(&proto.ForceScreenSaverRequest{Mode: proto.ScreenSaverActive})
	c.input(&proto.ScreenSaverNotifyEvent{State: proto.ScreenSaverStateOn, Root: root, Kind: proto.ScreenSaverKindBlanked, Forced: true})
	c.ok(&proto.ForceScreenSaverRequest{Mode: proto.ScreenSaverReset})
	c.input(&proto.ScreenSaverNotifyEvent{State: proto.ScreenSaverStateOff, Root: root, Kind: proto.ScreenSaverKindBlanked, Forced: true})

	c.ok(&proto.ScreenSaverSetAttributesRequest{Drawable: proto.Drawable(root), Width: 20, Height: 20, Class: proto.WindowClassInputOutput, ValueMask: proto.CWBackPixel, BackgroundPixel: 7})
	d.fail(&proto.ScreenSaverSetAttributesRequest{Drawable: proto.Drawable(root), Width: 20, Height: 20}, proto.BadAccess)
	c.fail(&proto.ScreenSaverSetAttributesRequest{Drawable: proto.Drawable(root), Class: 3}, proto.BadValue)

	if got := info("with a saver window"); got.Kind != proto.ScreenSaverKindExternal {
		t.Fatalf("with a saver window: %+v", got)
	}

	d.ok(&proto.ScreenSaverUnsetAttributesRequest{Drawable: proto.Drawable(root)})
	d.fail(&proto.ScreenSaverSetAttributesRequest{Drawable: proto.Drawable(root)}, proto.BadAccess)
	c.ok(&proto.ScreenSaverUnsetAttributesRequest{Drawable: proto.Drawable(root)})
	d.ok(&proto.ScreenSaverSetAttributesRequest{Drawable: proto.Drawable(root)})

	c.ok(&proto.SetScreenSaverRequest{Timeout: 1, PreferBlanking: proto.BlankingPreferred})
	d.ok(&proto.ScreenSaverSuspendRequest{Suspend: 1})
	d.ok(&proto.ScreenSaverSuspendRequest{Suspend: 1})
	d.ok(&proto.ScreenSaverSuspendRequest{})
	time.Sleep(1200 * time.Millisecond)

	if got := info("suspended"); got.State != proto.ScreenSaverStateOff {
		t.Fatalf("suspended: %+v", got)
	}

	c.quiet()
	d.ok(&proto.ScreenSaverSuspendRequest{})
	c.input(&proto.ScreenSaverNotifyEvent{State: proto.ScreenSaverStateOn, Root: root, Kind: proto.ScreenSaverKindExternal})

	s.Motion(5, 5)
	c.input(&proto.ScreenSaverNotifyEvent{State: proto.ScreenSaverStateOff, Root: root, Kind: proto.ScreenSaverKindExternal})
	d.conn.Close()

	deadline := time.Now().Add(5 * time.Second)
	for len(c.events) == 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
		c.sync()
	}

	c.input(&proto.ScreenSaverNotifyEvent{State: proto.ScreenSaverStateOn, Root: root, Kind: proto.ScreenSaverKindBlanked})
	c.ok(&proto.ScreenSaverSelectInputRequest{Drawable: proto.Drawable(root)})
	s.Motion(6, 6)
	c.quiet()
}

func TestResources(t *testing.T) {
	s := New(Config{Width: 20, Height: 20})
	c := dial(t, s, binary.LittleEndian, nil)
	d := dial(t, s, binary.LittleEndian, nil)
	root := c.setup.Roots[0].Root
	base := c.setup.ResourceIdBase

	var version proto.ResQueryVersionReply

	c.reply(&proto.ResQueryVersionRequest{ClientMajor: 1, ClientMinor: 2}, &version)
	if version.ServerMajor != 1 || version.ServerMinor != 2 {
		t.Fatalf("version %+v", version)
	}

	var clients proto.ResQueryClientsReply

	c.reply(&proto.ResQueryClientsRequest{}, &clients)
	if want := []proto.ResClient{{ResourceBase: base, ResourceMask: c.setup.ResourceIdMask}, {ResourceBase: d.setup.ResourceIdBase, ResourceMask: c.setup.ResourceIdMask}}; !slices.Equal(clients.Clients, want) {
		t.Fatalf("clients %+v", clients.Clients)
	}

	w := c.window(root, 0, 0, 5, 5, 0)
	pm := proto.Pixmap(c.id())
	c.ok(&proto.CreatePixmapRequest{Pid: pm, Drawable: proto.Drawable(root), Width: 10, Height: 5, Depth: 24})
	c.gc(proto.Drawable(root), 0, proto.CreateGCRequest{})

	var types proto.ResQueryClientResourcesReply

	d.reply(&proto.ResQueryClientResourcesRequest{Xid: uint32(w)}, &types)
	if want := []proto.ResType{{ResourceType: c.atom("PIXMAP"), Count: 1}, {ResourceType: c.atom("WINDOW"), Count: 1}, {ResourceType: c.atom("GC"), Count: 1}}; !slices.Equal(types.Types, want) {
		t.Fatalf("types %+v", types.Types)
	}

	d.fail(&proto.ResQueryClientResourcesRequest{Xid: 200 << 21}, proto.BadValue)

	var bytes proto.ResQueryClientPixmapBytesReply

	d.reply(&proto.ResQueryClientPixmapBytesRequest{Xid: base}, &bytes)
	if bytes.Bytes != 200 || bytes.BytesOverflow != 0 {
		t.Fatalf("pixmap bytes %+v", bytes)
	}

	var ids proto.ResQueryClientIdsReply

	d.reply(&proto.ResQueryClientIdsRequest{Specs: []proto.ResClientIdSpec{{Client: uint32(w), Mask: proto.ResClientIdMaskClientXID | proto.ResClientIdMaskLocalClientPID}}}, &ids)
	if len(ids.Ids) != 1 || ids.Ids[0].Spec != (proto.ResClientIdSpec{Client: base, Mask: proto.ResClientIdMaskClientXID}) || len(ids.Ids[0].Value) != 0 {
		t.Fatalf("ids %+v", ids.Ids)
	}

	d.reply(&proto.ResQueryClientIdsRequest{Specs: []proto.ResClientIdSpec{{Client: uint32(w), Mask: proto.ResClientIdMaskLocalClientPID}}}, &ids)
	if len(ids.Ids) != 0 {
		t.Fatalf("a process id for a client we cannot know: %+v", ids.Ids)
	}

	d.reply(&proto.ResQueryClientIdsRequest{Specs: []proto.ResClientIdSpec{{}}}, &ids)
	if len(ids.Ids) != 2 {
		t.Fatalf("all clients: %+v", ids.Ids)
	}

	d.fail(&proto.ResQueryClientIdsRequest{Specs: []proto.ResClientIdSpec{{Mask: 4}}}, proto.BadValue)

	var sizes proto.ResQueryResourceBytesReply

	d.reply(&proto.ResQueryResourceBytesRequest{Client: base, Specs: []proto.ResResourceIdSpec{{Resource: uint32(pm)}}}, &sizes)
	if want := (proto.ResResourceSizeSpec{Spec: proto.ResResourceIdSpec{Resource: uint32(pm), Type: uint32(c.atom("PIXMAP"))}, Bytes: 200, RefCount: 1, UseCount: 1}); len(sizes.Sizes) != 1 || sizes.Sizes[0].Size != want {
		t.Fatalf("sizes %+v", sizes.Sizes)
	}

	d.reply(&proto.ResQueryResourceBytesRequest{Specs: []proto.ResResourceIdSpec{{Type: uint32(c.atom("WINDOW"))}}}, &sizes)
	if len(sizes.Sizes) != 1 || sizes.Sizes[0].Size.Spec.Resource != uint32(w) {
		t.Fatalf("windows %+v", sizes.Sizes)
	}
}

func TestClipboard(t *testing.T) {
	got := make(chan string, 4)
	s := New(Config{Width: 100, Height: 100, Clipboard: func(text string) { got <- text }})
	c := dial(t, s, binary.BigEndian, nil)
	root := c.setup.Roots[0].Root

	clip, utf8, held := c.atom("CLIPBOARD"), c.atom("UTF8_STRING"), c.atom("IKS_CLIPBOARD")
	bridge := s.clip.window

	w := c.window(root, 0, 0, 10, 10, 0)
	c.selectInput(bridge, proto.EventMaskPropertyChange)

	host := func(want string) {
		t.Helper()

		select {
		case text := <-got:
			if text != want {
				t.Fatalf("clipboard %q, want %q", text, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no clipboard text, want %q", want)
		}
	}

	answer := func(target, property, typ proto.Atom, data []byte) {
		t.Helper()

		if typ != proto.AtomNone {
			c.ok(&proto.ChangePropertyRequest{Window: bridge, Property: property, Type: typ, Format: 8, DataLen: uint32(len(data)), Data: data})
			c.input(&proto.PropertyNotifyEvent{Window: bridge, Atom: property})
		}

		wr := proto.NewWriter(c.order)
		(&proto.SelectionNotifyEvent{Requestor: bridge, Selection: clip, Target: target, Property: property}).Encode(wr, 0)

		q := &proto.SendEventRequest{Destination: bridge}
		copy(q.Event[:], wr.B)
		c.ok(q)
	}

	deleted := &proto.PropertyNotifyEvent{Window: bridge, Atom: held, State: proto.PropertyDelete}

	c.ok(&proto.SetSelectionOwnerRequest{Owner: w, Selection: clip})
	c.input(&proto.SelectionRequestEvent{Owner: w, Requestor: bridge, Selection: clip, Target: utf8, Property: held})
	answer(utf8, held, utf8, []byte("héllo"))
	c.input(deleted)
	host("héllo")

	c.ok(&proto.SetSelectionOwnerRequest{Owner: w, Selection: clip})
	c.input(&proto.SelectionRequestEvent{Owner: w, Requestor: bridge, Selection: clip, Target: utf8, Property: held})
	answer(utf8, proto.AtomNone, 0, nil)
	c.input(&proto.SelectionRequestEvent{Owner: w, Requestor: bridge, Selection: clip, Target: proto.AtomSTRING, Property: held})
	answer(proto.AtomSTRING, held, proto.AtomSTRING, []byte{'c', 0xe9})
	c.input(deleted)
	host("cé")

	c.ok(&proto.SetSelectionOwnerRequest{Owner: w, Selection: clip})
	c.input(&proto.SelectionRequestEvent{Owner: w, Requestor: bridge, Selection: clip, Target: utf8, Property: held})
	c.ok(&proto.ChangePropertyRequest{Window: bridge, Property: held, Type: c.atom("INCR"), Format: 32, DataLen: 1, Data: c.order.AppendUint32(nil, 4)})
	c.input(&proto.PropertyNotifyEvent{Window: bridge, Atom: held})
	answer(utf8, held, 0, nil)
	c.input(deleted)

	for _, chunk := range []string{"ab", "cd", ""} {
		c.ok(&proto.ChangePropertyRequest{Window: bridge, Property: held, Type: utf8, Format: 8, DataLen: uint32(len(chunk)), Data: []byte(chunk)})
		c.input(&proto.PropertyNotifyEvent{Window: bridge, Atom: held})
		c.input(deleted)
	}

	host("abcd")

	s.SetClipboard("zdravo ž")
	c.input(&proto.SelectionClearEvent{Owner: w, Selection: clip})

	var owner proto.GetSelectionOwnerReply

	c.reply(&proto.GetSelectionOwnerRequest{Selection: clip}, &owner)
	if owner.Owner != bridge {
		t.Fatalf("owner %#x, want the bridge %#x", owner.Owner, bridge)
	}

	other := dial(t, s, binary.LittleEndian, nil)
	mine := other.window(root, 0, 0, 10, 10, 0)
	prop := other.atom("DATA")

	fetch := func(target proto.Atom) (proto.GetPropertyReply, bool) {
		t.Helper()

		other.ok(&proto.ConvertSelectionRequest{Requestor: mine, Selection: clip, Target: target, Property: prop})
		other.sync()

		if len(other.events) != 1 {
			t.Fatalf("%d events after ConvertSelection", len(other.events))
		}

		var note proto.SelectionNotifyEvent

		note.Decode(proto.NewReader(other.order, other.events[0]))
		other.events = nil

		if note.Requestor != mine || note.Selection != clip || note.Target != target {
			t.Fatalf("SelectionNotify %+v", note)
		}

		var value proto.GetPropertyReply

		if note.Property == proto.AtomNone {
			return value, false
		}

		other.reply(&proto.GetPropertyRequest{Delete: true, Window: mine, Property: prop, LongLength: 1000}, &value)

		return value, true
	}

	if v, ok := fetch(utf8); !ok || v.Type != utf8 || string(v.Value) != "zdravo ž" {
		t.Fatalf("UTF8_STRING %+v", v)
	}

	if v, ok := fetch(proto.AtomSTRING); !ok || v.Type != proto.AtomSTRING || string(v.Value) != "zdravo ?" {
		t.Fatalf("STRING %+v", v)
	}

	if v, ok := fetch(other.atom("TARGETS")); !ok || v.Type != proto.AtomATOM || v.Format != 32 || len(v.Value) != 32 ||
		!bytes.Contains(v.Value, binary.LittleEndian.AppendUint32(nil, uint32(utf8))) {
		t.Fatalf("TARGETS %+v", v)
	}

	if v, ok := fetch(other.atom("image/png")); ok {
		t.Fatalf("image/png converted: %+v", v)
	}

	first, second := other.atom("FIRST"), other.atom("SECOND")
	pairs := []uint32{uint32(utf8), uint32(first), uint32(other.atom("image/png")), uint32(second)}

	var list []byte
	for _, a := range pairs {
		list = binary.LittleEndian.AppendUint32(list, a)
	}

	other.ok(&proto.ChangePropertyRequest{Window: mine, Property: prop, Type: other.atom("ATOM_PAIR"), Format: 32, DataLen: 4, Data: list})

	v, ok := fetch(other.atom("MULTIPLE"))
	if !ok || len(v.Value) != 16 || binary.LittleEndian.Uint32(v.Value[4:]) != uint32(first) || binary.LittleEndian.Uint32(v.Value[12:]) != 0 {
		t.Fatalf("MULTIPLE %+v", v)
	}

	other.reply(&proto.GetPropertyRequest{Window: mine, Property: first, LongLength: 1000}, &v)
	if string(v.Value) != "zdravo ž" {
		t.Fatalf("MULTIPLE first %+v", v)
	}

	other.ok(&proto.DestroyWindowRequest{Window: bridge})
	c.ok(&proto.SetSelectionOwnerRequest{Owner: w, Selection: clip})
	c.input(&proto.SelectionRequestEvent{Owner: w, Requestor: bridge, Selection: clip, Target: utf8, Property: held})

	plain := New(Config{Width: 10, Height: 10})
	if plain.clip != nil {
		t.Fatal("the clipboard bridge runs without Config.Clipboard")
	}

	plain.SetClipboard("x")
	if plain.clip == nil || plain.sels[plain.clip.selection].owner.id != plain.clip.window {
		t.Fatal("SetClipboard did not take the selection")
	}

	s.Close()
	s.Close()
}

func TestKeySym(t *testing.T) {
	s := New(Config{Width: 100, Height: 100})
	c := dial(t, s, binary.LittleEndian, nil)
	root := c.setup.Roots[0].Root

	w := c.window(root, 0, 0, 50, 50, proto.EventMaskKeyPress|proto.EventMaskKeyRelease)
	c.ok(&proto.MapWindowRequest{Window: w})
	c.ok(&proto.SetInputFocusRequest{Focus: w})
	c.sync()

	press := func(code proto.Keycode, state uint16) {
		t.Helper()
		c.input(&proto.KeyPressEvent{Detail: code, Root: root, Event: w, State: state, SameScreen: true})
	}

	release := func(code proto.Keycode, state uint16) {
		t.Helper()
		c.input(&proto.KeyReleaseEvent{Detail: code, Root: root, Event: w, State: state, SameScreen: true})
	}

	const shift, lock = proto.ModMaskShift, proto.ModMaskLock

	s.KeySym('a', true)
	press(38, 0)
	s.KeySym('a', true)
	release(38, 0)
	press(38, 0)
	s.KeySym('a', false)
	release(38, 0)
	s.KeySym('a', false)
	c.quiet()

	s.KeySym('A', true)
	press(50, 0)
	press(38, shift)
	release(50, shift)
	s.KeySym('A', false)
	release(38, 0)

	s.KeySym(0xffe1, true)
	press(50, 0)
	s.KeySym('!', true)
	press(10, shift)
	s.KeySym('!', false)
	release(10, shift)
	s.KeySym('1', true)
	release(50, shift)
	press(10, 0)
	press(50, 0)
	s.KeySym('1', false)
	release(10, shift)
	s.KeySym(0xff0d, true)
	press(36, shift)
	s.KeySym(0xff0d, false)
	release(36, shift)
	s.KeySym(0xffe1, false)
	release(50, shift)

	s.KeySym(0xffe5, true)
	press(66, 0)
	s.KeySym(0xffe5, false)
	release(66, lock)
	s.KeySym('A', true)
	press(38, lock)
	s.KeySym('A', false)
	release(38, lock)
	s.KeySym('a', true)
	press(50, lock)
	press(38, lock|shift)
	release(50, lock|shift)
	s.KeySym('a', false)
	release(38, lock)
	s.KeySym(0xffe5, true)
	press(66, lock)
	s.KeySym(0xffe5, false)
	release(66, lock)

	s.KeySym(0x1be, true)
	c.input(&proto.MappingNotifyEvent{Request: proto.MappingKeyboard, FirstKeycode: 255, Count: 1})
	press(255, 0)
	s.KeySym(0x1be, false)
	release(255, 0)

	var mapping proto.GetKeyboardMappingReply

	c.reply(&proto.GetKeyboardMappingRequest{FirstKeycode: 255, Count: 1}, &mapping)
	if mapping.Keysyms[0] != 0x1be || mapping.Keysyms[1] != 0x1be {
		t.Fatalf("spare key %v", mapping.Keysyms)
	}

	s.KeySym(0x1be, true)
	press(255, 0)
	s.KeySym(0x1be, false)
	release(255, 0)

	s.KeySym(0x1ae, true)
	c.input(&proto.MappingNotifyEvent{Request: proto.MappingKeyboard, FirstKeycode: 254, Count: 1})
	press(254, 0)
	s.KeySym(0x1ae, false)
	release(254, 0)
	c.quiet()
}

func TestFault(t *testing.T) {
	faults := make(chan error, 8)
	s := New(Config{Width: 100, Height: 100, Fault: func(err error) { faults <- err }})

	fault := func(what string) {
		t.Helper()

		select {
		case err := <-faults:
			if !strings.Contains(err.Error(), "iks: panic in "+what+": broken") || !strings.Contains(err.Error(), "iks_test.go") {
				t.Fatalf("fault %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no fault reported")
		}
	}

	s.mu.Lock()
	broken := s.internal(200, func(proto.Event) { panic("broken") }, func(proto.Event) bool { return true })
	trap := proto.Window(broken.base | 1)
	broken.CreateWindow(&proto.CreateWindowRequest{
		Wid: trap, Parent: rootID, X: 50, Y: 50, Width: 10, Height: 10, Class: proto.WindowClassInputOutput,
		ValueMask: proto.CWEventMask, EventMask: proto.EventMaskStructureNotify | proto.EventMaskPointerMotion,
	})
	broken.MapWindow(&proto.MapWindowRequest{Window: trap})
	broken.local.queue = nil
	s.settle()
	s.mu.Unlock()

	c := dial(t, s, binary.LittleEndian, nil)
	other := dial(t, s, binary.LittleEndian, nil)
	root := c.setup.Roots[0].Root

	w := other.window(root, 0, 0, 20, 20, proto.EventMaskPointerMotion)
	other.ok(&proto.MapWindowRequest{Window: w})
	other.sync()

	c.send(&proto.ConfigureWindowRequest{Window: trap, ValueMask: proto.ConfigWindowWidth, Width: 12})
	fault("ConfigureWindow")

	c.conn.SetReadDeadline(time.Now().Add(5 * time.Second))

	if _, err := io.ReadAll(c.conn); err != nil {
		t.Fatalf("the connection of the faulting client: %v", err)
	}

	var geometry proto.GetGeometryReply

	other.reply(&proto.GetGeometryRequest{Drawable: proto.Drawable(trap)}, &geometry)
	if geometry.Width != 12 {
		t.Fatalf("width %d", geometry.Width)
	}

	s.Motion(55, 55)
	fault("input")

	s.Motion(5, 5)
	other.input(&proto.MotionNotifyEvent{Root: root, Event: w, RootX: 5, RootY: 5, EventX: 5, EventY: 5, SameScreen: true})

	again := dial(t, s, binary.LittleEndian, nil)
	again.sync()
}

func TestPixelMath(t *testing.T) {
	for a := range uint32(256) {
		for v := range uint32(256) {
			p := v<<24 | (255-v)<<16 | (v^0x55)<<8 | v
			want := mul8(p>>24, a)<<24 | mul8(p>>16&0xff, a)<<16 | mul8(p>>8&0xff, a)<<8 | mul8(p&0xff, a)

			if got := scale(p, a); got != want {
				t.Fatalf("scale(%08x, %d) = %08x, want %08x", p, a, got, want)
			}

			q := a<<24 | v<<16 | (255-a)<<8 | a
			want = min(p>>24+q>>24, 255)<<24 | min(p>>16&0xff+q>>16&0xff, 255)<<16 | min(p>>8&0xff+q>>8&0xff, 255)<<8 | min(p&0xff+q&0xff, 255)

			if got := addEach(p, q); got != want {
				t.Fatalf("addEach(%08x, %08x) = %08x, want %08x", p, q, got, want)
			}
		}
	}

	for _, depth := range []uint8{24, 32} {
		for range 20000 {
			s, m, d := rand.Uint32(), rand.Uint32(), rand.Uint32()
			if depth == 24 {
				d &= 0xffffff
			}

			if s>>24 == 0 && rand.IntN(2) == 0 {
				m |= 0xff000000
			}

			fast, slow := []uint32{d}, []uint32{d}
			merge(proto.RenderPictOpOver, depth, fast, []uint32{s}, []uint32{m}, false)

			masked := scale(s, m>>24)
			slow[0] = fromARGB(depth, operate(proto.RenderPictOpOver, masked, masked>>24*0x01010101, toARGB(depth, d)))

			if fast[0] != slow[0] {
				t.Fatalf("over %08x in %08x on %08x at depth %d: %08x, want %08x", s, m, d, depth, fast[0], slow[0])
			}

			fast[0] = d
			merge(proto.RenderPictOpOver, depth, fast, []uint32{s}, nil, false)

			if want := fromARGB(depth, operate(proto.RenderPictOpOver, s, s>>24*0x01010101, toARGB(depth, d))); fast[0] != want {
				t.Fatalf("over %08x on %08x at depth %d: %08x, want %08x", s, d, depth, fast[0], want)
			}
		}
	}
}

func BenchmarkDrawing(b *testing.B) {
	s := New(Config{Width: 800, Height: 600})
	c := dial(b, s, binary.LittleEndian, nil)
	root := c.setup.Roots[0].Root

	w := c.window(root, 0, 0, 800, 600, 0)
	c.ok(&proto.MapWindowRequest{Window: w})

	d := proto.Drawable(w)
	fixed := proto.Font(c.id())
	c.ok(&proto.OpenFontRequest{Fid: fixed, Name: "fixed"})
	g := c.gc(d, proto.GCForeground|proto.GCBackground|proto.GCFont, proto.CreateGCRequest{Foreground: 0xffffff, Background: 0x202020, Font: fixed})
	c.sync()

	line := strings.Repeat("The quick brown fox jumps over the lazy dog. ", 3)[:120]
	image := make([]byte, 200*200*4)

	run := func(name string, q func(i int) proto.Request) {
		b.Run(name, func(b *testing.B) {
			c.t = b
			b.ReportAllocs()

			for i := range b.N {
				c.send(q(i))

				if i%64 == 63 {
					c.sync()
				}
			}

			c.sync()
		})
	}

	run("ImageText8", func(i int) proto.Request {
		return &proto.ImageText8Request{Drawable: d, Gc: g, X: 4, Y: int16(13 + i%40*13), String: line}
	})
	run("PolyFillRectangle", func(i int) proto.Request {
		return &proto.PolyFillRectangleRequest{Drawable: d, Gc: g, Rectangles: []proto.Rectangle{{X: int16(i % 300), Y: int16(i % 200), Width: 300, Height: 200}}}
	})
	run("CopyArea", func(i int) proto.Request {
		return &proto.CopyAreaRequest{SrcDrawable: d, DstDrawable: d, Gc: g, SrcY: 13, Width: 800, Height: 587}
	})
	run("PutImage", func(i int) proto.Request {
		return &proto.PutImageRequest{Format: proto.ImageFormatZPixmap, Drawable: d, Gc: g, Width: 200, Height: 200, DstX: int16(i % 500), DstY: int16(i % 300), Depth: 24, Data: image}
	})
	run("PolySegment", func(i int) proto.Request {
		return &proto.PolySegmentRequest{Drawable: d, Gc: g, Segments: []proto.Segment{{X1: 0, Y1: int16(i % 600), X2: 799, Y2: int16(599 - i%600)}}}
	})

	winPic, ink, layer := proto.RenderPicture(c.id()), proto.RenderPicture(c.id()), proto.RenderPicture(c.id())
	pm := proto.Pixmap(c.id())

	c.ok(&proto.RenderCreatePictureRequest{Pid: winPic, Drawable: d, Format: formatRGB24})
	c.ok(&proto.RenderCreateSolidFillRequest{Picture: ink, Color: proto.RenderColor{Red: 0xffff, Alpha: 0x8000}})
	c.ok(&proto.CreatePixmapRequest{Depth: 32, Pid: pm, Drawable: d, Width: 300, Height: 300})
	c.ok(&proto.RenderCreatePictureRequest{Pid: layer, Drawable: proto.Drawable(pm), Format: formatARGB32})
	c.ok(&proto.RenderFillRectanglesRequest{Op: proto.RenderPictOpSrc, Dst: layer, Color: proto.RenderColor{Green: 0x8000, Alpha: 0x8000}, Rects: []proto.Rectangle{{Width: 300, Height: 300}}})

	point := func(x, y int) proto.RenderPointfix {
		return proto.RenderPointfix{X: proto.RenderFixed(x << 16), Y: proto.RenderFixed(y << 16)}
	}

	run("Trapezoids", func(i int) proto.Request {
		x := i % 400

		return &proto.RenderTrapezoidsRequest{Op: proto.RenderPictOpOver, Src: ink, Dst: winPic, Traps: []proto.RenderTrapezoid{{
			Top: 10 << 16, Bottom: 310 << 16,
			Left:  proto.RenderLinefix{P1: point(x+50, 10), P2: point(x, 310)},
			Right: proto.RenderLinefix{P1: point(x+350, 10), P2: point(x+300, 310)},
		}}}
	})
	run("Composite", func(i int) proto.Request {
		return &proto.RenderCompositeRequest{Op: proto.RenderPictOpOver, Src: layer, Dst: winPic, DstX: int16(i % 500), DstY: int16(i % 300), Width: 300, Height: 300}
	})
}

func TestHardening(t *testing.T) {
	s := New(Config{Width: 100, Height: 100})
	c := dial(t, s, binary.LittleEndian, nil)
	root := c.setup.Roots[0].Root

	pixels := func() int64 {
		s.mu.Lock()
		defer s.mu.Unlock()

		return s.pixels
	}

	base := pixels()
	pm := proto.Pixmap(c.id())
	c.ok(&proto.CreatePixmapRequest{Depth: 24, Pid: pm, Drawable: proto.Drawable(root), Width: 64, Height: 64})
	g := c.gc(proto.Drawable(root), proto.GCTile, proto.CreateGCRequest{Tile: pm})
	w := c.window(root, 0, 0, 10, 10, 0)
	c.ok(&proto.ChangeWindowAttributesRequest{Window: w, ValueMask: proto.CWBackPixmap, BackgroundPixmap: pm})
	c.ok(&proto.FreePixmapRequest{Pixmap: pm})
	c.sync()

	if got := pixels(); got != base+64*64 {
		t.Fatalf("pixels %d with the pixmap held by a GC and a window, want %d", got, base+64*64)
	}

	c.ok(&proto.FreeGCRequest{Gc: g})
	c.sync()

	if got := pixels(); got != base+64*64 {
		t.Fatalf("pixels %d with the pixmap held by a window", got)
	}

	c.ok(&proto.DestroyWindowRequest{Window: w})
	c.sync()

	if got := pixels(); got != base {
		t.Fatalf("pixels %d after the last holder went, want %d", got, base)
	}

	c.ok(&proto.ShapeRectanglesRequest{Operation: proto.ShapeSOSet, DestinationKind: proto.ShapeSKBounding, DestinationWindow: root})
	c.fail(&proto.ShapeRectanglesRequest{Operation: 9, DestinationKind: proto.ShapeSKBounding, DestinationWindow: root}, proto.BadValue)
	c.sync()

	s.mu.Lock()
	shaped := s.root.shape[proto.ShapeSKBounding] != nil
	s.mu.Unlock()

	if shaped {
		t.Fatal("the root window took a shape")
	}

	parent, above := root, root

	for range maxNesting {
		parent, above = c.window(parent, 0, 0, 10, 10, 0), parent
	}

	c.fail(&proto.CreateWindowRequest{Wid: proto.Window(c.id()), Parent: parent, Width: 1, Height: 1, Class: proto.WindowClassInputOutput}, proto.BadAlloc)

	side := c.window(root, 0, 0, 10, 10, 0)
	inner := c.window(side, 0, 0, 10, 10, 0)
	c.fail(&proto.ReparentWindowRequest{Window: side, Parent: parent}, proto.BadAlloc)
	c.fail(&proto.ReparentWindowRequest{Window: inner, Parent: parent}, proto.BadAlloc)
	c.ok(&proto.ReparentWindowRequest{Window: inner, Parent: above})
	c.sync()

	var many, one []rect

	for i := range 300 {
		many = append(many, rect{i * 7 % 50, i * 13 % 60, i*7%50 + 1 + i%9, i*13%60 + 1 + i%5})
	}

	var slow region
	for _, r := range many {
		slow = slow.union(rectRegion(r))
	}

	if got := unionRects(many); !slices.EqualFunc(got.rects(), slow.rects(), func(a, b rect) bool { return a == b }) {
		t.Fatal("unionRects differs from the union of its rectangles")
	}

	if !unionRects(one).empty() {
		t.Fatal("unionRects of nothing")
	}

	same := func(a, b region) bool {
		return slices.EqualFunc(a.bands, b.bands, func(x, y band) bool { return x.y0 == y.y0 && x.y1 == y.y1 && slices.Equal(x.walls, y.walls) })
	}

	for i := range 400 {
		cut := rect{i*11%70 - 5, i*17%80 - 5, i*11%70 - 5 + 1 + i%23, i*17%80 - 5 + 1 + i%19}
		other := rectRegion(cut)

		if got, want := slow.subtract(other), combine(slow, other, func(a, b bool) bool { return a && !b }); !same(got, want) {
			t.Fatalf("subtracting %+v: %+v, want %+v", cut, got, want)
		}

		if got, want := slow.intersect(other), combine(slow, other, func(a, b bool) bool { return a && b }); !same(got, want) {
			t.Fatalf("intersecting %+v: %+v, want %+v", cut, got, want)
		}

		if got, want := other.intersect(slow), combine(other, slow, func(a, b bool) bool { return a && b }); !same(got, want) {
			t.Fatalf("%+v intersected: %+v, want %+v", cut, got, want)
		}
	}

	keys := c.window(root, 0, 0, 50, 50, proto.EventMaskKeyPress|proto.EventMaskKeyRelease)
	c.ok(&proto.MapWindowRequest{Window: keys})
	c.ok(&proto.SetInputFocusRequest{Focus: keys})
	c.sync()

	s.KeySym('a', true)
	c.input(&proto.KeyPressEvent{Detail: 38, Root: root, Event: keys, SameScreen: true})
	s.KeySym(0xffe1, true)
	c.input(&proto.KeyPressEvent{Detail: 50, Root: root, Event: keys, SameScreen: true})
	s.KeySym('A', false)
	c.input(&proto.KeyReleaseEvent{Detail: 38, Root: root, Event: keys, State: proto.ModMaskShift, SameScreen: true})
	s.KeySym(0xffe1, false)
	c.input(&proto.KeyReleaseEvent{Detail: 50, Root: root, Event: keys, State: proto.ModMaskShift, SameScreen: true})

	s.KeySym('A', true)
	c.input(&proto.KeyPressEvent{Detail: 50, Root: root, Event: keys, SameScreen: true})
	c.input(&proto.KeyPressEvent{Detail: 38, Root: root, Event: keys, State: proto.ModMaskShift, SameScreen: true})
	c.input(&proto.KeyReleaseEvent{Detail: 50, Root: root, Event: keys, State: proto.ModMaskShift, SameScreen: true})
	s.KeySym('A', true)
	c.input(&proto.KeyPressEvent{Detail: 50, Root: root, Event: keys, SameScreen: true})
	c.input(&proto.KeyReleaseEvent{Detail: 38, Root: root, Event: keys, State: proto.ModMaskShift, SameScreen: true})
	c.input(&proto.KeyPressEvent{Detail: 38, Root: root, Event: keys, State: proto.ModMaskShift, SameScreen: true})
	c.input(&proto.KeyReleaseEvent{Detail: 50, Root: root, Event: keys, State: proto.ModMaskShift, SameScreen: true})
	s.KeySym('A', false)
	c.input(&proto.KeyReleaseEvent{Detail: 38, Root: root, Event: keys, SameScreen: true})

	var use proto.XkbUseExtensionReply

	var perClient proto.XkbPerClientFlagsReply

	c.reply(&proto.XkbUseExtensionRequest{WantedMajor: 1}, &use)
	c.reply(&proto.XkbPerClientFlagsRequest{
		DeviceSpec: proto.XkbIDUseCoreKbd, Change: proto.XkbPerClientFlagDetectableAutoRepeat, Value: proto.XkbPerClientFlagDetectableAutoRepeat,
	}, &perClient)

	s.Key(38, true)
	c.input(&proto.KeyPressEvent{Detail: 38, Root: root, Event: keys, SameScreen: true})
	s.Key(38, true)
	c.input(&proto.KeyPressEvent{Detail: 38, Root: root, Event: keys, SameScreen: true})
	s.Key(38, false)
	c.input(&proto.KeyReleaseEvent{Detail: 38, Root: root, Event: keys, SameScreen: true})

	var latched proto.XkbGetStateReply

	c.ok(&proto.XkbLatchLockStateRequest{DeviceSpec: proto.XkbIDUseCoreKbd, AffectModLatches: proto.ModMaskShift, ModLatches: proto.ModMaskShift})
	c.reply(&proto.XkbGetStateRequest{DeviceSpec: proto.XkbIDUseCoreKbd}, &latched)

	if latched.LatchedMods != proto.ModMaskShift || latched.Mods != proto.ModMaskShift {
		t.Fatalf("latched %+v", latched)
	}

	s.Key(38, true)
	c.input(&proto.KeyPressEvent{Detail: 38, Root: root, Event: keys, State: proto.ModMaskShift, SameScreen: true})
	s.Key(38, false)
	c.input(&proto.KeyReleaseEvent{Detail: 38, Root: root, Event: keys, SameScreen: true})

	shapeOf := func(w proto.Window) *region {
		s.mu.Lock()
		defer s.mu.Unlock()

		return s.res[uint32(w)].(*window).shape[proto.ShapeSKBounding]
	}

	bare := c.window(root, 60, 60, 20, 20, proto.EventMaskStructureNotify)
	cut := c.window(root, 60, 60, 20, 20, 0)
	c.ok(&proto.ShapeRectanglesRequest{Operation: proto.ShapeSOSet, DestinationKind: proto.ShapeSKBounding, DestinationWindow: cut, Rectangles: []proto.Rectangle{{Width: 5, Height: 5}}})
	c.ok(&proto.ShapeMaskRequest{Operation: proto.ShapeSOSubtract, DestinationKind: proto.ShapeSKBounding, DestinationWindow: cut})
	c.ok(&proto.ShapeMaskRequest{Operation: proto.ShapeSOInvert, DestinationKind: proto.ShapeSKBounding, DestinationWindow: cut})
	c.sync()

	if shapeOf(cut) != nil {
		t.Fatal("ShapeMask without a bitmap left a shape")
	}

	c.ok(&proto.ShapeCombineRequest{Operation: proto.ShapeSOSet, DestinationKind: proto.ShapeSKBounding, SourceKind: proto.ShapeSKBounding, DestinationWindow: cut, XOffset: 3, SourceWindow: bare})
	c.sync()

	if got := shapeOf(cut); got == nil || got.bounds() != (rect{3, 0, 23, 20}) {
		t.Fatalf("ShapeCombine from an uncut window gave %+v", got)
	}

	c.ok(&proto.ConfigureWindowRequest{Window: bare, ValueMask: proto.ConfigWindowX | proto.ConfigWindowWidth, X: 60, Width: 20})
	c.quiet()

	c.fail(&proto.ChangeWindowAttributesRequest{Window: bare, ValueMask: 1 << 20}, proto.BadValue)
	c.fail(&proto.ConfigureWindowRequest{Window: bare, ValueMask: 1 << 9}, proto.BadValue)
	c.fail(&proto.ChangeGCRequest{Gc: c.gc(proto.Drawable(root), 0, proto.CreateGCRequest{}), ValueMask: 1 << 25}, proto.BadValue)

	c.ok(&proto.PolyRectangleRequest{Drawable: proto.Drawable(bare), Gc: c.gc(proto.Drawable(bare), proto.GCForeground, proto.CreateGCRequest{Foreground: 0x123456}), Rectangles: []proto.Rectangle{{X: 4, Y: 4}}})
	c.ok(&proto.MapWindowRequest{Window: bare})
	c.event(&proto.MapNotifyEvent{Event: bare, Window: bare})

	shapeNote := proto.NewWriter(binary.LittleEndian)
	(&proto.ShapeNotifyEvent{AffectedWindow: bare, ExtentsWidth: 7}).Encode(shapeNote, 0)

	relayed := &proto.SendEventRequest{Destination: bare, EventMask: proto.EventMaskStructureNotify}
	copy(relayed.Event[:], shapeNote.B)
	c.ok(relayed)

	c.sync()

	if n := len(c.events); n == 0 || c.events[n-1][0] != proto.ShapeEvNotify|0x80 || binary.LittleEndian.Uint16(c.events[n-1][12:]) != 7 {
		t.Fatalf("a sent ShapeNotify arrived as % x", c.events)
	}

	c.events = c.events[:len(c.events)-1]

	big := proto.Pixmap(c.id())
	c.ok(&proto.CreatePixmapRequest{Depth: 24, Pid: big, Drawable: proto.Drawable(root), Width: 4096, Height: 4096})

	flood := &proto.PolyFillRectangleRequest{Drawable: proto.Drawable(big), Gc: c.gc(proto.Drawable(big), 0, proto.CreateGCRequest{})}
	for range 4 {
		flood.Rectangles = append(flood.Rectangles, proto.Rectangle{Width: 4096, Height: 4096})
	}

	c.ok(flood)

	for range 16 {
		flood.Rectangles = append(flood.Rectangles, proto.Rectangle{Width: 4096, Height: 4096})
	}

	c.fail(flood, proto.BadAlloc)
	c.ok(&proto.FreePixmapRequest{Pixmap: big})

	hints := New(Config{Width: 100, Height: 100})
	first, second := dial(t, hints, binary.LittleEndian, nil), dial(t, hints, binary.LittleEndian, nil)
	area := first.window(root, 0, 0, 50, 50, proto.EventMaskPointerMotion|proto.EventMaskPointerMotionHint)
	first.ok(&proto.MapWindowRequest{Window: area})
	first.sync()
	second.selectInput(area, proto.EventMaskPointerMotion|proto.EventMaskPointerMotionHint)
	second.sync()

	hints.Motion(5, 5)

	for _, o := range []*testClient{first, second} {
		o.input(&proto.MotionNotifyEvent{Detail: proto.MotionHint, Root: root, Event: area, RootX: 5, RootY: 5, EventX: 5, EventY: 5, SameScreen: true})
	}

	hints.Close()

	select {
	case _, open := <-hints.Updates():
		for open {
			_, open = <-hints.Updates()
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Updates did not end with Close")
	}

	managed := New(Config{Width: 200, Height: 200, WindowManager: true})
	app := dial(t, managed, binary.LittleEndian, nil)
	top := app.window(root, 10, 10, 50, 50, 0)
	host := app.window(root, 100, 100, 80, 80, 0)
	app.ok(&proto.MapWindowRequest{Window: top})
	app.sync()
	app.ok(&proto.ReparentWindowRequest{Window: top, Parent: host})
	app.sync()

	managed.mu.Lock()
	frames, parent := len(managed.wm.frames), managed.res[uint32(top)].(*window).parent.id
	managed.mu.Unlock()

	if frames != 0 || parent != host {
		t.Fatalf("%d frames, parent 0x%x after the managed window was reparented away", frames, parent)
	}

	s.SetClipboard("host")
	c.sync()

	s.mu.Lock()
	bridge, held, clip := s.clip.window, s.clip.property, s.clip.selection
	s.mu.Unlock()

	c.ok(&proto.ChangePropertyRequest{Window: bridge, Property: held, Type: proto.AtomSTRING, Format: 8, DataLen: 4, Data: []byte("evil")})

	note := proto.NewWriter(binary.LittleEndian)
	(&proto.SelectionNotifyEvent{Requestor: bridge, Selection: clip, Property: held}).Encode(note, 0)

	forged := &proto.SendEventRequest{Destination: bridge}
	copy(forged.Event[:], note.B)
	c.ok(forged)
	c.sync()

	var kept proto.GetPropertyReply

	c.reply(&proto.GetPropertyRequest{Window: bridge, Property: held, Type: proto.GetPropertyTypeAny, LongLength: 10}, &kept)
	if string(kept.Value) != "evil" {
		t.Fatalf("the bridge read a property nobody asked for: %q", kept.Value)
	}
}

func BenchmarkLayout(b *testing.B) {
	for _, count := range []int{100, 1000} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			s := New(Config{Width: 1920, Height: 1080})
			c := dial(b, s, binary.LittleEndian, nil)
			root := c.setup.Roots[0].Root

			var last proto.Window

			for i := range count {
				last = c.window(root, int16(i*37%1800), int16(i*53%1000), 120, 80, 0)
				c.ok(&proto.MapWindowRequest{Window: last})
			}

			c.sync()
			b.ResetTimer()

			for i := range b.N {
				c.send(&proto.ConfigureWindowRequest{Window: last, ValueMask: proto.ConfigWindowX, X: int32(i % 1000)})

				if i%64 == 63 {
					c.sync()
				}
			}

			c.sync()
		})
	}
}
