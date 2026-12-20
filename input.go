package iks

import (
	"slices"

	"github.com/gen2brain/iks/internal/proto"
)

const (
	pointerMasks = proto.EventMaskButtonPress | proto.EventMaskButtonRelease | proto.EventMaskEnterWindow | proto.EventMaskLeaveWindow |
		proto.EventMaskPointerMotion | proto.EventMaskPointerMotionHint | proto.EventMaskButton1Motion | proto.EventMaskButton2Motion |
		proto.EventMaskButton3Motion | proto.EventMaskButton4Motion | proto.EventMaskButton5Motion | proto.EventMaskButtonMotion |
		proto.EventMaskKeymapState
	motionMasks = proto.EventMaskPointerMotion | proto.EventMaskButton1Motion | proto.EventMaskButton2Motion | proto.EventMaskButton3Motion |
		proto.EventMaskButton4Motion | proto.EventMaskButton5Motion | proto.EventMaskButtonMotion
	buttonBits = proto.KeyButMaskButton1 | proto.KeyButMaskButton2 | proto.KeyButMaskButton3 | proto.KeyButMaskButton4 | proto.KeyButMaskButton5
)

const (
	inputMotion = iota
	inputButton
	inputKey
)

type input struct {
	kind   int
	x, y   int
	detail uint8
	down   bool
	time   proto.Timestamp
	state  uint16
	held   int
	dx, dy int
	repeat bool
	auto   bool
}

func (in input) spares(c *client, extended bool) bool {
	return in.auto && (extended || c.xkbFlags&proto.XkbPerClientFlagDetectableAutoRepeat != 0)
}

type grab struct {
	c            *client
	window       *window
	ownerEvents  bool
	mask         uint32
	pointerMode  uint8
	keyboardMode uint8
	confine      *window
	cursor       *cursor
	time         uint64
	passive      bool
	key          proto.Keycode
	frozen       bool
	next         uint8
	trigger      *input
	xi           bool
	xiMask       uint32
}

const (
	nextNone = iota
	nextFreeze
	nextFreezeBoth
)

type grabException struct {
	detail    uint8
	modifiers uint16
}

type passiveGrab struct {
	grab
	isKey     bool
	detail    uint8
	modifiers uint16
	except    []grabException
}

type inputState struct {
	buttons      uint16
	pressed      [32]bool
	window       *window
	hint         *window
	held         int
	pointerGrab  *grab
	keyGrab      *grab
	pointerOther *grab
	keyOther     *grab
	pointerTime  uint64
	keyTime      uint64
	queue        []input
}

func (s *Server) modifiers() uint16 {
	return s.baseModifiers() | uint16(s.keys.locked|s.keys.latched)
}

func (s *Server) baseModifiers() uint16 {
	var state uint16

	for i, keys := range s.keys.modifiers {
		for _, code := range keys {
			if s.keys.down[code/8]&(1<<(code%8)) != 0 {
				state |= 1 << i
			}
		}
	}

	return state
}

func (s *Server) state() uint16 {
	return s.modifiers() | s.in.buttons | uint16(s.keys.effectiveGroup())<<13
}

func childToward(w, target *window) proto.Window {
	for ; target != nil && target.parent != nil; target = target.parent {
		if target.parent == w {
			return target.id
		}
	}

	return proto.WindowNone
}

func common(a, b *window) *window {
	for ; a != nil; a = a.parent {
		if a == b || b.inferior(a) {
			return a
		}
	}

	return nil
}

func between(low, high *window) []*window {
	var out []*window

	for w := low.parent; w != nil && w != high; w = w.parent {
		out = append(out, w)
	}

	return out
}

func (s *Server) focused(w *window) bool {
	switch s.focus.window {
	case proto.InputFocusNone:
		return false
	case proto.InputFocusPointerRoot:
		return true
	}

	f, _ := s.res[uint32(s.focus.window)].(*window)

	return f != nil && (w == f || w.inferior(f))
}

func (s *Server) deviceEvent(kind int, in input, w *window) proto.Event {
	ox, oy := w.origin()
	child := childToward(w, s.in.window)

	switch {
	case kind == inputMotion:
		return &proto.MotionNotifyEvent{Detail: in.detail, Time: in.time, Root: rootID, Event: w.id, Child: child, RootX: int16(in.x), RootY: int16(in.y),
			EventX: int16(in.x - ox), EventY: int16(in.y - oy), State: in.state, SameScreen: true}
	case kind == inputButton && in.down:
		return &proto.ButtonPressEvent{Detail: proto.Button(in.detail), Time: in.time, Root: rootID, Event: w.id, Child: child, RootX: int16(in.x), RootY: int16(in.y),
			EventX: int16(in.x - ox), EventY: int16(in.y - oy), State: in.state, SameScreen: true}
	case kind == inputButton:
		return &proto.ButtonReleaseEvent{Detail: proto.Button(in.detail), Time: in.time, Root: rootID, Event: w.id, Child: child, RootX: int16(in.x), RootY: int16(in.y),
			EventX: int16(in.x - ox), EventY: int16(in.y - oy), State: in.state, SameScreen: true}
	case in.down:
		return &proto.KeyPressEvent{Detail: proto.Keycode(in.detail), Time: in.time, Root: rootID, Event: w.id, Child: child, RootX: int16(in.x), RootY: int16(in.y),
			EventX: int16(in.x - ox), EventY: int16(in.y - oy), State: in.state, SameScreen: true}
	}

	return &proto.KeyReleaseEvent{Detail: proto.Keycode(in.detail), Time: in.time, Root: rootID, Event: w.id, Child: child, RootX: int16(in.x), RootY: int16(in.y),
		EventX: int16(in.x - ox), EventY: int16(in.y - oy), State: in.state, SameScreen: true}
}

func (in input) filter() uint32 {
	switch {
	case in.kind == inputMotion:
		mask := uint32(proto.EventMaskPointerMotion)

		if in.state&buttonBits != 0 {
			mask |= proto.EventMaskButtonMotion
		}

		for i := range 5 {
			if in.state&(proto.KeyButMaskButton1<<i) != 0 {
				mask |= proto.EventMaskButton1Motion << i
			}
		}

		return mask
	case in.kind == inputButton && in.down:
		return proto.EventMaskButtonPress
	case in.kind == inputButton:
		return proto.EventMaskButtonRelease
	case in.down:
		return proto.EventMaskKeyPress
	}

	return proto.EventMaskKeyRelease
}

func (s *Server) report(c *client, mask uint32, in input, w *window) bool {
	if in.spares(c, false) {
		return false
	}

	hinted := in.kind == inputMotion && mask&proto.EventMaskPointerMotionHint != 0

	if hinted {
		if s.in.hint == w {
			return false
		}

		in.detail = proto.MotionHint
	}

	c.send(s.deviceEvent(in.kind, in, w))

	return hinted
}

func (s *Server) propagate(in input, from, stop *window, only *client) (*window, *client, bool) {
	filter := in.filter()
	device, kind := in.xi()

	for w := from; w != nil; w = w.parent {
		var to *client

		if extended := w.xiClients(device, 1<<kind); len(extended) > 0 {
			for _, c := range extended {
				if only == nil || c == only {
					if !in.auto {
						c.send(s.xiEvent(in, w))
					}

					to = c
				}
			}

			if to != nil {
				return w, to, true
			}

			break
		}

		selected, hinted := false, false

		for _, sel := range w.selects {
			if sel.mask&filter == 0 {
				continue
			}

			selected = true

			if only == nil || sel.c == only {
				hinted = s.report(sel.c, sel.mask, in, w) || hinted
				to = sel.c
			}
		}

		if hinted {
			s.in.hint = w
		}

		if to != nil {
			return w, to, false
		}

		if selected || w == stop || w.attr.doNotPropagate&filter != 0 {
			break
		}
	}

	return nil, nil, false
}

func (s *Server) focusWindow() *window {
	if s.focus.window == proto.InputFocusPointerRoot {
		return s.root
	}

	f, _ := s.res[uint32(s.focus.window)].(*window)

	return f
}

func (s *Server) deliverKey(in input, only *client) bool {
	f := s.focusWindow()
	if f == nil {
		return false
	}

	if p := s.in.window; p == f || p.inferior(f) {
		w, _, _ := s.propagate(in, p, f, only)
		return w != nil
	}

	filter := in.filter()
	sent := false

	if extended := f.xiClients(xiKeyboard, 1<<kind(in)); len(extended) > 0 {
		for _, c := range extended {
			if only == nil || c == only {
				c.send(s.xiEvent(in, f))
				sent = true
			}
		}

		return sent
	}

	for _, sel := range f.selects {
		if sel.mask&filter != 0 && (only == nil || sel.c == only) {
			if !in.spares(sel.c, false) {
				sel.c.send(s.deviceEvent(in.kind, in, f))
			}

			sent = true
		}
	}

	return sent
}

func (s *Server) deliver(in input) (*window, *client, bool) {
	g := s.in.pointerGrab
	if in.kind == inputKey {
		g = s.in.keyGrab
	}

	if g == nil {
		if in.kind == inputKey {
			s.deliverKey(in, nil)
			return nil, nil, false
		}

		return s.propagate(in, s.in.window, nil, nil)
	}

	if g.ownerEvents {
		if in.kind == inputKey {
			if s.deliverKey(in, g.c) {
				return nil, nil, false
			}
		} else if w, to, extended := s.propagate(in, s.in.window, nil, g.c); w != nil {
			return w, to, extended
		}
	}

	switch {
	case g.xi:
		if g.xiMask&(1<<kind(in)) != 0 {
			g.c.send(s.xiEvent(in, g.window))
		}
	case in.kind == inputKey || g.mask&in.filter() != 0:
		if s.report(g.c, g.mask, in, g.window) {
			s.in.hint = g.window
		}
	}

	return nil, nil, false
}

func (s *Server) crossingEvent(enter bool, w *window, detail, mode uint8, child proto.Window) {
	filter := uint32(proto.EventMaskLeaveWindow)
	if enter {
		filter = proto.EventMaskEnterWindow
	}

	if !enter && s.in.hint == w {
		s.in.hint = nil
	}

	if w.dead {
		return
	}

	s.xiCrossing(enter, w, detail, mode, child)

	ox, oy := w.origin()
	x, y := int(s.pointer.x), int(s.pointer.y)

	ev := proto.EnterNotifyEvent{Detail: detail, Time: s.now(), Root: rootID, Event: w.id, RootX: s.pointer.x, RootY: s.pointer.y,
		EventX: int16(x - ox), EventY: int16(y - oy), State: s.state(), Mode: mode, SameScreenFocus: 2, Child: child}

	if s.focused(w) {
		ev.SameScreenFocus |= 1
	}

	send := func(c *client, mask uint32) {
		if mask&filter == 0 {
			return
		}

		if enter {
			c.send(&ev)
		} else {
			leave := proto.LeaveNotifyEvent(ev)
			c.send(&leave)
		}

		if enter && mask&proto.EventMaskKeymapState != 0 {
			s.keymapNotify(c)
		}
	}

	if g := s.in.pointerGrab; g != nil && mode != proto.NotifyModeUngrab {
		var mask uint32

		if w == g.window {
			mask = g.mask
		}

		if g.ownerEvents {
			mask |= w.mask(g.c)
		}

		send(g.c, mask)

		return
	}

	for _, sel := range w.selects {
		send(sel.c, sel.mask)
	}
}

func (s *Server) keymapNotify(c *client) {
	var ev proto.KeymapNotifyEvent

	copy(ev.Keys[:], s.keys.down[1:])
	c.send(&ev)
}

func (s *Server) crossing(from, to *window, mode uint8) {
	if from == to {
		return
	}

	leave := func(top *window, detail uint8) {
		for _, w := range between(from, top) {
			s.crossingEvent(false, w, detail, mode, childToward(w, from))
		}
	}

	enter := func(top *window, detail uint8) {
		for _, w := range slices.Backward(between(to, top)) {
			s.crossingEvent(true, w, detail, mode, childToward(w, to))
		}
	}

	switch {
	case to.inferior(from):
		s.crossingEvent(false, from, proto.NotifyDetailInferior, mode, proto.WindowNone)
		enter(from, proto.NotifyDetailVirtual)
		s.crossingEvent(true, to, proto.NotifyDetailAncestor, mode, proto.WindowNone)
	case from.inferior(to):
		s.crossingEvent(false, from, proto.NotifyDetailAncestor, mode, proto.WindowNone)
		leave(to, proto.NotifyDetailVirtual)
		s.crossingEvent(true, to, proto.NotifyDetailInferior, mode, proto.WindowNone)
	default:
		top := common(from, to)

		s.crossingEvent(false, from, proto.NotifyDetailNonlinear, mode, proto.WindowNone)
		leave(top, proto.NotifyDetailNonlinearVirtual)
		enter(top, proto.NotifyDetailNonlinearVirtual)
		s.crossingEvent(true, to, proto.NotifyDetailNonlinear, mode, proto.WindowNone)
	}
}

func (s *Server) track() {
	now := s.pointerWindow()
	if now == s.in.window {
		return
	}

	from := s.in.window
	s.in.window = now
	s.crossing(from, now, proto.NotifyModeNormal)
}

func (s *Server) focusEvent(in bool, w *window, detail, mode uint8) {
	if w.dead {
		return
	}

	s.xiFocus(in, w, detail, mode)

	for _, sel := range w.selects {
		if sel.mask&proto.EventMaskFocusChange == 0 {
			continue
		}

		if in {
			sel.c.send(&proto.FocusInEvent{Detail: detail, Event: w.id, Mode: mode})

			if sel.mask&proto.EventMaskKeymapState != 0 {
				s.keymapNotify(sel.c)
			}
		} else {
			sel.c.send(&proto.FocusOutEvent{Detail: detail, Event: w.id, Mode: mode})
		}
	}
}

func (s *Server) focusPointer(in bool, top *window, inclusive bool, mode uint8) {
	p := s.in.window
	if p != top && !p.inferior(top) {
		return
	}

	var chain []*window
	for w := p; w != top; w = w.parent {
		chain = append(chain, w)
	}

	if inclusive {
		chain = append(chain, top)
	}

	if in {
		slices.Reverse(chain)
	}

	for _, w := range chain {
		s.focusEvent(in, w, proto.NotifyDetailPointer, mode)
	}
}

func (s *Server) focusChange(oldID proto.Window, a *window, newID proto.Window, b *window, mode uint8) {
	if oldID == newID && a == b {
		return
	}

	special := func(id proto.Window) uint8 {
		if id == proto.InputFocusPointerRoot {
			return proto.NotifyDetailPointerRoot
		}

		return proto.NotifyDetailNone
	}

	p := s.in.window

	switch {
	case a != nil && b != nil && a.inferior(b):
		s.focusEvent(false, a, proto.NotifyDetailAncestor, mode)

		for _, w := range between(a, b) {
			s.focusEvent(false, w, proto.NotifyDetailVirtual, mode)
		}

		s.focusEvent(true, b, proto.NotifyDetailInferior, mode)

		if p.inferior(b) && p != a && !p.inferior(a) && !a.inferior(p) {
			s.focusPointer(true, b, false, mode)
		}
	case a != nil && b != nil && b.inferior(a):
		if p.inferior(a) && p != b && !p.inferior(b) && !b.inferior(p) {
			s.focusPointer(false, a, false, mode)
		}

		s.focusEvent(false, a, proto.NotifyDetailInferior, mode)

		for _, w := range slices.Backward(between(b, a)) {
			s.focusEvent(true, w, proto.NotifyDetailVirtual, mode)
		}

		s.focusEvent(true, b, proto.NotifyDetailAncestor, mode)
	case a != nil && b != nil:
		top := common(a, b)

		if p.inferior(a) {
			s.focusPointer(false, a, false, mode)
		}

		s.focusEvent(false, a, proto.NotifyDetailNonlinear, mode)

		for _, w := range between(a, top) {
			s.focusEvent(false, w, proto.NotifyDetailNonlinearVirtual, mode)
		}

		for _, w := range slices.Backward(between(b, top)) {
			s.focusEvent(true, w, proto.NotifyDetailNonlinearVirtual, mode)
		}

		s.focusEvent(true, b, proto.NotifyDetailNonlinear, mode)

		if p.inferior(b) {
			s.focusPointer(true, b, false, mode)
		}
	case a != nil:
		if p.inferior(a) {
			s.focusPointer(false, a, false, mode)
		}

		s.focusEvent(false, a, proto.NotifyDetailNonlinear, mode)

		for _, w := range between(a, nil) {
			s.focusEvent(false, w, proto.NotifyDetailNonlinearVirtual, mode)
		}

		s.focusEvent(true, s.root, special(newID), mode)

		if newID == proto.InputFocusPointerRoot {
			s.focusPointer(true, s.root, true, mode)
		}
	case b != nil:
		if oldID == proto.InputFocusPointerRoot {
			s.focusPointer(false, s.root, true, mode)
		}

		s.focusEvent(false, s.root, special(oldID), mode)

		for _, w := range slices.Backward(between(b, nil)) {
			s.focusEvent(true, w, proto.NotifyDetailNonlinearVirtual, mode)
		}

		s.focusEvent(true, b, proto.NotifyDetailNonlinear, mode)

		if p.inferior(b) {
			s.focusPointer(true, b, false, mode)
		}
	default:
		if oldID == proto.InputFocusPointerRoot {
			s.focusPointer(false, s.root, true, mode)
		}

		s.focusEvent(false, s.root, special(oldID), mode)
		s.focusEvent(true, s.root, special(newID), mode)

		if newID == proto.InputFocusPointerRoot {
			s.focusPointer(true, s.root, true, mode)
		}
	}
}

func (s *Server) focusTarget() (proto.Window, *window) {
	w, _ := s.res[uint32(s.focus.window)].(*window)
	if w == nil && s.focus.window > proto.InputFocusPointerRoot {
		return proto.InputFocusNone, nil
	}

	return s.focus.window, w
}

func (s *Server) setFocus(id proto.Window, revertTo uint8, when uint64) {
	oldID, a := s.focusTarget()
	s.focus = focus{window: id, revertTo: revertTo, time: when}
	newID, b := s.focusTarget()

	mode := uint8(proto.NotifyModeNormal)
	if s.in.keyGrab != nil {
		mode = proto.NotifyModeWhileGrabbed
	}

	s.focusChange(oldID, a, newID, b, mode)
}

func (s *Server) grabPointer(g *grab) {
	from := s.in.window
	if old := s.in.pointerGrab; old != nil {
		from = old.window
		s.thaw(old)
	}

	s.in.pointerGrab = nil
	s.crossing(from, g.window, proto.NotifyModeGrab)
	s.in.pointerGrab, s.in.pointerTime = g, g.time

	g.frozen = g.pointerMode == proto.GrabModeSync
	if g.keyboardMode == proto.GrabModeSync {
		s.in.keyOther = g
	}
}

func (s *Server) ungrabPointer() {
	g := s.in.pointerGrab
	if g == nil {
		return
	}

	s.in.pointerGrab = nil
	s.thaw(g)
	s.crossing(g.window, s.in.window, proto.NotifyModeUngrab)
}

func (s *Server) grabKeyboard(g *grab) {
	fromID, from := s.focusTarget()
	if old := s.in.keyGrab; old != nil {
		fromID, from = old.window.id, old.window
		s.thaw(old)
	}

	s.in.keyGrab, s.in.keyTime = g, g.time
	s.focusChange(fromID, from, g.window.id, g.window, proto.NotifyModeGrab)

	g.frozen = g.keyboardMode == proto.GrabModeSync
	if g.pointerMode == proto.GrabModeSync {
		s.in.pointerOther = g
	}
}

func (s *Server) ungrabKeyboard() {
	g := s.in.keyGrab
	if g == nil {
		return
	}

	s.in.keyGrab = nil
	s.thaw(g)

	toID, to := s.focusTarget()
	s.focusChange(g.window.id, g.window, toID, to, proto.NotifyModeUngrab)
}

func (s *Server) pointerHeld() bool {
	return s.in.pointerOther != nil || s.in.pointerGrab != nil && s.in.pointerGrab.frozen
}

func (s *Server) keyHeld() bool {
	return s.in.keyOther != nil || s.in.keyGrab != nil && s.in.keyGrab.frozen
}

func (s *Server) thaw(g *grab) {
	g.frozen, g.next = false, nextNone

	if s.in.pointerOther == g {
		s.in.pointerOther = nil
	}

	if s.in.keyOther == g {
		s.in.keyOther = nil
	}
}

func (pg *passiveGrab) matches(in input) bool {
	if pg.isKey != (in.kind == inputKey) {
		return false
	}

	hit := func(detail uint8, modifiers uint16) bool {
		return (detail == proto.GrabAny || detail == in.detail) && (modifiers == proto.ModMaskAny || modifiers == in.state&0xff)
	}

	if !hit(pg.detail, pg.modifiers) {
		return false
	}

	return !slices.ContainsFunc(pg.except, func(e grabException) bool { return hit(e.detail, e.modifiers) })
}

func (s *Server) passive(in input, below *window) *grab {
	var chain []*window

	if in.kind == inputKey {
		f := s.focusWindow()
		if f == nil {
			return nil
		}

		end := f
		if p := s.in.window; p.inferior(f) {
			end = p
		}

		for w := end; w != nil; w = w.parent {
			chain = append(chain, w)
		}
	} else {
		for w := s.in.window; w != nil; w = w.parent {
			chain = append(chain, w)
		}
	}

	slices.Reverse(chain)

	if below != nil {
		chain = chain[slices.Index(chain, below)+1:]
	}

	for _, w := range chain {
		for _, pg := range slices.Backward(w.grabs) {
			if pg.confine != nil && !pg.confine.viewable() {
				continue
			}

			if pg.matches(in) && !pg.c.gone {
				g := pg.grab
				g.passive, g.time = true, s.stamp(in.time)
				g.key = proto.Keycode(in.detail)
				g.trigger = &in

				return &g
			}
		}
	}

	return nil
}

func (s *Server) refreeze(g *grab, in input) {
	if g.next == nextNone {
		return
	}

	if g.next == nextFreezeBoth {
		if g == s.in.pointerGrab {
			s.in.keyOther = g
		} else {
			s.in.pointerOther = g
		}
	}

	g.next, g.frozen, g.trigger = nextNone, true, &in
}

func (s *Server) dispatch(in input, below *window) {
	if below == nil && !in.auto {
		s.xiRaw(in)
	}

	switch in.kind {
	case inputMotion:
		s.track()
		s.deliver(in)
	case inputButton:
		s.in.hint = nil

		activated := false

		if in.down && s.in.pointerGrab == nil && in.held == 1 {
			if g := s.passive(in, below); g != nil {
				s.grabPointer(g)
				s.grabEvent(g, in)

				activated = true
			}
		}

		if !activated {
			held := s.in.pointerGrab
			w, to, extended := s.deliver(in)

			if in.down && held == nil && w != nil {
				if extended {
					s.grabPointer(&grab{c: to, window: w, xi: true, xiMask: w.xiMask(to, xiPointer), pointerMode: proto.GrabModeAsync,
						keyboardMode: proto.GrabModeAsync, time: s.stamp(in.time), passive: true})
				} else if c := w.selector(proto.EventMaskButtonPress); c != nil {
					mask := w.mask(c)
					s.grabPointer(&grab{c: c, window: w, ownerEvents: mask&proto.EventMaskOwnerGrabButton != 0, mask: mask & pointerMasks,
						pointerMode: proto.GrabModeAsync, keyboardMode: proto.GrabModeAsync, time: s.stamp(in.time), passive: true})
				}
			}
		}

		if g := s.in.pointerGrab; g != nil {
			if !activated {
				s.refreeze(g, in)
			}

			if !in.down && g.passive && in.held == 0 {
				s.ungrabPointer()
			}
		}
	case inputKey:
		s.in.hint = nil

		if in.auto {
			s.deliver(in)
			return
		}

		activated := false

		if in.down && s.in.keyGrab == nil {
			if g := s.passive(in, below); g != nil {
				s.grabKeyboard(g)
				s.grabEvent(g, in)

				activated = true
			}
		}

		if !activated {
			s.deliver(in)
		}

		if g := s.in.keyGrab; g != nil {
			if !activated {
				s.refreeze(g, in)
			}

			if !in.down && g.passive && g.key == proto.Keycode(in.detail) {
				s.ungrabKeyboard()
			}
		}
	}
}

func (s *Server) advance(in *input) bool {
	in.state = s.state()
	old := s.xkbState()

	switch in.kind {
	case inputMotion:
		in.x, in.y = max(0, min(in.x, s.fb.width-1)), max(0, min(in.y, s.fb.height-1))
		if in.x == int(s.pointer.x) && in.y == int(s.pointer.y) {
			return false
		}

		in.dx, in.dy = in.x-int(s.pointer.x), in.y-int(s.pointer.y)

		s.pointer.x, s.pointer.y = int16(in.x), int16(in.y)
	case inputButton:
		if in.detail == 0 || int(in.detail) > len(s.mouse.buttons) || s.in.pressed[in.detail] == in.down {
			return false
		}

		s.in.pressed[in.detail] = in.down

		if in.detail = s.mouse.buttons[in.detail-1]; in.detail == 0 {
			return false
		}

		var bit uint16
		if in.detail <= 5 {
			bit = proto.KeyButMaskButton1 << (in.detail - 1)
		}

		if in.down {
			s.in.held++
			s.in.buttons |= bit
		} else {
			s.in.held--
			s.in.buttons &^= bit
		}
	case inputKey:
		if in.detail < minKeycode {
			return false
		}

		bit := byte(1) << (in.detail % 8)
		repeat := s.keys.down[in.detail/8]&bit != 0

		if in.down {
			s.keys.down[in.detail/8] |= bit
		} else if !repeat {
			return false
		} else {
			s.keys.down[in.detail/8] &^= bit
		}

		in.repeat = repeat && in.down
		s.xkbKeyState(in.detail, in.down, repeat)
	}

	if in.kind != inputMotion {
		kind := uint8(proto.EvKeyPress)
		if in.kind == inputButton {
			kind = proto.EvButtonPress
		}

		if !in.down {
			kind++
		}

		s.xkbStateNotify(old, in.detail, kind, 0, 0)
	}

	in.x, in.y, in.held = int(s.pointer.x), int(s.pointer.y), s.in.held

	return true
}

func (s *Server) pump() {
	for progress := true; progress; {
		progress = false

		for i, in := range s.in.queue {
			if in.kind == inputKey && s.keyHeld() || in.kind != inputKey && s.pointerHeld() {
				continue
			}

			s.in.queue = slices.Delete(s.in.queue, i, i+1)
			s.dispatch(in, nil)

			progress = true

			break
		}
	}
}

func (s *Server) enqueue(in input) {
	in.time = s.now()

	if !s.advance(&in) {
		return
	}

	if in.repeat {
		release := in
		release.down, release.repeat, release.auto = false, false, true
		s.in.queue = append(s.in.queue, release)
	}

	if n := len(s.in.queue); in.kind == inputMotion && n > 0 && s.in.queue[n-1].kind == inputMotion {
		in.dx, in.dy = in.dx+s.in.queue[n-1].dx, in.dy+s.in.queue[n-1].dy
		s.in.queue[n-1] = in
	} else {
		s.in.queue = append(s.in.queue, in)
	}

	s.pump()
}

func (s *Server) inject(in input) {
	s.locked("input", func() {
		if !s.closed {
			s.syncInput()
			s.dpmsLevel(proto.DPMSDPMSModeOn)
			s.saverInput()
			s.enqueue(in)
			s.settle()
			s.refreshCursor()
		}
	})
}

func (s *Server) Motion(x, y int) {
	s.inject(input{kind: inputMotion, x: x, y: y})
}

func (s *Server) Button(button int, down bool) {
	if button > 0 && button < 32 {
		s.inject(input{kind: inputButton, detail: uint8(button), down: down})
	}
}

func (s *Server) Key(keycode int, down bool) {
	if keycode >= minKeycode && keycode <= maxKeycode {
		s.inject(input{kind: inputKey, detail: uint8(keycode), down: down})
	}
}

func (s *Server) settleInput() {
	if g := s.in.pointerGrab; g != nil && (!g.window.viewable() || g.confine != nil && !g.confine.viewable()) {
		s.ungrabPointer()
	}

	if g := s.in.keyGrab; g != nil && !g.window.viewable() {
		s.ungrabKeyboard()
	}

	s.track()
	s.pump()
}

func (s *Server) forget(w *window) {
	if s.in.window == w {
		s.in.window = w.parent
	}

	if s.in.hint == w {
		s.in.hint = nil
	}

	w.grabs = nil
}

func (s *Server) releaseGrabs(c *client) {
	if g := s.in.pointerGrab; g != nil && g.c == c {
		s.ungrabPointer()
	}

	if g := s.in.keyGrab; g != nil && g.c == c {
		s.ungrabKeyboard()
	}

	s.ungrabPassive(s.root, c)
	s.pump()
}

func (s *Server) ungrabPassive(w *window, c *client) {
	w.grabs = slices.DeleteFunc(w.grabs, func(pg *passiveGrab) bool { return pg.c == c })

	for _, child := range w.children {
		s.ungrabPassive(child, c)
	}
}

func (s *Server) grabTime(t proto.Timestamp, last uint64) (uint64, bool) {
	when := s.stamp(t)
	return when, when <= s.ticks() && when >= last
}

func grabModes(pointer, keyboard uint8) error {
	if pointer > proto.GrabModeAsync {
		return bad(proto.BadValue, uint32(pointer))
	}

	if keyboard > proto.GrabModeAsync {
		return bad(proto.BadValue, uint32(keyboard))
	}

	return nil
}

func (s *Server) pointerGrabArgs(window, confine proto.Window, cur proto.Cursor, mask uint16, pointer, keyboard uint8) (*grab, error) {
	w, err := s.window(window)
	if err != nil {
		return nil, err
	}

	g := &grab{window: w, mask: uint32(mask), pointerMode: pointer, keyboardMode: keyboard}

	if err := grabModes(pointer, keyboard); err != nil {
		return nil, err
	}

	if uint32(mask)&^pointerMasks != 0 {
		return nil, bad(proto.BadValue, uint32(mask))
	}

	if confine != proto.WindowNone {
		if g.confine, err = s.window(confine); err != nil {
			return nil, err
		}
	}

	if cur != proto.CursorNone {
		if g.cursor, err = s.cursor(cur); err != nil {
			return nil, err
		}
	}

	return g, nil
}

func (c *client) GrabPointer(q *proto.GrabPointerRequest) (*proto.GrabPointerReply, error) {
	s := c.s

	g, err := s.pointerGrabArgs(q.GrabWindow, q.ConfineTo, q.Cursor, q.EventMask, q.PointerMode, q.KeyboardMode)
	if err != nil {
		return nil, err
	}

	g.c, g.ownerEvents = c, q.OwnerEvents

	return &proto.GrabPointerReply{Status: s.tryGrabPointer(g, q.Time)}, nil
}

func (s *Server) tryGrabPointer(g *grab, t proto.Timestamp) uint8 {
	when, ok := s.grabTime(t, s.in.pointerTime)
	g.time = when

	switch old := s.in.pointerGrab; {
	case old != nil && old.c != g.c:
		return proto.GrabStatusAlreadyGrabbed
	case !g.window.viewable() || g.confine != nil && !g.confine.viewable():
		return proto.GrabStatusNotViewable
	case !ok:
		return proto.GrabStatusInvalidTime
	case s.in.pointerOther != nil && s.in.pointerOther.c != g.c:
		return proto.GrabStatusFrozen
	}

	s.grabPointer(g)
	s.pump()

	return proto.GrabStatusSuccess
}

func (s *Server) tryGrabKeyboard(g *grab, t proto.Timestamp) uint8 {
	when, ok := s.grabTime(t, s.in.keyTime)
	g.time = when

	switch old := s.in.keyGrab; {
	case old != nil && old.c != g.c:
		return proto.GrabStatusAlreadyGrabbed
	case !g.window.viewable():
		return proto.GrabStatusNotViewable
	case !ok:
		return proto.GrabStatusInvalidTime
	case s.in.keyOther != nil && s.in.keyOther.c != g.c:
		return proto.GrabStatusFrozen
	}

	s.grabKeyboard(g)
	s.pump()

	return proto.GrabStatusSuccess
}

func (c *client) UngrabPointer(q *proto.UngrabPointerRequest) error {
	s := c.s

	if g := s.in.pointerGrab; g != nil && g.c == c {
		if _, ok := s.grabTime(q.Time, s.in.pointerTime); ok {
			s.ungrabPointer()
			s.pump()
		}
	}

	return nil
}

func (c *client) ChangeActivePointerGrab(q *proto.ChangeActivePointerGrabRequest) error {
	s := c.s

	var cur *cursor

	if q.Cursor != proto.CursorNone {
		var err error

		if cur, err = s.cursor(q.Cursor); err != nil {
			return err
		}
	}

	if uint32(q.EventMask)&^pointerMasks != 0 {
		return bad(proto.BadValue, uint32(q.EventMask))
	}

	if g := s.in.pointerGrab; g != nil && g.c == c {
		if _, ok := s.grabTime(q.Time, s.in.pointerTime); ok {
			g.cursor, g.mask = cur, uint32(q.EventMask)
		}
	}

	return nil
}

func (s *Server) addPassive(c *client, pg *passiveGrab) error {
	w := pg.window

	overlap := func(o *passiveGrab) bool {
		if o.isKey != pg.isKey || o.xi != pg.xi {
			return false
		}

		if o.detail != pg.detail && o.detail != proto.GrabAny && pg.detail != proto.GrabAny {
			return false
		}

		return o.modifiers == pg.modifiers || o.modifiers == proto.ModMaskAny || pg.modifiers == proto.ModMaskAny
	}

	for _, o := range w.grabs {
		if o.c != c && overlap(o) {
			return bad(proto.BadAccess, 0)
		}
	}

	w.grabs = slices.DeleteFunc(w.grabs, func(o *passiveGrab) bool {
		return o.c == c && o.isKey == pg.isKey && o.xi == pg.xi && o.detail == pg.detail && o.modifiers == pg.modifiers
	})
	w.grabs = append(w.grabs, pg)

	return nil
}

func (s *Server) removePassive(c *client, w *window, isKey bool, detail uint8, modifiers uint16, extended bool) {
	w.grabs = slices.DeleteFunc(w.grabs, func(o *passiveGrab) bool {
		if o.c != c || o.isKey != isKey || o.xi != extended {
			return false
		}

		details := detail == proto.GrabAny || detail == o.detail
		mods := modifiers == proto.ModMaskAny || modifiers == o.modifiers

		if details && mods {
			return true
		}

		if (details || o.detail == proto.GrabAny) && (mods || o.modifiers == proto.ModMaskAny) {
			if except := (grabException{detail, modifiers}); !slices.Contains(o.except, except) {
				o.except = append(o.except, except)
			}
		}

		return false
	})
}

func grabModifiers(m uint16) error {
	if m != proto.ModMaskAny && m&^0xff != 0 {
		return bad(proto.BadValue, uint32(m))
	}

	return nil
}

func (c *client) GrabButton(q *proto.GrabButtonRequest) error {
	s := c.s

	g, err := s.pointerGrabArgs(q.GrabWindow, q.ConfineTo, q.Cursor, q.EventMask, q.PointerMode, q.KeyboardMode)
	if err != nil {
		return err
	}

	if err := grabModifiers(q.Modifiers); err != nil {
		return err
	}

	g.c, g.ownerEvents = c, q.OwnerEvents

	return s.addPassive(c, &passiveGrab{grab: *g, detail: q.Button, modifiers: q.Modifiers})
}

func (c *client) UngrabButton(q *proto.UngrabButtonRequest) error {
	w, err := c.s.window(q.GrabWindow)
	if err != nil {
		return err
	}

	if err := grabModifiers(q.Modifiers); err != nil {
		return err
	}

	c.s.removePassive(c, w, false, q.Button, q.Modifiers, false)

	return nil
}

func (c *client) GrabKeyboard(q *proto.GrabKeyboardRequest) (*proto.GrabKeyboardReply, error) {
	s := c.s

	w, err := s.window(q.GrabWindow)
	if err != nil {
		return nil, err
	}

	if err := grabModes(q.PointerMode, q.KeyboardMode); err != nil {
		return nil, err
	}

	g := &grab{c: c, window: w, ownerEvents: q.OwnerEvents, pointerMode: q.PointerMode, keyboardMode: q.KeyboardMode}

	return &proto.GrabKeyboardReply{Status: s.tryGrabKeyboard(g, q.Time)}, nil
}

func (c *client) UngrabKeyboard(q *proto.UngrabKeyboardRequest) error {
	s := c.s

	if g := s.in.keyGrab; g != nil && g.c == c {
		if _, ok := s.grabTime(q.Time, s.in.keyTime); ok {
			s.ungrabKeyboard()
			s.pump()
		}
	}

	return nil
}

func (c *client) GrabKey(q *proto.GrabKeyRequest) error {
	s := c.s

	w, err := s.window(q.GrabWindow)
	if err != nil {
		return err
	}

	if err := grabModes(q.PointerMode, q.KeyboardMode); err != nil {
		return err
	}

	if err := grabModifiers(q.Modifiers); err != nil {
		return err
	}

	if q.Key != proto.GrabAny && q.Key < minKeycode {
		return bad(proto.BadValue, uint32(q.Key))
	}

	return s.addPassive(c, &passiveGrab{
		grab:  grab{c: c, window: w, ownerEvents: q.OwnerEvents, pointerMode: q.PointerMode, keyboardMode: q.KeyboardMode},
		isKey: true, detail: uint8(q.Key), modifiers: q.Modifiers,
	})
}

func (c *client) UngrabKey(q *proto.UngrabKeyRequest) error {
	w, err := c.s.window(q.GrabWindow)
	if err != nil {
		return err
	}

	if err := grabModifiers(q.Modifiers); err != nil {
		return err
	}

	c.s.removePassive(c, w, true, uint8(q.Key), q.Modifiers, false)

	return nil
}

func (c *client) AllowEvents(q *proto.AllowEventsRequest) error {
	s := c.s

	if q.Mode > proto.AllowSyncBoth {
		return bad(proto.BadValue, uint32(q.Mode))
	}

	pg, kg := s.in.pointerGrab, s.in.keyGrab
	if pg != nil && pg.c != c {
		pg = nil
	}

	if kg != nil && kg.c != c {
		kg = nil
	}

	var last uint64

	if pg != nil {
		last = pg.time
	}

	if kg != nil {
		last = max(last, kg.time)
	}

	if _, ok := s.grabTime(q.Time, last); !ok {
		return nil
	}

	pointerOther := s.in.pointerOther != nil && s.in.pointerOther.c == c
	keyOther := s.in.keyOther != nil && s.in.keyOther.c == c
	pointerHeld := pg != nil && pg.frozen || pointerOther
	keyHeld := kg != nil && kg.frozen || keyOther

	one := func(g *grab, other **grab, held bool, next uint8) {
		if !held {
			return
		}

		if next != nextNone && g == nil {
			return
		}

		if g != nil {
			g.frozen, g.next = false, next
		}

		if *other != nil && (*other).c == c {
			*other = nil
		}
	}

	replay := func(g *grab, other **grab, ungrab func()) {
		if g == nil || !g.frozen || g.trigger == nil {
			return
		}

		if *other != nil && (*other).c == c {
			*other = nil
		}

		in := *g.trigger
		ungrab()
		s.dispatch(in, g.window)
	}

	switch q.Mode {
	case proto.AllowAsyncPointer:
		one(pg, &s.in.pointerOther, pointerHeld, nextNone)
	case proto.AllowSyncPointer:
		one(pg, &s.in.pointerOther, pointerHeld, nextFreeze)
	case proto.AllowReplayPointer:
		replay(pg, &s.in.pointerOther, s.ungrabPointer)
	case proto.AllowAsyncKeyboard:
		one(kg, &s.in.keyOther, keyHeld, nextNone)
	case proto.AllowSyncKeyboard:
		one(kg, &s.in.keyOther, keyHeld, nextFreeze)
	case proto.AllowReplayKeyboard:
		replay(kg, &s.in.keyOther, s.ungrabKeyboard)
	case proto.AllowAsyncBoth, proto.AllowSyncBoth:
		if !pointerHeld || !keyHeld {
			break
		}

		next := uint8(nextNone)
		if q.Mode == proto.AllowSyncBoth {
			next = nextFreezeBoth
		}

		for _, g := range []*grab{pg, kg} {
			if g != nil {
				g.frozen, g.next = false, next
			}
		}

		if pointerOther {
			s.in.pointerOther = nil
		}

		if keyOther {
			s.in.keyOther = nil
		}
	}

	s.pump()

	return nil
}

func (c *client) WarpPointer(q *proto.WarpPointerRequest) error {
	s := c.s
	x, y := int(s.pointer.x)+int(q.DstX), int(s.pointer.y)+int(q.DstY)

	if q.DstWindow != proto.WindowNone {
		dst, err := s.window(q.DstWindow)
		if err != nil {
			return err
		}

		ox, oy := dst.origin()
		x, y = ox+int(q.DstX), oy+int(q.DstY)
	}

	if q.SrcWindow != proto.WindowNone {
		src, err := s.window(q.SrcWindow)
		if err != nil {
			return err
		}

		ox, oy := src.origin()
		px, py := int(s.pointer.x)-ox, int(s.pointer.y)-oy

		width, height := int(q.SrcWidth), int(q.SrcHeight)
		if width == 0 {
			width = int(src.width) - int(q.SrcX)
		}

		if height == 0 {
			height = int(src.height) - int(q.SrcY)
		}

		if px < int(q.SrcX) || py < int(q.SrcY) || px >= int(q.SrcX)+width || py >= int(q.SrcY)+height || !s.shows(src, int(s.pointer.x), int(s.pointer.y)) {
			return nil
		}
	}

	s.enqueue(input{kind: inputMotion, x: x, y: y})

	return nil
}

func (c *client) ForceScreenSaver(q *proto.ForceScreenSaverRequest) error {
	if q.Mode > proto.ScreenSaverActive {
		return bad(proto.BadValue, uint32(q.Mode))
	}

	if q.Mode == proto.ScreenSaverReset {
		c.s.syncInput()
	}

	c.s.saverSet(q.Mode == proto.ScreenSaverActive, true)

	return nil
}
