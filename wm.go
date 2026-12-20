package iks

import (
	"encoding/binary"
	"slices"

	"github.com/gen2brain/iks/internal/proto"
)

const (
	wmSlot        = maxClients - 1
	wmBorder      = 2
	wmTitle       = 22
	wmButton      = 16
	wmCorner      = 16
	wmCascade     = 26
	wmDoubleClick = 400
	wmSyncTimeout = 500
	wmIconWidth   = 140
	wmIconGap     = 4
	wmActive      = 0x2f6fab
	wmInactive    = 0x8a8a8a
	wmText        = 0xffffff

	wmFrameEvents = proto.EventMaskSubstructureRedirect | proto.EventMaskSubstructureNotify | proto.EventMaskButtonPress |
		proto.EventMaskButtonRelease | proto.EventMaskPointerMotion | proto.EventMaskLeaveWindow | proto.EventMaskExposure
	wmRootEvents = proto.EventMaskSubstructureRedirect | proto.EventMaskSubstructureNotify
	wmDragEvents = proto.EventMaskButtonPress | proto.EventMaskButtonRelease | proto.EventMaskButtonMotion

	hintUSPosition = 1 << 0
	hintPPosition  = 1 << 2
	hintMinSize    = 1 << 4
	hintMaxSize    = 1 << 5
	hintResizeInc  = 1 << 6
	hintBaseSize   = 1 << 8
	hintGravity    = 1 << 9
)

const (
	edgeLeft = 1 << iota
	edgeRight
	edgeTop
	edgeBottom
	edgeMove
)

const (
	partClient = iota
	partTitle
	partClose
	partMaximize
	partMinimize
	partEdge
)

var moveResizeEdges = [...]int{
	edgeLeft | edgeTop, edgeTop, edgeRight | edgeTop, edgeRight, edgeRight | edgeBottom, edgeBottom, edgeLeft | edgeBottom, edgeLeft, edgeMove,
}

var wmSupported = []string{
	"_NET_SUPPORTED", "_NET_SUPPORTING_WM_CHECK", "_NET_CLIENT_LIST", "_NET_ACTIVE_WINDOW", "_NET_CLOSE_WINDOW",
	"_NET_WM_NAME", "_NET_WM_STATE", "_NET_WM_STATE_FULLSCREEN", "_NET_WM_STATE_MAXIMIZED_VERT", "_NET_WM_STATE_MAXIMIZED_HORZ",
	"_NET_WM_MOVERESIZE", "_NET_MOVERESIZE_WINDOW", "_NET_FRAME_EXTENTS", "_NET_REQUEST_FRAME_EXTENTS", "_NET_WM_WINDOW_TYPE", "_NET_NUMBER_OF_DESKTOPS",
	"_NET_CURRENT_DESKTOP", "_NET_WORKAREA", "_NET_DESKTOP_GEOMETRY", "_NET_DESKTOP_VIEWPORT", "_NET_WM_SYNC_REQUEST",
	"_NET_WM_STATE_HIDDEN",
}

var wmBare = []string{
	"_NET_WM_WINDOW_TYPE_DOCK", "_NET_WM_WINDOW_TYPE_DESKTOP", "_NET_WM_WINDOW_TYPE_SPLASH", "_NET_WM_WINDOW_TYPE_MENU",
	"_NET_WM_WINDOW_TYPE_DROPDOWN_MENU", "_NET_WM_WINDOW_TYPE_POPUP_MENU", "_NET_WM_WINDOW_TYPE_TOOLTIP",
	"_NET_WM_WINDOW_TYPE_NOTIFICATION", "_NET_WM_WINDOW_TYPE_COMBO", "_NET_WM_WINDOW_TYPE_DND",
}

type sizeHints struct {
	flags          uint32
	minW, minH     int
	maxW, maxH     int
	incW, incH     int
	baseW, baseH   int
	gravity        uint32
	x, y           int
	userW, userH   int
	hasMin, hasMax bool
}

var wmCursors = map[int]uint16{
	edgeLeft | edgeTop: 134, edgeTop: 138, edgeRight | edgeTop: 136, edgeRight: 96,
	edgeRight | edgeBottom: 14, edgeBottom: 16, edgeLeft | edgeBottom: 12, edgeLeft: 70,
}

type frame struct {
	win        *window
	client     *window
	title      []uint16
	border     uint16
	decorated  bool
	fullscreen bool
	maximized  bool
	restore    rect
	hints      sizeHints
	transient  proto.Window
	takeFocus  bool
	deletes    bool
	input      bool
	passive    bool
	stale      bool
	cursor     proto.Cursor
	syncs      bool
	counter    proto.SyncCounter
	alarm      proto.SyncAlarm
	serial     int64
	waiting    bool
	since      uint64
	held       *rect
	iconic     bool
	icon       *window
	iconStale  bool
}

type drag struct {
	f      *frame
	edges  int
	part   int
	x, y   int
	start  rect
	active bool
}

type wm struct {
	s       *Server
	c       *client
	active  bool
	frames  map[proto.Window]*frame
	clients map[proto.Window]*frame
	focus   *frame
	check   proto.Window
	ids     uint32
	placed  int
	drag    drag
	cursors map[int]proto.Cursor
	icons   []*frame
	click   struct {
		f    *frame
		time proto.Timestamp
	}
}

func (s *Server) startWM() {
	m := &wm{s: s, frames: map[proto.Window]*frame{}, clients: map[proto.Window]*frame{}}
	m.c = s.internal(wmSlot, func(ev proto.Event) {
		if m.active {
			m.handle(ev)
		}
	}, func(ev proto.Event) bool {
		switch ev.(type) {
		case *proto.ClientMessageEvent, *proto.UnmapNotifyEvent:
			return true
		}

		return false
	})
	s.wm = m
	m.start()
}

func (s *Server) resumeWM() {
	m := s.wm
	if m == nil || m.active || s.root.selector(proto.EventMaskSubstructureRedirect) != nil {
		return
	}

	if sel := s.sels[m.atom("WM_S0")]; sel == nil || sel.client == nil {
		m.start()
	}
}

func (m *wm) atom(name string) proto.Atom { return m.s.intern(name) }

func (m *wm) id() proto.Window {
	for {
		m.ids++

		if id := m.c.base | m.ids&idMask; m.s.res[id] == nil {
			return proto.Window(id)
		}
	}
}

func (m *wm) set(w proto.Window, name string, typ proto.Atom, values ...uint32) {
	data := make([]byte, 4*len(values))
	for i, v := range values {
		binary.LittleEndian.PutUint32(data[i*4:], v)
	}

	m.c.ChangeProperty(&proto.ChangePropertyRequest{Window: w, Property: m.atom(name), Type: typ, Format: 32, DataLen: uint32(len(values)), Data: data})
}

func (m *wm) text(w proto.Window, name, value string) {
	m.c.ChangeProperty(&proto.ChangePropertyRequest{
		Window: w, Property: m.atom(name), Type: m.atom("UTF8_STRING"), Format: 8, DataLen: uint32(len(value)), Data: []byte(value),
	})
}

func (m *wm) start() {
	s := m.s
	m.active = true

	s.selectInput(m.c, s.root, wmRootEvents)

	m.check = m.id()
	m.c.CreateWindow(&proto.CreateWindowRequest{Wid: m.check, Parent: rootID, X: -10, Y: -10, Width: 1, Height: 1, Class: proto.WindowClassInputOnly,
		ValueMask: proto.CWOverrideRedirect, OverrideRedirect: 1})

	var supported []uint32
	for _, name := range wmSupported {
		supported = append(supported, uint32(m.atom(name)))
	}

	now := s.now()
	m.c.SetSelectionOwner(&proto.SetSelectionOwnerRequest{Owner: m.check, Selection: m.atom("WM_S0"), Time: now})

	manager := &proto.ClientMessageEvent{Format: 32, Window: rootID, Type: m.atom("MANAGER")}
	binary.LittleEndian.PutUint32(manager.Data[0:], uint32(now))
	binary.LittleEndian.PutUint32(manager.Data[4:], uint32(m.atom("WM_S0")))
	binary.LittleEndian.PutUint32(manager.Data[8:], uint32(m.check))
	m.send(rootID, proto.EventMaskStructureNotify, manager)

	font := proto.Font(m.id())
	m.cursors = map[int]proto.Cursor{}

	if m.c.OpenFont(&proto.OpenFontRequest{Fid: font, Name: "cursor"}) == nil {
		for edges, glyph := range wmCursors {
			id := proto.Cursor(m.id())

			err := m.c.CreateGlyphCursor(&proto.CreateGlyphCursorRequest{
				Cid: id, SourceFont: font, MaskFont: font, SourceChar: glyph, MaskChar: glyph + 1, BackRed: 0xffff, BackGreen: 0xffff, BackBlue: 0xffff,
			})
			if err == nil {
				m.cursors[edges] = id
			}
		}

		m.c.CloseFont(&proto.CloseFontRequest{Font: font})
	}

	m.set(rootID, "_NET_SUPPORTED", proto.AtomATOM, supported...)
	m.set(rootID, "_NET_SUPPORTING_WM_CHECK", proto.AtomWINDOW, uint32(m.check))
	m.set(m.check, "_NET_SUPPORTING_WM_CHECK", proto.AtomWINDOW, uint32(m.check))
	m.text(m.check, "_NET_WM_NAME", "iks")
	m.set(rootID, "_NET_NUMBER_OF_DESKTOPS", proto.AtomCARDINAL, 1)
	m.set(rootID, "_NET_CURRENT_DESKTOP", proto.AtomCARDINAL, 0)
	m.set(rootID, "_NET_DESKTOP_VIEWPORT", proto.AtomCARDINAL, 0, 0)
	m.set(rootID, "_NET_DESKTOP_GEOMETRY", proto.AtomCARDINAL, uint32(s.root.width), uint32(s.root.height))
	m.set(rootID, "_NET_WORKAREA", proto.AtomCARDINAL, 0, 0, uint32(s.root.width), uint32(s.root.height))
	m.set(rootID, "_NET_ACTIVE_WINDOW", proto.AtomWINDOW, 0)
	m.list()

	for _, w := range slices.Clone(s.root.children) {
		if w.mapped && !w.attr.overrideRedirect && w.class == proto.WindowClassInputOutput && !m.c.owns(uint32(w.id)) {
			m.manage(w)
		}
	}
}

func (m *wm) stop() {
	s := m.s

	for _, w := range slices.Clone(s.root.children) {
		if f := m.frames[w.id]; f != nil {
			if f.iconic {
				m.c.MapWindow(&proto.MapWindowRequest{Window: f.client.id})
			}

			m.unmanage(f, true)
		}
	}

	for _, name := range append([]string{"_NET_ACTIVE_WINDOW"}, wmSupported...) {
		s.deleteProperty(s.root, m.atom(name))
	}

	for _, id := range m.cursors {
		m.c.FreeCursor(&proto.FreeCursorRequest{Cursor: id})
	}

	m.cursors = nil

	m.c.DestroyWindow(&proto.DestroyWindowRequest{Window: m.check})
	s.selectInput(m.c, s.root, 0)
	m.active, m.focus, m.drag, m.c.local.queue = false, nil, drag{}, nil
}

func (m *wm) list() {
	var ids []uint32

	for _, w := range m.s.root.children {
		if f := m.frames[w.id]; f != nil {
			ids = append(ids, uint32(f.client.id))
		}
	}

	m.set(rootID, "_NET_CLIENT_LIST", proto.AtomWINDOW, ids...)
}

func longs(p *property) []uint32 {
	if p == nil || p.format != 32 {
		return nil
	}

	out := make([]uint32, len(p.data)/4)
	for i := range out {
		out[i] = binary.LittleEndian.Uint32(p.data[i*4:])
	}

	return out
}

func (m *wm) has(w *window, name, value string) bool {
	return slices.Contains(longs(w.property(m.atom(name))), uint32(m.atom(value)))
}

func (m *wm) read(f *frame, name proto.Atom) {
	w := f.client

	switch name {
	case proto.AtomWMNAME, m.atom("_NET_WM_NAME"):
		f.title, f.iconStale = f.title[:0], true

		if p := w.property(m.atom("_NET_WM_NAME")); p != nil && p.format == 8 {
			for _, r := range string(p.data) {
				f.title = append(f.title, uint16(min(r, 0xffff)))
			}
		} else if p := w.property(proto.AtomWMNAME); p != nil && p.format == 8 {
			for _, b := range p.data {
				f.title = append(f.title, uint16(b))
			}
		}

		f.stale = true
	case proto.AtomWMNORMALHINTS:
		v := longs(w.property(name))
		h := sizeHints{gravity: proto.GravityNorthWest}

		if len(v) >= 15 {
			h.flags = v[0]
			h.x, h.y, h.userW, h.userH = int(int32(v[1])), int(int32(v[2])), int(int32(v[3])), int(int32(v[4]))

			if h.flags&hintMinSize != 0 {
				h.minW, h.minH, h.hasMin = int(int32(v[5])), int(int32(v[6])), true
			}

			if h.flags&hintMaxSize != 0 {
				h.maxW, h.maxH, h.hasMax = int(int32(v[7])), int(int32(v[8])), true
			}

			if h.flags&hintResizeInc != 0 {
				h.incW, h.incH = int(int32(v[9])), int(int32(v[10]))
			}
		}

		if len(v) >= 18 {
			if h.flags&hintBaseSize != 0 {
				h.baseW, h.baseH = int(int32(v[15])), int(int32(v[16]))
			}

			if h.flags&hintGravity != 0 && v[17] >= proto.GravityNorthWest && v[17] <= proto.GravityStatic {
				h.gravity = v[17]
			}
		}

		if h.flags&hintBaseSize == 0 {
			h.baseW, h.baseH = h.minW, h.minH
		}

		if !h.hasMin {
			h.minW, h.minH = h.baseW, h.baseH
		}

		f.hints = h
	case proto.AtomWMHINTS:
		v := longs(w.property(name))
		f.input = len(v) < 2 || v[0]&1 == 0 || v[1] != 0
	case proto.AtomWMTRANSIENTFOR:
		f.transient = 0
		if v := longs(w.property(name)); len(v) > 0 {
			f.transient = proto.Window(v[0])
		}
	case m.atom("WM_PROTOCOLS"):
		f.takeFocus = m.has(w, "WM_PROTOCOLS", "WM_TAKE_FOCUS")
		f.deletes = m.has(w, "WM_PROTOCOLS", "WM_DELETE_WINDOW")
		f.syncs = m.has(w, "WM_PROTOCOLS", "_NET_WM_SYNC_REQUEST")
	case m.atom("_NET_WM_SYNC_REQUEST_COUNTER"):
		m.forget(f)

		if v := longs(w.property(name)); len(v) > 0 {
			f.counter = proto.SyncCounter(v[0])
		}
	case m.atom("_MOTIF_WM_HINTS"), m.atom("_NET_WM_WINDOW_TYPE"):
		f.decorated = true
		f.passive = false

		if v := longs(w.property(m.atom("_MOTIF_WM_HINTS"))); len(v) >= 3 && v[0]&2 != 0 && v[2] == 0 {
			f.decorated = false
		}

		for _, kind := range wmBare {
			if m.has(w, "_NET_WM_WINDOW_TYPE", kind) {
				f.decorated, f.passive = false, true
			}
		}
	}
}

func (f *frame) extents() (left, top, right, bottom int) {
	switch {
	case !f.decorated || f.fullscreen:
		return 0, 0, 0, 0
	case f.maximized:
		return 0, wmTitle, 0, 0
	}

	return wmBorder, wmTitle, wmBorder, wmBorder
}

func (f *frame) geometry() rect {
	return rect{int(f.win.x), int(f.win.y), int(f.client.width), int(f.client.height)}
}

func (h sizeHints) constrain(width, height int) (int, int) {
	fit := func(v, low, high, base, inc int, bounded bool) int {
		v = max(v, low, 1)

		if bounded && high >= low && high > 0 {
			v = min(v, high)
		}

		if inc > 1 && v > base {
			v = base + (v-base)/inc*inc
		}

		return max(v, 1)
	}

	return fit(width, h.minW, h.maxW, h.baseW, h.incW, h.hasMax), fit(height, h.minH, h.maxH, h.baseH, h.incH, h.hasMax)
}

func (m *wm) shape(f *frame) {
	var sh *region

	if cs := f.client.shape[proto.ShapeSKBounding]; cs != nil {
		l, t, _, _ := f.extents()
		inside := rect{l, t, l + int(f.client.width), t + int(f.client.height)}
		r := rectRegion(rect{0, 0, int(f.win.width), t}).union(cs.translate(l, t).intersect(rectRegion(inside)))
		sh = &r
	}

	if sh != nil || f.win.shape[proto.ShapeSKBounding] != nil {
		m.s.setShape(f.win, proto.ShapeSKBounding, proto.ShapeSOSet, sh)
	}
}

func (m *wm) apply(f *frame, g rect) {
	l, t, r, b := f.extents()
	g.x1, g.y1 = max(1, min(g.x1, 0xffff-l-r)), max(1, min(g.y1, 0xffff-t-b))
	same := int(f.client.width) == g.x1 && int(f.client.height) == g.y1

	m.c.ConfigureWindow(&proto.ConfigureWindowRequest{
		Window:    f.win.id,
		ValueMask: proto.ConfigWindowX | proto.ConfigWindowY | proto.ConfigWindowWidth | proto.ConfigWindowHeight,
		X:         int32(g.x0), Y: int32(g.y0), Width: uint32(g.x1 + l + r), Height: uint32(g.y1 + t + b),
	})
	m.c.ConfigureWindow(&proto.ConfigureWindowRequest{
		Window:    f.client.id,
		ValueMask: proto.ConfigWindowX | proto.ConfigWindowY | proto.ConfigWindowWidth | proto.ConfigWindowHeight | proto.ConfigWindowBorderWidth,
		X:         int32(l), Y: int32(t), Width: uint32(g.x1), Height: uint32(g.y1),
	})

	if same {
		m.send(f.client.id, proto.EventMaskStructureNotify, &proto.ConfigureNotifyEvent{
			Event: f.client.id, Window: f.client.id, X: int16(g.x0 + l), Y: int16(g.y0 + t), Width: f.client.width, Height: f.client.height,
		})
	}

	m.shape(f)
	f.stale = true
}

func (m *wm) forget(f *frame) {
	if f.alarm != 0 {
		m.c.SyncDestroyAlarm(&proto.SyncDestroyAlarmRequest{Alarm: f.alarm})
	}

	f.counter, f.alarm, f.waiting, f.held = 0, 0, false, nil
}

func (m *wm) request(f *frame) bool {
	ct, ok := m.s.res[uint32(f.counter)].(*syncCounter)
	if !f.syncs || !ok {
		return false
	}

	f.serial = max(f.serial, ct.value) + 1
	value := syncInt64(f.serial)

	if f.alarm == 0 {
		id := proto.SyncAlarm(m.id())

		err := m.c.SyncCreateAlarm(&proto.SyncCreateAlarmRequest{
			Id: id, ValueMask: proto.SyncCACounter | proto.SyncCAValue | proto.SyncCATestType | proto.SyncCADelta | proto.SyncCAEvents,
			Counter: f.counter, Value: value, TestType: proto.SyncTESTTYPEPositiveComparison, Events: 1,
		})
		if err != nil {
			return false
		}

		f.alarm = id
	} else if m.c.SyncChangeAlarm(&proto.SyncChangeAlarmRequest{Id: f.alarm, ValueMask: proto.SyncCAValue, Value: value}) != nil {
		return false
	}

	ev := &proto.ClientMessageEvent{Format: 32, Window: f.client.id, Type: m.atom("WM_PROTOCOLS")}
	binary.LittleEndian.PutUint32(ev.Data[0:], uint32(m.atom("_NET_WM_SYNC_REQUEST")))
	binary.LittleEndian.PutUint32(ev.Data[4:], uint32(m.s.now()))
	binary.LittleEndian.PutUint32(ev.Data[8:], value.Lo)
	binary.LittleEndian.PutUint32(ev.Data[12:], uint32(value.Hi))
	m.send(f.client.id, 0, ev)

	f.waiting, f.since = true, m.s.ticks()

	return true
}

func (m *wm) resize(f *frame, g rect) {
	if g.x1 == int(f.client.width) && g.y1 == int(f.client.height) {
		f.held = nil
		m.apply(f, g)

		return
	}

	if f.waiting && m.s.ticks()-f.since < wmSyncTimeout {
		f.held = &g
		return
	}

	f.held = nil
	m.request(f)
	m.apply(f, g)
}

func (m *wm) drawn(ev *proto.SyncAlarmNotifyEvent) {
	for _, f := range m.frames {
		if f.alarm != ev.Alarm {
			continue
		}

		if int64Of(ev.CounterValue) < f.serial || ev.State == proto.SyncALARMSTATEDestroyed {
			return
		}

		f.waiting = false

		if f.held != nil {
			m.resize(f, *f.held)
		}

		return
	}
}

func (m *wm) send(to proto.Window, mask uint32, ev proto.Event) {
	w := proto.NewWriter(binary.LittleEndian)
	ev.Encode(w, 0)

	q := &proto.SendEventRequest{Destination: to, EventMask: mask}
	copy(q.Event[:], w.B)
	m.c.SendEvent(q)
}

func (m *wm) message(f *frame, protocol string) {
	ev := &proto.ClientMessageEvent{Format: 32, Window: f.client.id, Type: m.atom("WM_PROTOCOLS")}
	binary.LittleEndian.PutUint32(ev.Data[0:], uint32(m.atom(protocol)))
	binary.LittleEndian.PutUint32(ev.Data[4:], uint32(m.s.now()))
	m.send(f.client.id, 0, ev)
}

func (m *wm) state(f *frame) {
	var atoms []uint32

	if f.fullscreen {
		atoms = append(atoms, uint32(m.atom("_NET_WM_STATE_FULLSCREEN")))
	}

	if f.maximized {
		atoms = append(atoms, uint32(m.atom("_NET_WM_STATE_MAXIMIZED_VERT")), uint32(m.atom("_NET_WM_STATE_MAXIMIZED_HORZ")))
	}

	if f.iconic {
		atoms = append(atoms, uint32(m.atom("_NET_WM_STATE_HIDDEN")))
	}

	l, t, r, b := f.extents()
	m.set(f.client.id, "_NET_WM_STATE", proto.AtomATOM, atoms...)
	m.set(f.client.id, "_NET_FRAME_EXTENTS", proto.AtomCARDINAL, uint32(l), uint32(r), uint32(t), uint32(b))
}

func (m *wm) resized() {
	if !m.active {
		return
	}

	root := m.s.root
	m.set(rootID, "_NET_DESKTOP_GEOMETRY", proto.AtomCARDINAL, uint32(root.width), uint32(root.height))
	m.set(rootID, "_NET_WORKAREA", proto.AtomCARDINAL, 0, 0, uint32(root.width), uint32(root.height))

	for _, w := range slices.Clone(root.children) {
		if f := m.frames[w.id]; f != nil && (f.fullscreen || f.maximized) {
			l, t, r, b := f.extents()
			m.apply(f, rect{0, 0, int(root.width) - l - r, int(root.height) - t - b})
		}
	}

	m.arrange()
}

func (m *wm) arrange() {
	root := m.s.root
	row := max(1, (int(root.width)-wmIconGap)/(wmIconWidth+wmIconGap))

	for i, f := range m.icons {
		x := wmIconGap + i%row*(wmIconWidth+wmIconGap)
		y := int(root.height) - (i/row+1)*(wmTitle+wmIconGap)

		m.c.ConfigureWindow(&proto.ConfigureWindowRequest{Window: f.icon.id, ValueMask: proto.ConfigWindowX | proto.ConfigWindowY, X: int32(x), Y: int32(y)})
	}
}

func (m *wm) next() {
	m.focus = nil

	for _, w := range slices.Backward(m.s.root.children) {
		if o := m.frames[w.id]; o != nil && !o.passive && !o.iconic {
			m.activate(o)
			break
		}
	}

	if m.focus == nil {
		m.set(rootID, "_NET_ACTIVE_WINDOW", proto.AtomWINDOW, 0)
		m.c.SetInputFocus(&proto.SetInputFocusRequest{RevertTo: proto.InputFocusPointerRoot, Focus: proto.InputFocusPointerRoot})
	}
}

func (m *wm) unicon(f *frame) {
	if f.icon != nil {
		m.c.DestroyWindow(&proto.DestroyWindowRequest{Window: f.icon.id})
		f.icon = nil
	}

	m.icons = slices.DeleteFunc(m.icons, func(o *frame) bool { return o == f })
	m.arrange()
}

func (m *wm) iconify(f *frame) {
	if f.iconic || f.passive {
		return
	}

	id := m.id()

	err := m.c.CreateWindow(&proto.CreateWindowRequest{
		Wid: id, Parent: rootID, Width: wmIconWidth, Height: wmTitle, Class: proto.WindowClassInputOutput,
		ValueMask: proto.CWOverrideRedirect | proto.CWEventMask, OverrideRedirect: 1, EventMask: proto.EventMaskButtonPress | proto.EventMaskExposure,
	})
	if err != nil {
		return
	}

	if m.drag.f == f {
		m.end()
	}

	f.iconic, f.icon, f.iconStale = true, m.s.res[uint32(id)].(*window), true
	m.icons = append(m.icons, f)
	m.arrange()

	m.c.UnmapWindow(&proto.UnmapWindowRequest{Window: f.win.id})
	m.c.UnmapWindow(&proto.UnmapWindowRequest{Window: f.client.id})
	m.c.MapWindow(&proto.MapWindowRequest{Window: id})
	m.set(f.client.id, "WM_STATE", m.atom("WM_STATE"), 3, 0)
	m.state(f)

	if m.focus == f {
		m.next()
	}
}

func (m *wm) deiconify(f *frame) {
	if !f.iconic {
		return
	}

	f.iconic = false
	m.unicon(f)
	m.c.MapWindow(&proto.MapWindowRequest{Window: f.client.id})
	m.c.MapWindow(&proto.MapWindowRequest{Window: f.win.id})
	m.set(f.client.id, "WM_STATE", m.atom("WM_STATE"), 1, 0)
	m.state(f)
	m.activate(f)
}

func (m *wm) fill(f *frame, fullscreen, maximized bool) {
	if !f.fullscreen && !f.maximized {
		f.restore = f.geometry()
	}

	f.fullscreen, f.maximized = fullscreen, maximized
	g := f.restore

	if fullscreen || maximized {
		l, t, r, b := f.extents()
		g = rect{0, 0, int(m.s.root.width) - l - r, int(m.s.root.height) - t - b}
	}

	m.apply(f, g)
	m.state(f)
}

func (m *wm) place(f *frame) rect {
	s := m.s
	w := f.client
	l, t, r, b := f.extents()
	screenW, screenH := int(s.root.width), int(s.root.height)
	width, height := min(int(w.width), screenW-l-r), min(int(w.height), screenH-t-b)
	width, height = f.hints.constrain(width, height)
	x, y := int(w.x), int(w.y)

	switch {
	case f.passive || !f.decorated && (x != 0 || y != 0):
	case f.hints.flags&hintUSPosition != 0 || f.hints.flags&hintPPosition != 0 && (x != 0 || y != 0):
		x, y = m.gravitate(f, x, y)
	case m.clients[f.transient] != nil:
		p := m.clients[f.transient].win
		x = int(p.x) + (int(p.width)-width-l-r)/2
		y = int(p.y) + (int(p.height)-height-t-b)/2
	default:
		step := m.placed % 8 * wmCascade
		m.placed++
		x, y = step+wmCascade, step+wmCascade

		if x+width+l+r > screenW {
			x = max(0, screenW-width-l-r)
		}

		if y+height+t+b > screenH {
			y = max(0, screenH-height-t-b)
		}
	}

	if !f.passive {
		x, y = min(max(x, wmCorner-width-l-r), screenW-wmCorner), min(max(y, 0), screenH-max(t, wmCorner))
	}

	return rect{x, y, width, height}
}

func (m *wm) gravitate(f *frame, x, y int) (int, int) {
	l, t, r, b := f.extents()
	ob := int(f.border)

	switch f.hints.gravity {
	case proto.GravityNorth, proto.GravityCenter, proto.GravitySouth:
		x += ob - (l+r)/2
	case proto.GravityNorthEast, proto.GravityEast, proto.GravitySouthEast:
		x += 2*ob - l - r
	case proto.GravityStatic:
		x += ob - l
	}

	switch f.hints.gravity {
	case proto.GravityWest, proto.GravityCenter, proto.GravityEast:
		y += ob - (t+b)/2
	case proto.GravitySouthWest, proto.GravitySouth, proto.GravitySouthEast:
		y += 2*ob - t - b
	case proto.GravityStatic:
		y += ob - t
	}

	return x, y
}

func (m *wm) manage(w *window) {
	s := m.s
	f := &frame{client: w, border: w.border, decorated: true, input: true, stale: true}

	for _, name := range []proto.Atom{
		proto.AtomWMNAME, proto.AtomWMNORMALHINTS, proto.AtomWMHINTS, proto.AtomWMTRANSIENTFOR, m.atom("WM_PROTOCOLS"), m.atom("_MOTIF_WM_HINTS"),
		m.atom("_NET_WM_SYNC_REQUEST_COUNTER"),
	} {
		m.read(f, name)
	}

	g := m.place(f)
	l, t, r, b := f.extents()
	id := m.id()

	err := m.c.CreateWindow(&proto.CreateWindowRequest{
		Wid: id, Parent: rootID, X: int16(g.x0), Y: int16(g.y0), Width: uint16(g.x1 + l + r), Height: uint16(g.y1 + t + b),
		Class: proto.WindowClassInputOutput, ValueMask: proto.CWOverrideRedirect | proto.CWEventMask, OverrideRedirect: 1, EventMask: wmFrameEvents,
	})
	if err != nil {
		return
	}

	f.win = s.res[uint32(id)].(*window)
	m.frames[id], m.clients[w.id] = f, f

	s.selectInput(m.c, w, w.mask(m.c)|proto.EventMaskPropertyChange)

	if !slices.Contains(w.shapeSelects, m.c) {
		w.shapeSelects = append(w.shapeSelects, m.c)
	}

	m.c.ReparentWindow(&proto.ReparentWindowRequest{Window: w.id, Parent: id, X: int16(l), Y: int16(t)})
	m.c.GrabButton(&proto.GrabButtonRequest{
		GrabWindow: id, EventMask: wmDragEvents, PointerMode: proto.GrabModeSync, KeyboardMode: proto.GrabModeAsync,
		Button: proto.ButtonIndexAny, Modifiers: proto.ModMaskAny,
	})

	fullscreen := m.has(w, "_NET_WM_STATE", "_NET_WM_STATE_FULLSCREEN")
	maximized := m.has(w, "_NET_WM_STATE", "_NET_WM_STATE_MAXIMIZED_VERT") && m.has(w, "_NET_WM_STATE", "_NET_WM_STATE_MAXIMIZED_HORZ")

	m.apply(f, g)

	if fullscreen || maximized {
		m.fill(f, fullscreen, maximized)
	}

	m.state(f)
	m.set(w.id, "WM_STATE", m.atom("WM_STATE"), 1, 0)
	m.c.MapWindow(&proto.MapWindowRequest{Window: w.id})
	m.c.MapWindow(&proto.MapWindowRequest{Window: id})
	m.list()

	if !f.passive {
		m.activate(f)
	}
}

func (m *wm) unmanage(f *frame, keep bool) {
	s := m.s

	delete(m.frames, f.win.id)
	delete(m.clients, f.client.id)

	if m.drag.f == f {
		if m.drag.active {
			m.c.UngrabPointer(&proto.UngrabPointerRequest{})
		}

		m.drag = drag{}
	}

	if w := f.client; keep && !w.dead {
		l, t, _, _ := f.extents()
		w.shapeSelects = slices.DeleteFunc(w.shapeSelects, func(o *client) bool { return o == m.c })
		s.selectInput(m.c, w, 0)

		if w.parent == f.win {
			m.c.ConfigureWindow(&proto.ConfigureWindowRequest{Window: w.id, ValueMask: proto.ConfigWindowBorderWidth, BorderWidth: uint32(f.border)})
			m.c.ReparentWindow(&proto.ReparentWindowRequest{Window: w.id, Parent: rootID, X: f.win.x + int16(l), Y: f.win.y + int16(t)})
		}

		if w.mapped {
			s.deleteProperty(w, m.atom("_NET_FRAME_EXTENTS"))
		} else {
			s.deleteProperty(w, m.atom("WM_STATE"))
			s.deleteProperty(w, m.atom("_NET_WM_STATE"))
		}
	}

	m.forget(f)
	m.unicon(f)
	m.c.DestroyWindow(&proto.DestroyWindowRequest{Window: f.win.id})

	if m.click.f == f {
		m.click.f = nil
	}

	if m.focus == f {
		m.next()
	}

	m.list()
}

func (m *wm) raise(f *frame) {
	group := []*frame{f}

	for i := 0; i < len(group); i++ {
		m.c.ConfigureWindow(&proto.ConfigureWindowRequest{Window: group[i].win.id, ValueMask: proto.ConfigWindowStackMode, StackMode: proto.StackModeAbove})

		for _, w := range m.s.root.children {
			if o := m.frames[w.id]; o != nil && o.transient == group[i].client.id && !slices.Contains(group, o) {
				group = append(group, o)
			}
		}
	}
}

func (m *wm) activate(f *frame) {
	if f.iconic {
		m.deiconify(f)
		return
	}

	m.raise(f)

	changed := m.focus != f
	if changed {
		if m.focus != nil {
			m.focus.stale = true
		}

		m.focus, f.stale = f, true
		m.set(rootID, "_NET_ACTIVE_WINDOW", proto.AtomWINDOW, uint32(f.client.id))
	}

	if f.input {
		m.c.SetInputFocus(&proto.SetInputFocusRequest{RevertTo: proto.InputFocusPointerRoot, Focus: f.client.id})
	}

	if f.takeFocus && changed {
		m.message(f, "WM_TAKE_FOCUS")
	}
}

func (m *wm) close(f *frame) {
	if f.deletes {
		m.message(f, "WM_DELETE_WINDOW")
		return
	}

	m.c.KillClient(&proto.KillClientRequest{Resource: uint32(f.client.id)})
}

func (f *frame) buttons() (closing, maximizing, minimizing rect) {
	_, t, r, _ := f.extents()
	y := (t - wmButton) / 2
	x := int(f.win.width) - r - wmButton - 2
	step := wmButton + 2

	return rect{x, y, x + wmButton, y + wmButton}, rect{x - step, y, x - step + wmButton, y + wmButton}, rect{x - 2*step, y, x - 2*step + wmButton, y + wmButton}
}

func (f *frame) part(x, y int) (int, int) {
	l, t, r, b := f.extents()
	width, height := int(f.win.width), int(f.win.height)

	if x >= l && y >= t && x < width-r && y < height-b {
		return partClient, 0
	}

	closing, maximizing, minimizing := f.buttons()

	switch {
	case closing.contains(x, y):
		return partClose, 0
	case maximizing.contains(x, y):
		return partMaximize, 0
	case minimizing.contains(x, y):
		return partMinimize, 0
	}

	edges := 0

	if !f.maximized {
		switch {
		case x < l || x < wmCorner && (y < wmBorder || y >= height-b):
			edges |= edgeLeft
		case x >= width-r || x >= width-wmCorner && (y < wmBorder || y >= height-b):
			edges |= edgeRight
		}

		switch {
		case y < wmBorder || y < wmCorner && (x < l || x >= width-r):
			edges |= edgeTop
		case y >= height-b || y >= height-wmCorner && (x < l || x >= width-r):
			edges |= edgeBottom
		}
	}

	if edges != 0 {
		return partEdge, edges
	}

	return partTitle, edgeMove
}

func (m *wm) begin(f *frame, part, edges, x, y int, active bool) {
	if active {
		reply, err := m.c.GrabPointer(&proto.GrabPointerRequest{
			GrabWindow: f.win.id, EventMask: wmDragEvents | proto.EventMaskPointerMotion, PointerMode: proto.GrabModeAsync, KeyboardMode: proto.GrabModeAsync,
		})
		if err != nil || reply.Status != proto.GrabStatusSuccess {
			return
		}
	}

	m.drag = drag{f: f, part: part, edges: edges, x: x, y: y, start: f.geometry(), active: active}
}

func (m *wm) end() {
	if m.drag.active {
		m.c.UngrabPointer(&proto.UngrabPointerRequest{})
	}

	if f := m.drag.f; f != nil && f.held != nil && !f.win.dead {
		f.waiting = false
		m.resize(f, *f.held)
	}

	m.drag = drag{}
}

func (m *wm) press(ev *proto.ButtonPressEvent) {
	for _, o := range m.icons {
		if o.icon.id == ev.Event {
			m.deiconify(o)
			return
		}
	}

	f := m.frames[ev.Event]
	if f == nil {
		m.c.AllowEvents(&proto.AllowEventsRequest{Mode: proto.AllowReplayPointer})
		return
	}

	if m.drag.f != nil {
		m.c.AllowEvents(&proto.AllowEventsRequest{Mode: proto.AllowAsyncPointer})
		return
	}

	part, edges := f.part(int(ev.EventX), int(ev.EventY))

	if !f.passive && (ev.Detail <= 3 || part != partClient) {
		m.activate(f)
	}

	if part == partClient {
		m.c.AllowEvents(&proto.AllowEventsRequest{Mode: proto.AllowReplayPointer})
		return
	}

	m.c.AllowEvents(&proto.AllowEventsRequest{Mode: proto.AllowAsyncPointer})

	if ev.Detail != 1 {
		return
	}

	if part == partTitle {
		if m.click.f == f && ev.Time-m.click.time < wmDoubleClick {
			m.click.f = nil
			m.fill(f, false, !f.maximized)

			return
		}

		m.click.f, m.click.time = f, ev.Time
	}

	if f.fullscreen || f.maximized && part != partClose && part != partMaximize {
		return
	}

	m.begin(f, part, edges, int(ev.RootX), int(ev.RootY), false)
}

func (m *wm) point(f *frame, edges int) {
	id := m.cursors[edges]
	if f == nil || f.cursor == id {
		return
	}

	f.cursor = id
	m.c.ChangeWindowAttributes(&proto.ChangeWindowAttributesRequest{Window: f.win.id, ValueMask: proto.CWCursor, Cursor: id})
}

func (m *wm) motion(x, y int) {
	d := m.drag
	if d.f == nil || d.edges == 0 {
		return
	}

	f := d.f
	l, t, r, _ := f.extents()
	g := d.start
	dx, dy := x-d.x, y-d.y

	if d.edges&edgeMove != 0 {
		g.x0, g.y0 = g.x0+dx, g.y0+dy
	} else {
		width, height := g.x1, g.y1

		switch {
		case d.edges&edgeLeft != 0:
			width -= dx
		case d.edges&edgeRight != 0:
			width += dx
		}

		switch {
		case d.edges&edgeTop != 0:
			height -= dy
		case d.edges&edgeBottom != 0:
			height += dy
		}

		width, height = f.hints.constrain(width, height)

		if d.edges&edgeLeft != 0 {
			g.x0 += g.x1 - width
		}

		if d.edges&edgeTop != 0 {
			g.y0 += g.y1 - height
		}

		g.x1, g.y1 = width, height
	}

	screenW, screenH := int(m.s.root.width), int(m.s.root.height)
	g.x0 = min(max(g.x0, wmCorner-g.x1-l-r), screenW-wmCorner)
	g.y0 = min(max(g.y0, 0), screenH-max(t, wmCorner))

	switch {
	case g == f.geometry():
		f.held = nil
	case d.edges&edgeMove != 0:
		m.apply(f, g)
	default:
		m.resize(f, g)
	}
}

func (m *wm) release(ev *proto.ButtonReleaseEvent) {
	d := m.drag
	if d.f == nil || ev.Detail != 1 && !d.active {
		return
	}

	m.end()

	if d.f.win.dead {
		return
	}

	x, y := int(ev.RootX)-int(d.f.win.x), int(ev.RootY)-int(d.f.win.y)
	if part, _ := d.f.part(x, y); part == d.part {
		switch part {
		case partClose:
			m.close(d.f)
		case partMaximize:
			m.fill(d.f, false, !d.f.maximized)
		case partMinimize:
			m.iconify(d.f)
		}
	}
}

func (m *wm) configure(ev *proto.ConfigureRequestEvent) {
	f := m.clients[ev.Window]

	if f == nil {
		q := &proto.ConfigureWindowRequest{
			Window: ev.Window, ValueMask: ev.ValueMask, X: int32(ev.X), Y: int32(ev.Y), Width: uint32(ev.Width), Height: uint32(ev.Height),
			BorderWidth: uint32(ev.BorderWidth), Sibling: ev.Sibling, StackMode: uint32(ev.StackMode),
		}

		if o := m.clients[ev.Sibling]; o != nil {
			q.Sibling = o.win.id
		}

		m.c.ConfigureWindow(q)

		return
	}

	if ev.ValueMask&proto.ConfigWindowBorderWidth != 0 {
		f.border = ev.BorderWidth
	}

	g := f.geometry()

	if ev.ValueMask&proto.ConfigWindowWidth != 0 {
		g.x1 = int(ev.Width)
	}

	if ev.ValueMask&proto.ConfigWindowHeight != 0 {
		g.y1 = int(ev.Height)
	}

	if ev.ValueMask&(proto.ConfigWindowX|proto.ConfigWindowY) != 0 {
		x, y := m.gravitate(f, int(ev.X), int(ev.Y))

		if ev.ValueMask&proto.ConfigWindowX == 0 {
			x = g.x0
		}

		if ev.ValueMask&proto.ConfigWindowY == 0 {
			y = g.y0
		}

		g.x0, g.y0 = x, y
	}

	if f.fullscreen || f.maximized {
		g = f.geometry()
	}

	m.apply(f, g)

	if ev.ValueMask&proto.ConfigWindowStackMode != 0 {
		q := &proto.ConfigureWindowRequest{Window: f.win.id, ValueMask: proto.ConfigWindowStackMode, StackMode: uint32(ev.StackMode)}

		if o := m.clients[ev.Sibling]; o != nil && ev.ValueMask&proto.ConfigWindowSibling != 0 {
			q.ValueMask |= proto.ConfigWindowSibling
			q.Sibling = o.win.id
		}

		m.c.ConfigureWindow(q)
	}
}

func (m *wm) clientMessage(ev *proto.ClientMessageEvent) {
	f := m.clients[ev.Window]

	if f == nil && ev.Format == 32 && ev.Type == m.atom("_NET_REQUEST_FRAME_EXTENTS") {
		m.set(ev.Window, "_NET_FRAME_EXTENTS", proto.AtomCARDINAL, wmBorder, wmBorder, wmTitle, wmBorder)
	}

	if f == nil || ev.Format != 32 {
		return
	}

	var v [5]uint32
	for i := range v {
		v[i] = binary.LittleEndian.Uint32(ev.Data[i*4:])
	}

	switch ev.Type {
	case m.atom("_NET_WM_STATE"):
		fullscreen, maximized := f.fullscreen, f.maximized
		change := func(on bool) bool {
			switch v[0] {
			case 0:
				return false
			case 1:
				return true
			}

			return !on
		}

		for _, a := range v[1:3] {
			switch proto.Atom(a) {
			case m.atom("_NET_WM_STATE_FULLSCREEN"):
				fullscreen = change(f.fullscreen)
			case m.atom("_NET_WM_STATE_MAXIMIZED_VERT"), m.atom("_NET_WM_STATE_MAXIMIZED_HORZ"):
				maximized = change(f.maximized)
			}
		}

		if fullscreen != f.fullscreen || maximized != f.maximized {
			m.fill(f, fullscreen, maximized)
		}
	case m.atom("WM_CHANGE_STATE"):
		if v[0] == 3 {
			m.iconify(f)
		}
	case m.atom("_NET_ACTIVE_WINDOW"):
		m.activate(f)
	case m.atom("_NET_CLOSE_WINDOW"):
		m.close(f)
	case m.atom("_NET_WM_MOVERESIZE"):
		switch {
		case v[2] == 11:
			m.end()
		case v[2] < uint32(len(moveResizeEdges)) && m.drag.f == nil && !f.fullscreen && !f.maximized:
			part := partEdge
			if moveResizeEdges[v[2]] == edgeMove {
				part = partTitle
			}

			m.begin(f, part, moveResizeEdges[v[2]], int(int32(v[0])), int(int32(v[1])), true)
		}
	case m.atom("_NET_MOVERESIZE_WINDOW"):
		g := f.geometry()

		for i, at := range []*int{&g.x0, &g.y0, &g.x1, &g.y1} {
			if v[0]&(1<<(8+i)) != 0 {
				*at = int(int32(v[1+i]))
			}
		}

		if !f.fullscreen && !f.maximized {
			g.x1, g.y1 = f.hints.constrain(g.x1, g.y1)
			m.apply(f, g)
		}
	}
}

func (m *wm) handle(ev proto.Event) {
	switch ev := ev.(type) {
	case *proto.MapRequestEvent:
		w, err := m.s.window(ev.Window)

		switch {
		case err != nil:
		case m.clients[w.id] != nil && m.clients[w.id].iconic:
			m.deiconify(m.clients[w.id])
		case m.clients[w.id] != nil || w.parent != m.s.root || w.class != proto.WindowClassInputOutput:
			m.c.MapWindow(&proto.MapWindowRequest{Window: w.id})
		default:
			m.manage(w)
		}
	case *proto.ConfigureRequestEvent:
		m.configure(ev)
	case *proto.UnmapNotifyEvent:
		switch f := m.clients[ev.Window]; {
		case f == nil:
		case f.iconic && ev.Event == rootID, !f.iconic && ev.Event == f.win.id && !f.client.mapped:
			m.unmanage(f, true)
		}
	case *proto.ReparentNotifyEvent:
		if f := m.clients[ev.Window]; f != nil && ev.Event == f.win.id && f.client.parent != f.win {
			m.unmanage(f, true)
		}
	case *proto.DestroyNotifyEvent:
		if f := m.clients[ev.Window]; f != nil {
			m.unmanage(f, false)
		}
	case *proto.PropertyNotifyEvent:
		if f := m.clients[ev.Window]; f != nil {
			m.read(f, ev.Atom)

			if ev.Atom == m.atom("_MOTIF_WM_HINTS") || ev.Atom == m.atom("_NET_WM_WINDOW_TYPE") {
				m.apply(f, f.geometry())
				m.state(f)
			}
		}
	case *proto.ShapeNotifyEvent:
		if f := m.clients[ev.AffectedWindow]; f != nil && ev.ShapeKind == proto.ShapeSKBounding {
			m.shape(f)
		}
	case *proto.SyncAlarmNotifyEvent:
		m.drawn(ev)
	case *proto.SelectionClearEvent:
		if ev.Selection == m.atom("WM_S0") {
			m.stop()
		}
	case *proto.ExposeEvent:
		if f := m.frames[ev.Window]; f != nil {
			f.stale = true
		}

		for _, f := range m.icons {
			if f.icon.id == ev.Window {
				f.iconStale = true
			}
		}
	case *proto.ButtonPressEvent:
		m.press(ev)
	case *proto.ButtonReleaseEvent:
		m.release(ev)
	case *proto.MotionNotifyEvent:
		if m.drag.f == nil {
			if f := m.frames[ev.Event]; f != nil {
				_, edges := f.part(int(ev.EventX), int(ev.EventY))
				m.point(f, edges)
			}
		}

		m.motion(int(ev.RootX), int(ev.RootY))
	case *proto.LeaveNotifyEvent:
		if m.drag.f == nil {
			m.point(m.frames[ev.Event], 0)
		}
	case *proto.ClientMessageEvent:
		m.clientMessage(ev)
	}
}

func (m *wm) paint() {
	s := m.s

	for _, f := range m.icons {
		if !f.iconStale {
			continue
		}

		f.iconStale = false

		if f.icon.vis.empty() {
			continue
		}

		p := &painter{dst: s.canvas(f.icon), clip: f.icon.vis, ox: f.icon.ox, oy: f.icon.oy, function: proto.GXCopy, planes: depthMask(s.fb.depth), depth: s.fb.depth, fg: wmInactive, s: s}
		p.base = p.clip
		p.fill(rect{0, 0, wmIconWidth, wmTitle})
		p.fg = wmText
		p.clip = p.clip.intersect(rectRegion(rect{f.icon.ox + 4, f.icon.oy, f.icon.ox + wmIconWidth - 4, f.icon.oy + wmTitle}))

		font := s.defaultFont()
		p.text(font, 4, (wmTitle+int(font.face.ascent)-int(font.face.descent))/2, f.title)
	}

	for _, f := range m.frames {
		if !f.stale {
			continue
		}

		f.stale = false

		if f.win.vis.empty() {
			continue
		}

		color := uint32(wmInactive)
		if m.focus == f {
			color = wmActive
		}

		width, height := int(f.win.width), int(f.win.height)
		p := &painter{dst: s.canvas(f.win), clip: f.win.vis, ox: f.win.ox, oy: f.win.oy, function: proto.GXCopy, planes: depthMask(s.fb.depth), depth: s.fb.depth, fg: color, s: s}
		p.base = p.clip
		p.fill(rect{0, 0, width, height})

		l, t, _, _ := f.extents()
		if t == 0 {
			continue
		}

		closing, maximizing, minimizing := f.buttons()
		p.fg = wmText
		p.fill(rect{minimizing.x0 + 4, minimizing.y1 - 6, minimizing.x1 - 4, minimizing.y1 - 4})

		for i := range 2 {
			p.thin(closing.x0+4+i, closing.y0+4, closing.x1-5+i, closing.y1-5, true, nil)
			p.thin(closing.x1-5+i, closing.y0+4, closing.x0+4+i, closing.y1-5, true, nil)
		}

		box := rect{maximizing.x0 + 4, maximizing.y0 + 4, maximizing.x1 - 4, maximizing.y1 - 4}
		p.fill(rect{box.x0, box.y0, box.x1, box.y0 + 2})
		p.fill(rect{box.x0, box.y1 - 1, box.x1, box.y1})
		p.fill(rect{box.x0, box.y0, box.x0 + 1, box.y1})
		p.fill(rect{box.x1 - 1, box.y0, box.x1, box.y1})

		p.clip = p.clip.intersect(rectRegion(rect{f.win.ox + l, f.win.oy, f.win.ox + minimizing.x0 - 4, f.win.oy + t}))
		p.bounded = false

		font := s.defaultFont()
		p.text(font, l+4, (t+int(font.face.ascent)-int(font.face.descent))/2, f.title)
	}
}
