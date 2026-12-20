package iks

import (
	"encoding/binary"
	"slices"

	"github.com/gen2brain/iks/internal/proto"
)

const (
	xiMajor     = 2
	xiMinor     = 2
	xiPointer   = 2
	xiKeyboard  = 3
	xiLastEvent = proto.InputGeRawTouchEnd
	xiAnyMods   = 1 << 31

	noDeviceClass = 256

	xiRawMasks = proto.InputXIEventMaskRawKeyPress | proto.InputXIEventMaskRawKeyRelease | proto.InputXIEventMaskRawButtonPress |
		proto.InputXIEventMaskRawButtonRelease | proto.InputXIEventMaskRawMotion | proto.InputXIEventMaskRawTouchBegin |
		proto.InputXIEventMaskRawTouchUpdate | proto.InputXIEventMaskRawTouchEnd
)

var xiButtonLabels = []string{
	"Button Left", "Button Middle", "Button Right", "Button Wheel Up", "Button Wheel Down", "Button Horiz Wheel Left", "Button Horiz Wheel Right",
}

type xiSelect struct {
	c      *client
	device uint16
	mask   uint32
}

func (w *window) xiMask(c *client, device uint16) uint32 {
	var mask uint32

	for _, sel := range w.xi {
		if sel.c == c && (sel.device == device || sel.device <= proto.InputDeviceAllMaster) {
			mask |= sel.mask
		}
	}

	return mask
}

func (w *window) xiClients(device uint16, bit uint32) []*client {
	var out []*client

	for _, sel := range w.xi {
		if sel.mask&bit != 0 && (sel.device == device || sel.device <= proto.InputDeviceAllMaster) && !slices.Contains(out, sel.c) {
			out = append(out, sel.c)
		}
	}

	return out
}

func fp(v int) proto.InputFp1616 { return proto.InputFp1616(v << 16) }

func xiDevice(d proto.InputDeviceId) (pointer bool, err error) {
	switch d {
	case xiPointer:
		return true, nil
	case xiKeyboard:
		return false, nil
	}

	return false, bad(proto.InputBadDevice, uint32(d))
}

func xiMaskValue(words []uint32) (uint32, error) {
	var mask uint32

	for i, word := range words {
		if i == 0 {
			mask = word
		} else if word != 0 {
			return 0, bad(proto.BadValue, word)
		}
	}

	if mask&^(1<<(xiLastEvent+1)-1) != 0 {
		return 0, bad(proto.BadValue, mask)
	}

	return mask, nil
}

func (in input) xi() (device uint16, kind uint16) {
	switch {
	case in.kind == inputMotion:
		return xiPointer, proto.InputGeMotion
	case in.kind == inputButton && in.down:
		return xiPointer, proto.InputGeButtonPress
	case in.kind == inputButton:
		return xiPointer, proto.InputGeButtonRelease
	case in.down:
		return xiKeyboard, proto.InputGeKeyPress
	}

	return xiKeyboard, proto.InputGeKeyRelease
}

func kind(in input) uint16 {
	_, k := in.xi()
	return k
}

func xiButtons(state uint16) []uint32 {
	return []uint32{uint32(state&buttonBits) >> 7}
}

func (s *Server) xiMods(state uint16) proto.InputModifierInfo {
	return proto.InputModifierInfo{
		Base: uint32(s.baseModifiers()), Latched: uint32(s.keys.latched), Locked: uint32(s.keys.locked), Effective: uint32(state & 0xff),
	}
}

func (s *Server) xiGroup() proto.InputGroupInfo {
	kb := &s.keys

	return proto.InputGroupInfo{Latched: kb.latchedGroup, Locked: kb.lockedGroup, Effective: kb.effectiveGroup()}
}

func (s *Server) xiEvent(in input, w *window) proto.Event {
	ox, oy := w.origin()
	device, kind := in.xi()

	ev := proto.InputButtonPressEvent{
		Deviceid: proto.InputDeviceId(device), Time: in.time, Detail: uint32(in.detail), Root: rootID, Event: w.id, Child: childToward(w, s.in.window),
		RootX: fp(in.x), RootY: fp(in.y), EventX: fp(in.x - ox), EventY: fp(in.y - oy), Sourceid: proto.InputDeviceId(device),
		Mods: s.xiMods(in.state), Group: s.xiGroup(), ButtonMask: xiButtons(in.state), ValuatorMask: []uint32{0},
	}

	if in.repeat {
		ev.Flags = proto.InputKeyEventFlagsKeyRepeat
	}

	if device == xiPointer {
		ev.ValuatorMask[0] = 3
		ev.Axisvalues = []proto.InputFp3232{{Integral: int32(in.x)}, {Integral: int32(in.y)}}
	}

	switch kind {
	case proto.InputGeMotion:
		ev.Detail = 0
		out := proto.InputMotionEvent(ev)

		return &out
	case proto.InputGeButtonRelease:
		out := proto.InputButtonReleaseEvent(ev)
		return &out
	case proto.InputGeKeyPress:
		out := proto.InputKeyPressEvent(ev)
		return &out
	case proto.InputGeKeyRelease:
		out := proto.InputKeyReleaseEvent(ev)
		return &out
	}

	return &ev
}

func (s *Server) grabEvent(g *grab, in input) {
	switch {
	case in.spares(g.c, g.xi):
	case g.xi:
		g.c.send(s.xiEvent(in, g.window))
	default:
		g.c.send(s.deviceEvent(in.kind, in, g.window))
	}
}

func (s *Server) xiRaw(in input) {
	device, kind := in.xi()
	kind += proto.InputGeRawKeyPress - proto.InputGeKeyPress

	held := s.in.pointerGrab
	if device == xiKeyboard {
		held = s.in.keyGrab
	}

	for _, c := range s.root.xiClients(device, 1<<kind) {
		if held != nil && held.c != c && c.xiVersion < 2001 {
			continue
		}

		ev := proto.InputRawButtonPressEvent{
			Deviceid: proto.InputDeviceId(device), Time: in.time, Detail: uint32(in.detail), Sourceid: proto.InputDeviceId(device), ValuatorMask: []uint32{0},
		}

		switch kind {
		case proto.InputGeRawMotion:
			ev.Detail, ev.ValuatorMask[0] = 0, 3
			ev.Axisvalues = []proto.InputFp3232{{Integral: int32(in.dx)}, {Integral: int32(in.dy)}}
			ev.AxisvaluesRaw = ev.Axisvalues
			out := proto.InputRawMotionEvent(ev)
			c.send(&out)
		case proto.InputGeRawButtonRelease:
			out := proto.InputRawButtonReleaseEvent(ev)
			c.send(&out)
		case proto.InputGeRawKeyPress:
			out := proto.InputRawKeyPressEvent(ev)
			c.send(&out)
		case proto.InputGeRawKeyRelease:
			out := proto.InputRawKeyReleaseEvent(ev)
			c.send(&out)
		default:
			c.send(&ev)
		}
	}
}

func (s *Server) xiNotify(kind uint16, w *window, detail, mode uint8, child proto.Window, to []*client) {
	ox, oy := w.origin()
	x, y := int(s.pointer.x), int(s.pointer.y)
	device := proto.InputDeviceId(xiPointer)

	if kind == proto.InputGeFocusIn || kind == proto.InputGeFocusOut {
		device = xiKeyboard
	}

	ev := proto.InputEnterEvent{
		Deviceid: device, Time: s.now(), Sourceid: device, Mode: mode, Detail: detail, Root: rootID, Event: w.id, Child: child,
		RootX: fp(x), RootY: fp(y), EventX: fp(x - ox), EventY: fp(y - oy), SameScreen: true, Focus: s.focused(w),
		Mods: s.xiMods(s.state()), Group: s.xiGroup(), Buttons: xiButtons(s.state()),
	}

	for _, c := range to {
		switch kind {
		case proto.InputGeLeave:
			out := proto.InputLeaveEvent(ev)
			c.send(&out)
		case proto.InputGeFocusIn:
			out := proto.InputFocusInEvent(ev)
			c.send(&out)
		case proto.InputGeFocusOut:
			out := proto.InputFocusOutEvent(ev)
			c.send(&out)
		default:
			c.send(&ev)
		}
	}
}

func (s *Server) xiCrossing(enter bool, w *window, detail, mode uint8, child proto.Window) {
	kind := uint16(proto.InputGeLeave)
	if enter {
		kind = proto.InputGeEnter
	}

	if g := s.in.pointerGrab; g != nil && mode != proto.NotifyModeUngrab {
		var mask uint32

		if w == g.window && g.xi {
			mask = g.xiMask
		}

		if g.ownerEvents {
			mask |= w.xiMask(g.c, xiPointer)
		}

		if mask&(1<<kind) != 0 {
			s.xiNotify(kind, w, detail, mode, child, []*client{g.c})
		}

		return
	}

	s.xiNotify(kind, w, detail, mode, child, w.xiClients(xiPointer, 1<<kind))
}

func (s *Server) xiFocus(in bool, w *window, detail, mode uint8) {
	kind := uint16(proto.InputGeFocusOut)
	if in {
		kind = proto.InputGeFocusIn
	}

	s.xiNotify(kind, w, detail, mode, proto.WindowNone, w.xiClients(xiKeyboard, 1<<kind))
}

func (c *client) GenericEventQueryVersion(q *proto.GenericEventQueryVersionRequest) (*proto.GenericEventQueryVersionReply, error) {
	return &proto.GenericEventQueryVersionReply{MajorVersion: 1, MinorVersion: 0}, nil
}

func (c *client) InputGetExtensionVersion(q *proto.InputGetExtensionVersionRequest) (*proto.InputGetExtensionVersionReply, error) {
	return &proto.InputGetExtensionVersionReply{XiReplyType: proto.InputOpGetExtensionVersion, ServerMajor: xiMajor, ServerMinor: xiMinor, Present: true}, nil
}

func (c *client) InputListInputDevices(q *proto.InputListInputDevicesRequest) (*proto.InputListInputDevicesReply, error) {
	s := c.s

	reply := &proto.InputListInputDevicesReply{
		XiReplyType: proto.InputOpListInputDevices,
		Devices: []proto.InputDeviceInfo{
			{DeviceType: s.intern("MOUSE"), DeviceId: xiPointer, NumClassInfo: 2, DeviceUse: proto.InputDeviceUseIsXPointer},
			{DeviceType: s.intern("KEYBOARD"), DeviceId: xiKeyboard, NumClassInfo: 1, DeviceUse: proto.InputDeviceUseIsXKeyboard},
		},
		Infos: make([]proto.InputInputInfo, 3),
		Names: []proto.Str{{Name: "Virtual core pointer"}, {Name: "Virtual core keyboard"}},
	}

	reply.Infos[0].ClassId, reply.Infos[0].Len = proto.InputInputClassButton, 4
	reply.Infos[0].Button.NumButtons = uint16(len(s.mouse.buttons))
	reply.Infos[1].ClassId, reply.Infos[1].Len = proto.InputInputClassValuator, 8+2*12
	reply.Infos[1].Valuator.Axes = []proto.InputAxisInfo{{Maximum: -1}, {Maximum: -1}}
	reply.Infos[2].ClassId, reply.Infos[2].Len = proto.InputInputClassKey, 8
	reply.Infos[2].Key.MinKeycode, reply.Infos[2].Key.MaxKeycode, reply.Infos[2].Key.NumKeys = minKeycode, maxKeycode, maxKeycode-minKeycode+1

	return reply, nil
}

func (c *client) InputSelectExtensionEvent(q *proto.InputSelectExtensionEventRequest) error {
	if _, err := c.s.window(q.Window); err != nil {
		return err
	}

	for _, class := range q.Classes {
		if class>>8 != noDeviceClass {
			return bad(proto.InputBadClass, uint32(class))
		}
	}

	return nil
}

func (c *client) InputGetSelectedExtensionEvents(q *proto.InputGetSelectedExtensionEventsRequest) (*proto.InputGetSelectedExtensionEventsReply, error) {
	if _, err := c.s.window(q.Window); err != nil {
		return nil, err
	}

	return &proto.InputGetSelectedExtensionEventsReply{XiReplyType: proto.InputOpGetSelectedExtensionEvents}, nil
}

func (c *client) InputChangeDeviceDontPropagateList(q *proto.InputChangeDeviceDontPropagateListRequest) error {
	if _, err := c.s.window(q.Window); err != nil {
		return err
	}

	if len(q.Classes) > 0 {
		return bad(proto.InputBadClass, uint32(q.Classes[0]))
	}

	return nil
}

func (c *client) InputGetDeviceDontPropagateList(q *proto.InputGetDeviceDontPropagateListRequest) (*proto.InputGetDeviceDontPropagateListReply, error) {
	if _, err := c.s.window(q.Window); err != nil {
		return nil, err
	}

	return &proto.InputGetDeviceDontPropagateListReply{XiReplyType: proto.InputOpGetDeviceDontPropagateList}, nil
}

func (c *client) InputXIQueryVersion(q *proto.InputXIQueryVersionRequest) (*proto.InputXIQueryVersionReply, error) {
	if q.MajorVersion < 2 {
		return nil, bad(proto.BadValue, uint32(q.MajorVersion))
	}

	version := min(uint32(q.MajorVersion)*1000+uint32(q.MinorVersion), xiMajor*1000+xiMinor)
	if c.xiVersion != 0 {
		version = min(version, c.xiVersion)
	}

	c.xiVersion = version

	return &proto.InputXIQueryVersionReply{MajorVersion: uint16(version / 1000), MinorVersion: uint16(version % 1000)}, nil
}

func (s *Server) xiInfo(pointer bool) proto.InputXIDeviceInfo {
	if !pointer {
		info := proto.InputXIDeviceInfo{
			Deviceid: xiKeyboard, Type: proto.InputDeviceTypeMasterKeyboard, Attachment: xiPointer, Enabled: true, Name: "Virtual core keyboard",
			Classes: []proto.InputDeviceClass{{Type: proto.InputDeviceClassTypeKey, Sourceid: xiKeyboard}},
		}

		for code := uint32(minKeycode); code <= maxKeycode; code++ {
			info.Classes[0].Key.Keys = append(info.Classes[0].Key.Keys, code)
		}

		return info
	}

	info := proto.InputXIDeviceInfo{
		Deviceid: xiPointer, Type: proto.InputDeviceTypeMasterPointer, Attachment: xiKeyboard, Enabled: true, Name: "Virtual core pointer",
		Classes: make([]proto.InputDeviceClass, 3),
	}

	buttons := &info.Classes[0]
	buttons.Type, buttons.Sourceid = proto.InputDeviceClassTypeButton, xiPointer
	buttons.Button.NumButtons = uint16(len(s.mouse.buttons))
	buttons.Button.State = make([]uint32, (len(s.mouse.buttons)+31)/32)
	buttons.Button.Labels = make([]proto.Atom, len(s.mouse.buttons))

	for i := range buttons.Button.Labels {
		if i < len(xiButtonLabels) {
			buttons.Button.Labels[i] = s.intern(xiButtonLabels[i])
		}

		if i < 5 && s.in.buttons&(proto.KeyButMaskButton1<<i) != 0 {
			buttons.Button.State[0] |= 1 << (i + 1)
		}
	}

	for i, label := range []string{"Rel X", "Rel Y"} {
		axis := &info.Classes[1+i]
		axis.Type, axis.Sourceid = proto.InputDeviceClassTypeValuator, xiPointer
		axis.Valuator.Number, axis.Valuator.Label, axis.Valuator.Mode = uint16(i), s.intern(label), proto.InputValuatorModeRelative
		axis.Valuator.Min.Integral, axis.Valuator.Max.Integral = -1, -1
		axis.Valuator.Value.Integral = int32([]int16{s.pointer.x, s.pointer.y}[i])
	}

	return info
}

func (c *client) InputXIQueryDevice(q *proto.InputXIQueryDeviceRequest) (*proto.InputXIQueryDeviceReply, error) {
	s := c.s

	switch q.Deviceid {
	case proto.InputDeviceAll, proto.InputDeviceAllMaster:
		return &proto.InputXIQueryDeviceReply{Infos: []proto.InputXIDeviceInfo{s.xiInfo(true), s.xiInfo(false)}}, nil
	}

	pointer, err := xiDevice(q.Deviceid)
	if err != nil {
		return nil, err
	}

	return &proto.InputXIQueryDeviceReply{Infos: []proto.InputXIDeviceInfo{s.xiInfo(pointer)}}, nil
}

func (c *client) InputXISelectEvents(q *proto.InputXISelectEventsRequest) error {
	s := c.s

	w, err := s.window(q.Window)
	if err != nil {
		return err
	}

	masks := make([]uint32, len(q.Masks))

	for i, m := range q.Masks {
		if m.Deviceid > xiKeyboard {
			return bad(proto.InputBadDevice, uint32(m.Deviceid))
		}

		mask, err := xiMaskValue(m.Mask)
		if err != nil {
			return err
		}

		if mask&proto.InputXIEventMaskHierarchy != 0 && m.Deviceid != proto.InputDeviceAll {
			return bad(proto.BadValue, mask)
		}

		if mask&(xiRawMasks|proto.InputXIEventMaskHierarchy) != 0 && w != s.root {
			return bad(proto.BadValue, mask)
		}

		if exclusive := mask & (proto.InputXIEventMaskButtonPress | proto.InputXIEventMaskTouchBegin); exclusive != 0 {
			for _, sel := range w.xi {
				related := sel.device == uint16(m.Deviceid) || sel.device <= proto.InputDeviceAllMaster || m.Deviceid <= proto.InputDeviceAllMaster
				if sel.c != c && sel.mask&exclusive != 0 && related {
					return bad(proto.BadAccess, 0)
				}
			}
		}

		masks[i] = mask
	}

	for i, m := range q.Masks {
		w.xi = slices.DeleteFunc(w.xi, func(sel xiSelect) bool { return sel.c == c && sel.device == uint16(m.Deviceid) })

		if masks[i] != 0 {
			w.xi = append(w.xi, xiSelect{c, uint16(m.Deviceid), masks[i]})
		}
	}

	return nil
}

func (c *client) InputXIGetSelectedEvents(q *proto.InputXIGetSelectedEventsRequest) (*proto.InputXIGetSelectedEventsReply, error) {
	w, err := c.s.window(q.Window)
	if err != nil {
		return nil, err
	}

	reply := &proto.InputXIGetSelectedEventsReply{}

	for _, sel := range w.xi {
		if sel.c == c {
			reply.Masks = append(reply.Masks, proto.InputEventMask{Deviceid: proto.InputDeviceId(sel.device), Mask: []uint32{sel.mask}})
		}
	}

	return reply, nil
}

func (c *client) InputXIQueryPointer(q *proto.InputXIQueryPointerRequest) (*proto.InputXIQueryPointerReply, error) {
	s := c.s

	w, err := s.window(q.Window)
	if err != nil {
		return nil, err
	}

	if q.Deviceid != xiPointer {
		return nil, bad(proto.InputBadDevice, uint32(q.Deviceid))
	}

	ox, oy := w.origin()
	x, y := int(s.pointer.x)-ox, int(s.pointer.y)-oy

	reply := &proto.InputXIQueryPointerReply{
		Root: rootID, RootX: fp(int(s.pointer.x)), RootY: fp(int(s.pointer.y)), WinX: fp(x), WinY: fp(y), SameScreen: true,
		Mods: s.xiMods(s.state()), Group: s.xiGroup(), Buttons: xiButtons(s.state()),
	}

	if child := w.childAt(x, y); child != nil {
		reply.Child = child.id
	}

	return reply, nil
}

func (c *client) InputXIWarpPointer(q *proto.InputXIWarpPointerRequest) error {
	if q.Deviceid != xiPointer {
		return bad(proto.InputBadDevice, uint32(q.Deviceid))
	}

	return c.WarpPointer(&proto.WarpPointerRequest{
		SrcWindow: q.SrcWin, DstWindow: q.DstWin, SrcX: int16(q.SrcX >> 16), SrcY: int16(q.SrcY >> 16), SrcWidth: q.SrcWidth, SrcHeight: q.SrcHeight,
		DstX: int16(q.DstX >> 16), DstY: int16(q.DstY >> 16),
	})
}

func (c *client) InputXIChangeCursor(q *proto.InputXIChangeCursorRequest) error {
	s := c.s

	w, err := s.window(q.Window)
	if err != nil {
		return err
	}

	if q.Deviceid != xiPointer {
		return bad(proto.InputBadDevice, uint32(q.Deviceid))
	}

	var cur *cursor

	if q.Cursor != proto.CursorNone {
		if cur, err = s.cursor(q.Cursor); err != nil {
			return err
		}
	}

	w.xiCursor = cur

	return nil
}

func (c *client) InputXIChangeHierarchy(q *proto.InputXIChangeHierarchyRequest) error {
	return bad(proto.BadImplementation, 0)
}

func (c *client) InputXISetClientPointer(q *proto.InputXISetClientPointerRequest) error {
	s := c.s

	if q.Window != proto.WindowNone && s.res[uint32(q.Window)] == nil && (s.owner(uint32(q.Window)) == nil || uint32(q.Window)&idMask != 0) {
		return bad(proto.BadWindow, uint32(q.Window))
	}

	if q.Deviceid != xiPointer {
		return bad(proto.InputBadDevice, uint32(q.Deviceid))
	}

	return nil
}

func (c *client) InputXIGetClientPointer(q *proto.InputXIGetClientPointerRequest) (*proto.InputXIGetClientPointerReply, error) {
	return &proto.InputXIGetClientPointerReply{Set: true, Deviceid: xiPointer}, nil
}

func (c *client) InputXISetFocus(q *proto.InputXISetFocusRequest) error {
	if q.Deviceid != xiKeyboard {
		return bad(proto.InputBadDevice, uint32(q.Deviceid))
	}

	return c.SetInputFocus(&proto.SetInputFocusRequest{RevertTo: proto.InputFocusParent, Focus: q.Window, Time: q.Time})
}

func (c *client) InputXIGetFocus(q *proto.InputXIGetFocusRequest) (*proto.InputXIGetFocusReply, error) {
	if q.Deviceid != xiKeyboard {
		return nil, bad(proto.InputBadDevice, uint32(q.Deviceid))
	}

	return &proto.InputXIGetFocusReply{Focus: c.s.focus.window}, nil
}

func (s *Server) xiGrab(c *client, window proto.Window, cur proto.Cursor, device proto.InputDeviceId, mode, paired uint8, owner bool, words []uint32) (*grab, bool, error) {
	pointer, err := xiDevice(device)
	if err != nil {
		return nil, false, err
	}

	w, err := s.window(window)
	if err != nil {
		return nil, false, err
	}

	if mode > proto.InputGrabMode22Async {
		return nil, false, bad(proto.BadValue, uint32(mode))
	}

	if paired > proto.InputGrabMode22Async {
		return nil, false, bad(proto.BadValue, uint32(paired))
	}

	mask, err := xiMaskValue(words)
	if err != nil {
		return nil, false, err
	}

	g := &grab{c: c, window: w, ownerEvents: owner, xi: true, xiMask: mask, pointerMode: mode, keyboardMode: paired}
	if !pointer {
		g.pointerMode, g.keyboardMode = paired, mode
	}

	if cur != proto.CursorNone {
		if g.cursor, err = s.cursor(cur); err != nil {
			return nil, false, err
		}
	}

	return g, pointer, nil
}

func (c *client) InputXIGrabDevice(q *proto.InputXIGrabDeviceRequest) (*proto.InputXIGrabDeviceReply, error) {
	s := c.s

	g, pointer, err := s.xiGrab(c, q.Window, q.Cursor, q.Deviceid, q.Mode, q.PairedDeviceMode, q.OwnerEvents, q.Mask)
	if err != nil {
		return nil, err
	}

	if pointer {
		return &proto.InputXIGrabDeviceReply{Status: s.tryGrabPointer(g, q.Time)}, nil
	}

	return &proto.InputXIGrabDeviceReply{Status: s.tryGrabKeyboard(g, q.Time)}, nil
}

func (c *client) InputXIUngrabDevice(q *proto.InputXIUngrabDeviceRequest) error {
	s := c.s

	pointer, err := xiDevice(q.Deviceid)
	if err != nil {
		return err
	}

	if g := s.in.pointerGrab; pointer && g != nil && g.c == c && g.xi {
		if _, ok := s.grabTime(q.Time, s.in.pointerTime); ok {
			s.ungrabPointer()
			s.pump()
		}
	}

	if g := s.in.keyGrab; !pointer && g != nil && g.c == c && g.xi {
		if _, ok := s.grabTime(q.Time, s.in.keyTime); ok {
			s.ungrabKeyboard()
			s.pump()
		}
	}

	return nil
}

func (c *client) InputXIAllowEvents(q *proto.InputXIAllowEventsRequest) error {
	pointer, err := xiDevice(q.Deviceid)
	if err != nil {
		return err
	}

	modes := [...]uint8{proto.AllowAsyncKeyboard, proto.AllowSyncKeyboard, proto.AllowReplayKeyboard, proto.AllowAsyncPointer, proto.AllowAsyncBoth, proto.AllowSyncBoth}
	if pointer {
		modes = [...]uint8{proto.AllowAsyncPointer, proto.AllowSyncPointer, proto.AllowReplayPointer, proto.AllowAsyncKeyboard, proto.AllowAsyncBoth, proto.AllowSyncBoth}
	}

	if int(q.EventMode) >= len(modes) {
		return bad(proto.BadValue, uint32(q.EventMode))
	}

	return c.AllowEvents(&proto.AllowEventsRequest{Mode: modes[q.EventMode], Time: q.Time})
}

func xiModifiers(m uint32) (uint16, bool) {
	switch {
	case m == xiAnyMods:
		return proto.ModMaskAny, true
	case m <= 0xff:
		return uint16(m), true
	}

	return 0, false
}

func (c *client) InputXIPassiveGrabDevice(q *proto.InputXIPassiveGrabDeviceRequest) (*proto.InputXIPassiveGrabDeviceReply, error) {
	s := c.s

	g, pointer, err := s.xiGrab(c, q.GrabWindow, q.Cursor, q.Deviceid, q.GrabMode, q.PairedDeviceMode, q.OwnerEvents, q.Mask)
	if err != nil {
		return nil, err
	}

	reply := &proto.InputXIPassiveGrabDeviceReply{}

	switch {
	case q.GrabType > proto.InputGrabTypeTouchBegin:
		return nil, bad(proto.BadValue, uint32(q.GrabType))
	case q.Detail > 0xff:
		return nil, bad(proto.BadValue, q.Detail)
	case q.GrabType == proto.InputGrabTypeButton && !pointer, q.GrabType == proto.InputGrabTypeKeycode && pointer:
		return nil, bad(proto.InputBadDevice, uint32(q.Deviceid))
	case q.GrabType > proto.InputGrabTypeKeycode:
		for _, m := range q.Modifiers {
			reply.Modifiers = append(reply.Modifiers, proto.InputGrabModifierInfo{Modifiers: m, Status: proto.GrabStatusAlreadyGrabbed})
		}

		return reply, nil
	}

	for _, m := range q.Modifiers {
		modifiers, ok := xiModifiers(m)
		if !ok {
			continue
		}

		pg := &passiveGrab{grab: *g, isKey: !pointer, detail: uint8(q.Detail), modifiers: modifiers}
		if s.addPassive(c, pg) != nil {
			reply.Modifiers = append(reply.Modifiers, proto.InputGrabModifierInfo{Modifiers: m, Status: proto.GrabStatusAlreadyGrabbed})
		}
	}

	return reply, nil
}

func (c *client) InputXIPassiveUngrabDevice(q *proto.InputXIPassiveUngrabDeviceRequest) error {
	s := c.s

	pointer, err := xiDevice(q.Deviceid)
	if err != nil {
		return err
	}

	w, err := s.window(q.GrabWindow)
	if err != nil {
		return err
	}

	switch {
	case q.GrabType > proto.InputGrabTypeTouchBegin:
		return bad(proto.BadValue, uint32(q.GrabType))
	case q.Detail > 0xff:
		return bad(proto.BadValue, q.Detail)
	case q.GrabType > proto.InputGrabTypeKeycode || pointer != (q.GrabType == proto.InputGrabTypeButton):
		return nil
	}

	for _, m := range q.Modifiers {
		if modifiers, ok := xiModifiers(m); ok {
			s.removePassive(c, w, !pointer, uint8(q.Detail), modifiers, true)
		}
	}

	return nil
}

func (s *Server) xiProperties(d proto.InputDeviceId) (*[]*property, error) {
	pointer, err := xiDevice(d)
	if err != nil {
		return nil, err
	}

	if pointer {
		return &s.xiProps[0], nil
	}

	return &s.xiProps[1], nil
}

func (s *Server) xiPropertyNotify(d proto.InputDeviceId, name proto.Atom, what uint8) {
	var sent []*client

	var walk func(w *window)

	walk = func(w *window) {
		for _, c := range w.xiClients(uint16(d), proto.InputXIEventMaskProperty) {
			if !slices.Contains(sent, c) {
				sent = append(sent, c)
				c.send(&proto.InputPropertyEvent{Deviceid: d, Time: s.now(), Property: name, What: what})
			}
		}

		for _, child := range w.children {
			walk(child)
		}
	}

	walk(s.root)
}

func (c *client) InputXIListProperties(q *proto.InputXIListPropertiesRequest) (*proto.InputXIListPropertiesReply, error) {
	props, err := c.s.xiProperties(q.Deviceid)
	if err != nil {
		return nil, err
	}

	reply := &proto.InputXIListPropertiesReply{}
	for _, p := range *props {
		reply.Properties = append(reply.Properties, p.name)
	}

	return reply, nil
}

func (c *client) InputXIChangeProperty(q *proto.InputXIChangePropertyRequest) error {
	s := c.s

	props, err := s.xiProperties(q.Deviceid)
	if err != nil {
		return err
	}

	if err := s.atom(q.Property); err != nil {
		return err
	}

	if err := s.atom(q.Type); err != nil {
		return err
	}

	if q.Mode > proto.PropModeAppend {
		return bad(proto.BadValue, uint32(q.Mode))
	}

	var data []byte

	switch q.Format {
	case 8:
		data = slices.Clone(q.Data8)
	case 16:
		for _, v := range q.Data16 {
			data = binary.LittleEndian.AppendUint16(data, v)
		}
	case 32:
		for _, v := range q.Data32 {
			data = binary.LittleEndian.AppendUint32(data, v)
		}
	default:
		return bad(proto.BadValue, uint32(q.Format))
	}

	i := slices.IndexFunc(*props, func(p *property) bool { return p.name == q.Property })

	held := len(data)
	if i >= 0 && q.Mode != proto.PropModeReplace {
		held += len((*props)[i].data)
	}

	if held > maxDeviceProperty || i < 0 && len(*props) >= maxDeviceProperties {
		return bad(proto.BadAlloc, 0)
	}

	if i < 0 {
		*props = append(*props, &property{name: q.Property, typ: q.Type, format: q.Format, data: data})
		s.xiPropertyNotify(q.Deviceid, q.Property, proto.InputPropertyFlagCreated)

		return nil
	}

	p := (*props)[i]

	switch {
	case q.Mode == proto.PropModeReplace:
		p.typ, p.format, p.data = q.Type, q.Format, data
	case p.typ != q.Type || p.format != q.Format:
		return bad(proto.BadMatch, 0)
	case q.Mode == proto.PropModePrepend:
		p.data = append(data, p.data...)
	default:
		p.data = append(slices.Clone(p.data), data...)
	}

	s.xiPropertyNotify(q.Deviceid, q.Property, proto.InputPropertyFlagModified)

	return nil
}

func (c *client) InputXIDeleteProperty(q *proto.InputXIDeletePropertyRequest) error {
	s := c.s

	props, err := s.xiProperties(q.Deviceid)
	if err != nil {
		return err
	}

	if err := s.atom(q.Property); err != nil {
		return err
	}

	if i := slices.IndexFunc(*props, func(p *property) bool { return p.name == q.Property }); i >= 0 {
		*props = slices.Delete(*props, i, i+1)
		s.xiPropertyNotify(q.Deviceid, q.Property, proto.InputPropertyFlagDeleted)
	}

	return nil
}

func (c *client) InputXIGetProperty(q *proto.InputXIGetPropertyRequest) (*proto.InputXIGetPropertyReply, error) {
	s := c.s

	props, err := s.xiProperties(q.Deviceid)
	if err != nil {
		return nil, err
	}

	if err := s.atom(q.Property); err != nil {
		return nil, err
	}

	if q.Type != proto.GetPropertyTypeAny {
		if err := s.atom(q.Type); err != nil {
			return nil, err
		}
	}

	reply := &proto.InputXIGetPropertyReply{}

	i := slices.IndexFunc(*props, func(p *property) bool { return p.name == q.Property })
	if i < 0 {
		return reply, nil
	}

	p := (*props)[i]
	reply.Type, reply.Format = p.typ, p.format

	if q.Type != proto.GetPropertyTypeAny && q.Type != p.typ {
		reply.BytesAfter = uint32(len(p.data))
		return reply, nil
	}

	start := int64(q.Offset) * 4
	if start > int64(len(p.data)) {
		return nil, bad(proto.BadValue, q.Offset)
	}

	n := min(int64(q.Len)*4, int64(len(p.data))-start)
	data := p.data[start : start+n]
	reply.BytesAfter = uint32(int64(len(p.data)) - start - n)
	reply.NumItems = uint32(n) / uint32(p.format/8)

	switch p.format {
	case 8:
		reply.Data8 = slices.Clone(data)
	case 16:
		for i := 0; i+2 <= len(data); i += 2 {
			reply.Data16 = append(reply.Data16, binary.LittleEndian.Uint16(data[i:]))
		}
	case 32:
		for i := 0; i+4 <= len(data); i += 4 {
			reply.Data32 = append(reply.Data32, binary.LittleEndian.Uint32(data[i:]))
		}
	}

	if q.Delete && reply.BytesAfter == 0 {
		*props = slices.Delete(*props, i, i+1)
		s.xiPropertyNotify(q.Deviceid, q.Property, proto.InputPropertyFlagDeleted)
	}

	return reply, nil
}

func (c *client) InputXIBarrierReleasePointer(q *proto.InputXIBarrierReleasePointerRequest) error {
	return nil
}

func (c *client) InputOpenDevice(q *proto.InputOpenDeviceRequest) (*proto.InputOpenDeviceReply, error) {
	return nil, bad(proto.InputBadDevice, 0)
}

func (c *client) InputCloseDevice(q *proto.InputCloseDeviceRequest) error {
	return bad(proto.InputBadDevice, 0)
}

func (c *client) InputSetDeviceMode(q *proto.InputSetDeviceModeRequest) (*proto.InputSetDeviceModeReply, error) {
	return nil, bad(proto.InputBadDevice, 0)
}

func (c *client) InputGetDeviceMotionEvents(q *proto.InputGetDeviceMotionEventsRequest) (*proto.InputGetDeviceMotionEventsReply, error) {
	return nil, bad(proto.InputBadDevice, 0)
}

func (c *client) InputChangeKeyboardDevice(q *proto.InputChangeKeyboardDeviceRequest) (*proto.InputChangeKeyboardDeviceReply, error) {
	return nil, bad(proto.InputBadDevice, 0)
}

func (c *client) InputChangePointerDevice(q *proto.InputChangePointerDeviceRequest) (*proto.InputChangePointerDeviceReply, error) {
	return nil, bad(proto.InputBadDevice, 0)
}

func (c *client) InputGrabDevice(q *proto.InputGrabDeviceRequest) (*proto.InputGrabDeviceReply, error) {
	return nil, bad(proto.InputBadDevice, 0)
}

func (c *client) InputUngrabDevice(q *proto.InputUngrabDeviceRequest) error {
	return bad(proto.InputBadDevice, 0)
}

func (c *client) InputGrabDeviceKey(q *proto.InputGrabDeviceKeyRequest) error {
	return bad(proto.InputBadDevice, 0)
}

func (c *client) InputUngrabDeviceKey(q *proto.InputUngrabDeviceKeyRequest) error {
	return bad(proto.InputBadDevice, 0)
}

func (c *client) InputGrabDeviceButton(q *proto.InputGrabDeviceButtonRequest) error {
	return bad(proto.InputBadDevice, 0)
}

func (c *client) InputUngrabDeviceButton(q *proto.InputUngrabDeviceButtonRequest) error {
	return bad(proto.InputBadDevice, 0)
}

func (c *client) InputAllowDeviceEvents(q *proto.InputAllowDeviceEventsRequest) error {
	return bad(proto.InputBadDevice, 0)
}

func (c *client) InputGetDeviceFocus(q *proto.InputGetDeviceFocusRequest) (*proto.InputGetDeviceFocusReply, error) {
	return nil, bad(proto.InputBadDevice, 0)
}

func (c *client) InputSetDeviceFocus(q *proto.InputSetDeviceFocusRequest) error {
	return bad(proto.InputBadDevice, 0)
}

func (c *client) InputGetFeedbackControl(q *proto.InputGetFeedbackControlRequest) (*proto.InputGetFeedbackControlReply, error) {
	return nil, bad(proto.InputBadDevice, 0)
}

func (c *client) InputChangeFeedbackControl(q *proto.InputChangeFeedbackControlRequest) error {
	return bad(proto.InputBadDevice, 0)
}

func (c *client) InputGetDeviceKeyMapping(q *proto.InputGetDeviceKeyMappingRequest) (*proto.InputGetDeviceKeyMappingReply, error) {
	return nil, bad(proto.InputBadDevice, 0)
}

func (c *client) InputChangeDeviceKeyMapping(q *proto.InputChangeDeviceKeyMappingRequest) error {
	return bad(proto.InputBadDevice, 0)
}

func (c *client) InputGetDeviceModifierMapping(q *proto.InputGetDeviceModifierMappingRequest) (*proto.InputGetDeviceModifierMappingReply, error) {
	return nil, bad(proto.InputBadDevice, 0)
}

func (c *client) InputSetDeviceModifierMapping(q *proto.InputSetDeviceModifierMappingRequest) (*proto.InputSetDeviceModifierMappingReply, error) {
	return nil, bad(proto.InputBadDevice, 0)
}

func (c *client) InputGetDeviceButtonMapping(q *proto.InputGetDeviceButtonMappingRequest) (*proto.InputGetDeviceButtonMappingReply, error) {
	return nil, bad(proto.InputBadDevice, 0)
}

func (c *client) InputSetDeviceButtonMapping(q *proto.InputSetDeviceButtonMappingRequest) (*proto.InputSetDeviceButtonMappingReply, error) {
	return nil, bad(proto.InputBadDevice, 0)
}

func (c *client) InputQueryDeviceState(q *proto.InputQueryDeviceStateRequest) (*proto.InputQueryDeviceStateReply, error) {
	return nil, bad(proto.InputBadDevice, 0)
}

func (c *client) InputDeviceBell(q *proto.InputDeviceBellRequest) error {
	return bad(proto.InputBadDevice, 0)
}

func (c *client) InputSetDeviceValuators(q *proto.InputSetDeviceValuatorsRequest) (*proto.InputSetDeviceValuatorsReply, error) {
	return nil, bad(proto.InputBadDevice, 0)
}

func (c *client) InputGetDeviceControl(q *proto.InputGetDeviceControlRequest) (*proto.InputGetDeviceControlReply, error) {
	return nil, bad(proto.InputBadDevice, 0)
}

func (c *client) InputChangeDeviceControl(q *proto.InputChangeDeviceControlRequest) (*proto.InputChangeDeviceControlReply, error) {
	return nil, bad(proto.InputBadDevice, 0)
}

func (c *client) InputListDeviceProperties(q *proto.InputListDevicePropertiesRequest) (*proto.InputListDevicePropertiesReply, error) {
	return nil, bad(proto.InputBadDevice, 0)
}

func (c *client) InputChangeDeviceProperty(q *proto.InputChangeDevicePropertyRequest) error {
	return bad(proto.InputBadDevice, 0)
}

func (c *client) InputDeleteDeviceProperty(q *proto.InputDeleteDevicePropertyRequest) error {
	return bad(proto.InputBadDevice, 0)
}

func (c *client) InputGetDeviceProperty(q *proto.InputGetDevicePropertyRequest) (*proto.InputGetDevicePropertyReply, error) {
	return nil, bad(proto.InputBadDevice, 0)
}

func (c *client) InputSendExtensionEvent(q *proto.InputSendExtensionEventRequest) error {
	return bad(proto.InputBadDevice, 0)
}
