package iks

import (
	"slices"

	"github.com/gen2brain/iks/internal/proto"
)

const (
	minKeycode = 8
	maxKeycode = 255
	keycodes   = maxKeycode - minKeycode + 1
)

type keyboard struct {
	width     int
	syms      []proto.Keysym
	modifiers [][]proto.Keycode
	down      [32]byte
	control   proto.GetKeyboardControlReply

	locked, latched           uint8
	lockedGroup, latchedGroup uint8
	xkb                       proto.XkbGetControlsReply

	symDown map[proto.Keysym]uint8
	spare   []uint8
}

type pointerControl struct {
	buttons     []uint8
	numerator   int16
	denominator int16
	threshold   int16
}

var defaultKeys = map[proto.Keycode][2]proto.Keysym{
	9: {0xff1b}, 10: {'1', '!'}, 11: {'2', '@'}, 12: {'3', '#'}, 13: {'4', '$'}, 14: {'5', '%'}, 15: {'6', '^'}, 16: {'7', '&'},
	17: {'8', '*'}, 18: {'9', '('}, 19: {'0', ')'}, 20: {'-', '_'}, 21: {'=', '+'}, 22: {0xff08}, 23: {0xff09, 0xfe20},
	34: {'[', '{'}, 35: {']', '}'}, 36: {0xff0d}, 37: {0xffe3}, 47: {';', ':'}, 48: {'\'', '"'}, 49: {'`', '~'}, 50: {0xffe1},
	51: {'\\', '|'}, 59: {',', '<'}, 60: {'.', '>'}, 61: {'/', '?'}, 62: {0xffe2}, 63: {0xffaa}, 64: {0xffe9}, 65: {' '}, 66: {0xffe5},
	67: {0xffbe}, 68: {0xffbf}, 69: {0xffc0}, 70: {0xffc1}, 71: {0xffc2}, 72: {0xffc3}, 73: {0xffc4}, 74: {0xffc5}, 75: {0xffc6},
	76: {0xffc7}, 77: {0xff7f}, 78: {0xff14}, 79: {0xffb7}, 80: {0xffb8}, 81: {0xffb9}, 82: {0xffad}, 83: {0xffb4}, 84: {0xffb5},
	85: {0xffb6}, 86: {0xffab}, 87: {0xffb1}, 88: {0xffb2}, 89: {0xffb3}, 90: {0xffb0}, 91: {0xffae}, 95: {0xffc8}, 96: {0xffc9},
	104: {0xff8d}, 105: {0xffe4}, 106: {0xffaf}, 107: {0xff61}, 108: {0xffea}, 110: {0xff50}, 111: {0xff52}, 112: {0xff55},
	113: {0xff51}, 114: {0xff53}, 115: {0xff57}, 116: {0xff54}, 117: {0xff56}, 118: {0xff63}, 119: {0xffff}, 127: {0xff13},
	133: {0xffeb}, 134: {0xffec}, 135: {0xff67},
}

var letterKeys = map[proto.Keycode]string{24: "qwertyuiop", 38: "asdfghjkl", 52: "zxcvbnm"}

func newKeyboard() keyboard {
	kb := keyboard{width: 2, syms: make([]proto.Keysym, keycodes*2)}

	for code, syms := range defaultKeys {
		copy(kb.syms[int(code-minKeycode)*2:], syms[:])
	}

	for first, row := range letterKeys {
		for i, ch := range row {
			at := (int(first) + i - minKeycode) * 2
			kb.syms[at], kb.syms[at+1] = proto.Keysym(ch), proto.Keysym(ch-'a'+'A')
		}
	}

	kb.modifiers = [][]proto.Keycode{{50, 62}, {66}, {37, 105}, {64, 108}, {77}, {}, {133, 134}, {}}
	kb.control = proto.GetKeyboardControlReply{GlobalAutoRepeat: proto.AutoRepeatModeOn, BellPercent: 50, BellPitch: 400, BellDuration: 100}

	for i := range kb.control.AutoRepeats {
		kb.control.AutoRepeats[i] = 0xff
	}

	kb.xkb = proto.XkbGetControlsReply{
		MouseKeysDfltBtn: 1, IgnoreLockModsMask: proto.ModMaskLock, IgnoreLockModsRealMods: proto.ModMaskLock,
		RepeatDelay: 660, RepeatInterval: 40, SlowKeysDelay: 300, DebounceDelay: 300,
		MouseKeysDelay: 160, MouseKeysInterval: 40, MouseKeysTimeToMax: 30, MouseKeysMaxSpeed: 30, MouseKeysCurve: 500,
		AccessXTimeout: 120, EnabledControls: proto.XkbBoolCtrlAudibleBellMask,
	}

	return kb
}

func (kb *keyboard) pressed(code uint8) bool {
	return kb.down[code/8]&(1<<(code%8)) != 0
}

func (kb *keyboard) shiftFor(typ uint8, level int, state uint16) bool {
	up := level == 1

	switch typ {
	case xkbTypeAlpha:
		return up != (state&proto.ModMaskLock != 0)
	case xkbTypeKeypad:
		_, _, vmods := kb.modmap()
		return up != (state&uint16(vmods[xkbNumLock]) != 0)
	}

	return up
}

func (kb *keyboard) find(sym proto.Keysym, state uint16) (code uint8, shift, found bool) {
	held := state&proto.ModMaskShift != 0

	for c := minKeycode; c <= maxKeycode; c++ {
		key := kb.xkbKey(c)
		if key.groups == 0 {
			continue
		}

		g := min(int(kb.effectiveGroup()), key.groups-1)

		for level, v := range key.syms[g*key.width:][:key.width] {
			if v != sym {
				continue
			}

			want := held
			if key.types[g] != xkbTypeOne {
				want = kb.shiftFor(key.types[g], level, state)
			}

			if want == held {
				return uint8(c), want, true
			}

			if !found {
				code, shift, found = uint8(c), want, true
			}
		}
	}

	return code, shift, found
}

func (s *Server) spareKey(sym proto.Keysym) (uint8, bool) {
	kb := &s.keys
	code := 0

	for c := maxKeycode; c >= minKeycode && code == 0; c-- {
		if !slices.ContainsFunc(kb.row(c), func(v proto.Keysym) bool { return v != 0 }) && !kb.isModifier(uint8(c)) && !kb.pressed(uint8(c)) {
			code = c
		}
	}

	if code == 0 {
		i := slices.IndexFunc(kb.spare, func(c uint8) bool { return !kb.pressed(c) })
		if i < 0 {
			return 0, false
		}

		code = int(kb.spare[i])
		kb.spare = slices.Delete(kb.spare, i, i+1)
	}

	row := kb.row(code)
	clear(row)
	row[0], row[1] = sym, sym
	kb.spare = append(slices.DeleteFunc(kb.spare, func(c uint8) bool { return int(c) == code }), uint8(code))
	s.mappingNotify(proto.MappingKeyboard, proto.Keycode(code), 1)

	return uint8(code), true
}

func (s *Server) KeySym(sym uint32, down bool) {
	s.locked("KeySym", func() { s.keySym(sym, down) })
}

func (s *Server) keySym(sym uint32, down bool) {
	if s.closed || sym == 0 {
		return
	}

	kb := &s.keys
	key := func(code uint8, down bool) { s.enqueue(input{kind: inputKey, detail: code, down: down}) }

	defer func() {
		s.settle()
		s.refreshCursor()
	}()

	if !down {
		code, held := kb.symDown[proto.Keysym(sym)]

		if !held {
			for other, c := range kb.symDown {
				if slices.Contains(kb.row(int(c)), proto.Keysym(sym)) {
					sym, code, held = uint32(other), c, true
					break
				}
			}
		}

		if held {
			delete(kb.symDown, proto.Keysym(sym))
			key(code, false)
		}

		return
	}

	state := s.state()
	code, shift, found := kb.find(proto.Keysym(sym), state)

	var shifts []uint8

	for _, c := range kb.modifiers[0] {
		if kb.pressed(uint8(c)) {
			shifts = append(shifts, uint8(c))
		}
	}

	if found && shift && len(shifts) == 0 && len(kb.modifiers[0]) == 0 {
		found = false
	}

	if found && !shift && state&proto.ModMaskShift != 0 && len(shifts) == 0 {
		found = false
	}

	if !found {
		if code, found = s.spareKey(proto.Keysym(sym)); !found {
			return
		}

		shift = len(shifts) > 0
	}

	if kb.symDown == nil {
		kb.symDown = map[proto.Keysym]uint8{}
	}

	kb.symDown[proto.Keysym(sym)] = code

	switch {
	case shift && len(shifts) == 0:
		fake := uint8(kb.modifiers[0][0])
		key(fake, true)
		key(code, true)
		key(fake, false)
	case !shift && len(shifts) > 0:
		for _, c := range shifts {
			key(c, false)
		}

		key(code, true)

		for _, c := range shifts {
			key(c, true)
		}
	default:
		key(code, true)
	}
}

func (s *Server) mappingNotify(request uint8, first proto.Keycode, count uint8) {
	var changed uint16

	switch request {
	case proto.MappingKeyboard:
		changed = proto.XkbMapPartKeySyms
	case proto.MappingModifier:
		changed = proto.XkbMapPartModifierMap
	}

	if changed != 0 {
		s.xkbMapNotify(changed, first, count)
	}

	for _, o := range s.clients {
		if o == nil || changed != 0 && o.xkb && o.xkbMasks[proto.XkbSubMapNotify]&uint32(changed) == 0 {
			continue
		}

		o.send(&proto.MappingNotifyEvent{Request: request, FirstKeycode: first, Count: count})
	}
}

func (c *client) GetKeyboardMapping(q *proto.GetKeyboardMappingRequest) (*proto.GetKeyboardMappingReply, error) {
	kb := &c.s.keys

	if q.FirstKeycode < minKeycode {
		return nil, bad(proto.BadValue, uint32(q.FirstKeycode))
	}

	if int(q.FirstKeycode)+int(q.Count) > maxKeycode+1 {
		return nil, bad(proto.BadValue, uint32(q.Count))
	}

	from := int(q.FirstKeycode-minKeycode) * kb.width

	return &proto.GetKeyboardMappingReply{KeysymsPerKeycode: uint8(kb.width), Keysyms: slices.Clone(kb.syms[from : from+int(q.Count)*kb.width])}, nil
}

func (c *client) ChangeKeyboardMapping(q *proto.ChangeKeyboardMappingRequest) error {
	kb := &c.s.keys

	if q.FirstKeycode < minKeycode {
		return bad(proto.BadValue, uint32(q.FirstKeycode))
	}

	if int(q.FirstKeycode)+int(q.KeycodeCount) > maxKeycode+1 || q.KeysymsPerKeycode == 0 {
		return bad(proto.BadValue, uint32(q.KeycodeCount))
	}

	per := int(q.KeysymsPerKeycode)

	if per > kb.width {
		syms := make([]proto.Keysym, keycodes*per)
		for i := range keycodes {
			copy(syms[i*per:], kb.syms[i*kb.width:(i+1)*kb.width])
		}

		kb.width, kb.syms = per, syms
	}

	kb.spare = slices.DeleteFunc(kb.spare, func(c uint8) bool {
		return int(c) >= int(q.FirstKeycode) && int(c) < int(q.FirstKeycode)+int(q.KeycodeCount)
	})

	for i := range int(q.KeycodeCount) {
		row := kb.syms[(int(q.FirstKeycode-minKeycode)+i)*kb.width:][:kb.width]
		clear(row)
		copy(row, q.Keysyms[i*per:(i+1)*per])
	}

	c.s.mappingNotify(proto.MappingKeyboard, q.FirstKeycode, q.KeycodeCount)

	return nil
}

func (c *client) GetModifierMapping(q *proto.GetModifierMappingRequest) (*proto.GetModifierMappingReply, error) {
	kb := &c.s.keys

	per := 0
	for _, keys := range kb.modifiers {
		per = max(per, len(keys))
	}

	reply := &proto.GetModifierMappingReply{KeycodesPerModifier: uint8(per), Keycodes: make([]proto.Keycode, 8*per)}
	for i, keys := range kb.modifiers {
		copy(reply.Keycodes[i*per:], keys)
	}

	return reply, nil
}

func (c *client) SetModifierMapping(q *proto.SetModifierMappingRequest) (*proto.SetModifierMappingReply, error) {
	kb := &c.s.keys
	per := int(q.KeycodesPerModifier)

	pressed := func(code proto.Keycode) bool { return kb.down[code/8]&(1<<(code%8)) != 0 }

	for _, keys := range kb.modifiers {
		if slices.ContainsFunc(keys, pressed) {
			return &proto.SetModifierMappingReply{Status: proto.MappingStatusBusy}, nil
		}
	}

	modifiers := make([][]proto.Keycode, 8)

	for i := range 8 {
		for _, code := range q.Keycodes[i*per : (i+1)*per] {
			if code == 0 {
				continue
			}

			if code < minKeycode {
				return nil, bad(proto.BadValue, uint32(code))
			}

			for _, keys := range modifiers {
				if slices.Contains(keys, code) {
					return nil, bad(proto.BadValue, uint32(code))
				}
			}

			if pressed(code) {
				return &proto.SetModifierMappingReply{Status: proto.MappingStatusBusy}, nil
			}

			modifiers[i] = append(modifiers[i], code)
		}
	}

	kb.modifiers = modifiers
	c.s.mappingNotify(proto.MappingModifier, 0, 0)

	return &proto.SetModifierMappingReply{Status: proto.MappingStatusSuccess}, nil
}

func (c *client) GetPointerMapping(q *proto.GetPointerMappingRequest) (*proto.GetPointerMappingReply, error) {
	return &proto.GetPointerMappingReply{Map: slices.Clone(c.s.mouse.buttons)}, nil
}

func (c *client) SetPointerMapping(q *proto.SetPointerMappingRequest) (*proto.SetPointerMappingReply, error) {
	if len(q.Map) != len(c.s.mouse.buttons) {
		return nil, bad(proto.BadValue, uint32(len(q.Map)))
	}

	for i, b := range q.Map {
		if b != 0 && slices.Contains(q.Map[:i], b) {
			return nil, bad(proto.BadValue, uint32(b))
		}
	}

	for i, b := range q.Map {
		if b != c.s.mouse.buttons[i] && c.s.in.pressed[i+1] {
			return &proto.SetPointerMappingReply{Status: proto.MappingStatusBusy}, nil
		}
	}

	c.s.mouse.buttons = slices.Clone(q.Map)
	c.s.mappingNotify(proto.MappingPointer, 0, 0)

	return &proto.SetPointerMappingReply{Status: proto.MappingStatusSuccess}, nil
}

func (c *client) GetKeyboardControl(q *proto.GetKeyboardControlRequest) (*proto.GetKeyboardControlReply, error) {
	reply := c.s.keys.control
	reply.LedMask = c.s.keys.leds()

	return &reply, nil
}

func (c *client) ChangeKeyboardControl(q *proto.ChangeKeyboardControlRequest) error {
	control := &c.s.keys.control
	mask := q.ValueMask

	percent := func(bit uint32, v int32, standard uint8) (uint8, error) {
		switch {
		case mask&bit == 0:
			return 0, nil
		case v == -1:
			return standard, nil
		case v < 0 || v > 100:
			return 0, bad(proto.BadValue, uint32(v))
		}

		return uint8(v), nil
	}

	click, err := percent(proto.KBKeyClickPercent, q.KeyClickPercent, 0)
	if err != nil {
		return err
	}

	bell, err := percent(proto.KBBellPercent, q.BellPercent, 50)
	if err != nil {
		return err
	}

	if mask&proto.KBBellPitch != 0 && (q.BellPitch < -1 || q.BellPitch > 0xffff) {
		return bad(proto.BadValue, uint32(q.BellPitch))
	}

	if mask&proto.KBBellDuration != 0 && (q.BellDuration < -1 || q.BellDuration > 0xffff) {
		return bad(proto.BadValue, uint32(q.BellDuration))
	}

	if mask&proto.KBLed != 0 && (q.Led < 1 || q.Led > 32) {
		return bad(proto.BadValue, q.Led)
	}

	if mask&proto.KBLedMode != 0 && q.LedMode > proto.LedModeOn {
		return bad(proto.BadValue, q.LedMode)
	}

	if mask&proto.KBKey != 0 && (q.Key < minKeycode || q.Key > maxKeycode) {
		return bad(proto.BadValue, uint32(q.Key))
	}

	if mask&proto.KBAutoRepeatMode != 0 && q.AutoRepeatMode > proto.AutoRepeatModeDefault {
		return bad(proto.BadValue, q.AutoRepeatMode)
	}

	if mask&proto.KBLed != 0 && mask&proto.KBLedMode == 0 || mask&proto.KBKey != 0 && mask&proto.KBAutoRepeatMode == 0 {
		return bad(proto.BadMatch, 0)
	}

	if mask&proto.KBKeyClickPercent != 0 {
		control.KeyClickPercent = click
	}

	if mask&proto.KBBellPercent != 0 {
		control.BellPercent = bell
	}

	if mask&proto.KBBellPitch != 0 {
		control.BellPitch = uint16(q.BellPitch)
		if q.BellPitch == -1 {
			control.BellPitch = 400
		}
	}

	if mask&proto.KBBellDuration != 0 {
		control.BellDuration = uint16(q.BellDuration)
		if q.BellDuration == -1 {
			control.BellDuration = 100
		}
	}

	if mask&proto.KBLedMode != 0 {
		before := c.s.keys.leds()
		defer c.s.ledsChanged(before)

		leds := ^uint32(0)
		if mask&proto.KBLed != 0 {
			leds = 1 << (q.Led - 1)
		}

		if q.LedMode == proto.LedModeOn {
			control.LedMask |= leds
		} else {
			control.LedMask &^= leds
		}
	}

	if mask&proto.KBAutoRepeatMode != 0 {
		on := q.AutoRepeatMode != proto.AutoRepeatModeOff
		old := *c.s.keys.xkbControls()

		switch {
		case mask&proto.KBKey == 0:
			control.GlobalAutoRepeat = proto.AutoRepeatModeOff
			if on {
				control.GlobalAutoRepeat = proto.AutoRepeatModeOn
			}
		case on:
			control.AutoRepeats[q.Key/8] |= 1 << (q.Key % 8)
		default:
			control.AutoRepeats[q.Key/8] &^= 1 << (q.Key % 8)
		}

		c.s.xkbControlsNotify(&old, proto.OpChangeKeyboardControl, 0)
	}

	return nil
}

func (c *client) GetPointerControl(q *proto.GetPointerControlRequest) (*proto.GetPointerControlReply, error) {
	m := &c.s.mouse

	return &proto.GetPointerControlReply{AccelerationNumerator: uint16(m.numerator), AccelerationDenominator: uint16(m.denominator), Threshold: uint16(m.threshold)}, nil
}

func (c *client) ChangePointerControl(q *proto.ChangePointerControlRequest) error {
	m := &c.s.mouse

	if q.DoAcceleration {
		switch {
		case q.AccelerationDenominator == 0 || q.AccelerationDenominator < -1:
			return bad(proto.BadValue, uint32(q.AccelerationDenominator))
		case q.AccelerationNumerator < -1:
			return bad(proto.BadValue, uint32(q.AccelerationNumerator))
		}
	}

	if q.DoThreshold && q.Threshold < -1 {
		return bad(proto.BadValue, uint32(q.Threshold))
	}

	if q.DoAcceleration {
		m.numerator, m.denominator = q.AccelerationNumerator, q.AccelerationDenominator

		if q.AccelerationNumerator == -1 {
			m.numerator = 2
		}

		if q.AccelerationDenominator == -1 {
			m.denominator = 1
		}
	}

	if q.DoThreshold {
		m.threshold = q.Threshold
		if q.Threshold == -1 {
			m.threshold = 4
		}
	}

	return nil
}

func (c *client) QueryKeymap(q *proto.QueryKeymapRequest) (*proto.QueryKeymapReply, error) {
	return &proto.QueryKeymapReply{Keys: c.s.keys.down}, nil
}

func (c *client) GetMotionEvents(q *proto.GetMotionEventsRequest) (*proto.GetMotionEventsReply, error) {
	if _, err := c.s.window(q.Window); err != nil {
		return nil, err
	}

	c.s.in.hint = nil

	return &proto.GetMotionEventsReply{}, nil
}

func (c *client) Bell(q *proto.BellRequest) error {
	if q.Percent < -100 || q.Percent > 100 {
		return bad(proto.BadValue, uint32(q.Percent))
	}

	c.s.ring()

	return nil
}
