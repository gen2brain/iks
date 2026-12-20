package iks

import (
	"fmt"
	"math/bits"
	"slices"
	"unicode"

	"github.com/gen2brain/iks/internal/proto"
)

const (
	xkbTypeOne = iota
	xkbTypeTwo
	xkbTypeAlpha
	xkbTypeKeypad
	xkbTypes
)

const (
	xkbNumLock = iota
	xkbAlt
	xkbLevelThree
	xkbMeta
	xkbSuper
	xkbHyper
	xkbScrollLock
	xkbVmods
)

const (
	xkbEvents       = 12
	xkbIndicators   = 3
	xkbBoolControls = 1<<13 - 1
	xkbPerClient    = proto.XkbPerClientFlagDetectableAutoRepeat | proto.XkbPerClientFlagGrabsUseXKBState |
		proto.XkbPerClientFlagAutoResetControls | proto.XkbPerClientFlagLookupStateWhenGrabbed |
		proto.XkbPerClientFlagSendEventUsesXKBState
)

const (
	symNumLock    = 0xff7f
	symScrollLock = 0xff14
	symCapsLock   = 0xffe5
	symShiftLock  = 0xffe6
	symModeSwitch = 0xff7e
	symLevelThree = 0xfe03
)

var xkbTypeNames = [xkbTypes]string{"ONE_LEVEL", "TWO_LEVEL", "ALPHABETIC", "KEYPAD"}

var xkbLevelNames = [xkbTypes][]string{{"Any"}, {"Base", "Shift"}, {"Base", "Caps"}, {"Base", "Number"}}

var xkbVmodNames = [xkbVmods]string{"NumLock", "Alt", "LevelThree", "Meta", "Super", "Hyper", "ScrollLock"}

var xkbIndicatorNames = [xkbIndicators]string{"Caps Lock", "Num Lock", "Scroll Lock"}

var xkbEventDetails = [xkbEvents]uint32{0x7, 0xff, 0x3fff, 0xf8001fff, 0xffffffff, 0xffffffff, 0x3fff, 0xff, 0xff, 0xff, 0x7f, 0x1f}

type xkbKey struct {
	groups int
	width  int
	types  [4]uint8
	syms   []proto.Keysym
}

func vmodOf(sym proto.Keysym) int {
	switch sym {
	case symNumLock:
		return xkbNumLock
	case 0xffe9, 0xffea:
		return xkbAlt
	case symLevelThree, symModeSwitch:
		return xkbLevelThree
	case 0xffe7, 0xffe8:
		return xkbMeta
	case 0xffeb, 0xffec:
		return xkbSuper
	case 0xffed, 0xffee:
		return xkbHyper
	case symScrollLock:
		return xkbScrollLock
	}

	return -1
}

func caseOf(sym proto.Keysym) (lower, upper proto.Keysym) {
	r := rune(sym)
	base := proto.Keysym(0)

	switch {
	case sym >= 0x01000100 && sym <= 0x0110ffff:
		r, base = rune(sym-0x01000000), 0x01000000
	case sym > 0xff || sym == 0xd7 || sym == 0xdf || sym == 0xf7 || sym == 0xff:
		return sym, sym
	}

	low, up := unicode.ToLower(r), unicode.ToUpper(r)
	if base == 0 && (low > 0xff || up > 0xff) {
		return sym, sym
	}

	return base + proto.Keysym(low), base + proto.Keysym(up)
}

func keypadSym(sym proto.Keysym) bool {
	return sym >= 0xff80 && sym <= 0xffbd || sym >= 0x11000000 && sym <= 0x1100ffff
}

func xkbGroup(a, b proto.Keysym) (uint8, []proto.Keysym) {
	lower, upper := caseOf(a)

	switch {
	case b == 0 && lower != upper:
		return xkbTypeAlpha, []proto.Keysym{lower, upper}
	case b == 0:
		return xkbTypeOne, []proto.Keysym{a}
	case lower != upper && a == lower && b == upper:
		return xkbTypeAlpha, []proto.Keysym{a, b}
	case keypadSym(a) || keypadSym(b):
		return xkbTypeKeypad, []proto.Keysym{a, b}
	}

	return xkbTypeTwo, []proto.Keysym{a, b}
}

func (kb *keyboard) row(code int) []proto.Keysym {
	return kb.syms[(code-minKeycode)*kb.width:][:kb.width]
}

func (kb *keyboard) xkbKey(code int) xkbKey {
	var core [4]proto.Keysym
	copy(core[:], kb.row(code))

	var key xkbKey
	var levels [2][]proto.Keysym

	switch {
	case core[2] != 0 || core[3] != 0:
		key.groups = 2
	case core[0] != 0 || core[1] != 0:
		key.groups = 1
	}

	for g := range key.groups {
		key.types[g], levels[g] = xkbGroup(core[g*2], core[g*2+1])
		key.width = max(key.width, len(levels[g]))
	}

	key.syms = make([]proto.Keysym, key.groups*key.width)
	for g := range key.groups {
		copy(key.syms[g*key.width:], levels[g])
	}

	return key
}

func (kb *keyboard) groups() int {
	if kb.width < 3 {
		return 1
	}

	for code := minKeycode; code <= maxKeycode; code++ {
		if row := kb.row(code); row[2] != 0 || kb.width > 3 && row[3] != 0 {
			return 2
		}
	}

	return 1
}

func (kb *keyboard) modmap() (real [keycodes]uint8, virtual [keycodes]uint16, vmods [xkbVmods]uint8) {
	for i, keys := range kb.modifiers {
		for _, code := range keys {
			at := int(code) - minKeycode
			real[at] |= 1 << i

			if v := vmodOf(kb.row(int(code))[0]); v >= 0 {
				virtual[at] |= 1 << v
				vmods[v] |= 1 << i
			}
		}
	}

	return real, virtual, vmods
}

func (kb *keyboard) lockMods(code uint8) uint8 {
	if code < minKeycode {
		return 0
	}

	switch kb.row(int(code))[0] {
	case symCapsLock, symShiftLock, symNumLock, symScrollLock:
	default:
		return 0
	}

	var mods uint8

	for i, keys := range kb.modifiers {
		for _, k := range keys {
			if uint8(k) == code {
				mods |= 1 << i
			}
		}
	}

	return mods
}

func (kb *keyboard) isModifier(code uint8) bool {
	for _, keys := range kb.modifiers {
		for _, k := range keys {
			if uint8(k) == code {
				return true
			}
		}
	}

	return false
}

func (kb *keyboard) effectiveGroup() uint8 {
	return uint8((int(kb.lockedGroup) + int(kb.latchedGroup)) % kb.groups())
}

func (kb *keyboard) indicators() uint32 {
	return kb.indicatorsFor(kb.locked)
}

func (kb *keyboard) leds() uint32 {
	return kb.control.LedMask | kb.indicators()
}

func (s *Server) ledsChanged(before uint32) {
	now := s.keys.leds()
	if now == before {
		return
	}

	note := &proto.XkbIndicatorStateNotifyEvent{Time: s.now(), DeviceID: xiKeyboard, State: now, StateChanged: now ^ before}
	for _, c := range s.xkbSelected(proto.XkbSubIndicatorStateNotify, now^before) {
		c.send(note)
	}
}

func (kb *keyboard) indicatorsFor(locked uint8) uint32 {
	_, _, vmods := kb.modmap()

	var state uint32

	for i, mods := range [xkbIndicators]uint8{proto.ModMaskLock, vmods[xkbNumLock], vmods[xkbScrollLock]} {
		if locked&mods != 0 {
			state |= 1 << i
		}
	}

	return state
}

func (kb *keyboard) indicatorMap(i int) proto.XkbIndicatorMap {
	_, _, vmods := kb.modmap()

	m := proto.XkbIndicatorMap{WhichMods: proto.XkbIMModsWhichUseLocked}

	switch i {
	case 0:
		m.Mods, m.RealMods = proto.ModMaskLock, proto.ModMaskLock
	case 1:
		m.Mods, m.Vmods = vmods[xkbNumLock], 1<<xkbNumLock
	case 2:
		m.Mods, m.Vmods = vmods[xkbScrollLock], 1<<xkbScrollLock
	}

	return m
}

type xkbState struct {
	base, latched, locked uint8
	group, lockedGroup    uint8
	latchedGroup          uint8
	buttons               uint16
}

func (s *Server) xkbState() xkbState {
	kb := &s.keys

	return xkbState{
		base: uint8(s.baseModifiers()), latched: kb.latched, locked: kb.locked,
		group: kb.effectiveGroup(), lockedGroup: kb.lockedGroup, latchedGroup: kb.latchedGroup, buttons: s.in.buttons,
	}
}

func (st xkbState) mods() uint8 {
	return st.base | st.latched | st.locked
}

func (st xkbState) compat() uint8 {
	return st.mods()
}

func (st xkbState) changed(old xkbState) uint16 {
	var changed uint16

	set := func(differs bool, bits uint16) {
		if differs {
			changed |= bits
		}
	}

	set(st.mods() != old.mods(), proto.XkbStatePartModifierState|proto.XkbStatePartCompatState|proto.XkbStatePartGrabMods|
		proto.XkbStatePartCompatGrabMods|proto.XkbStatePartLookupMods|proto.XkbStatePartCompatLookupMods)
	set(st.base != old.base, proto.XkbStatePartModifierBase)
	set(st.latched != old.latched, proto.XkbStatePartModifierLatch)
	set(st.locked != old.locked, proto.XkbStatePartModifierLock)
	set(st.group != old.group, proto.XkbStatePartGroupState)
	set(st.latchedGroup != old.latchedGroup, proto.XkbStatePartGroupLatch)
	set(st.lockedGroup != old.lockedGroup, proto.XkbStatePartGroupLock)
	set(st.buttons != old.buttons, proto.XkbStatePartPointerButtons)

	return changed
}

func (s *Server) xkbSelected(kind int, detail uint32) []*client {
	var out []*client

	for _, c := range s.clients {
		if c != nil && c.xkb && c.xkbMasks[kind]&detail != 0 {
			out = append(out, c)
		}
	}

	return out
}

func (s *Server) xkbStateNotify(old xkbState, keycode uint8, eventType, major, minor uint8) {
	st := s.xkbState()
	changed := st.changed(old)

	if changed == 0 {
		return
	}

	ev := &proto.XkbStateNotifyEvent{
		Time: s.now(), DeviceID: xiKeyboard, Mods: st.mods(), BaseMods: st.base, LatchedMods: st.latched, LockedMods: st.locked,
		Group: st.group, LatchedGroup: int16(st.latchedGroup), LockedGroup: st.lockedGroup,
		CompatState: st.compat(), GrabMods: st.mods(), CompatGrabMods: st.compat(), LookupMods: st.mods(), CompatLoockupMods: st.compat(),
		PtrBtnState: st.buttons, Changed: changed, Keycode: proto.Keycode(keycode), EventType: eventType,
		RequestMajor: major, RequestMinor: minor,
	}

	for _, c := range s.xkbSelected(proto.XkbSubStateNotify, uint32(changed)) {
		c.send(ev)
	}

	s.ledsChanged(s.keys.control.LedMask | s.keys.indicatorsFor(old.locked))
}

func (s *Server) xkbKeyState(code uint8, down, repeat bool) {
	kb := &s.keys

	if !down || repeat {
		return
	}

	if mods := kb.lockMods(code); mods != 0 {
		kb.locked ^= mods
		return
	}

	if !kb.isModifier(code) {
		kb.latched, kb.latchedGroup = 0, 0
	}
}

func (s *Server) xkbMapNotify(changed uint16, first proto.Keycode, count uint8) {
	ev := &proto.XkbMapNotifyEvent{Time: s.now(), DeviceID: xiKeyboard, Changed: changed, MinKeyCode: minKeycode, MaxKeyCode: maxKeycode}

	if changed&proto.XkbMapPartKeySyms != 0 {
		ev.FirstKeySym, ev.NKeySyms = first, count
		ev.FirstKeyAct, ev.NKeyActs = first, count
	}

	if changed&proto.XkbMapPartModifierMap != 0 {
		ev.FirstModMapKey, ev.NModMapKeys = minKeycode, keycodes
		ev.FirstVModMapKey, ev.NVModMapKeys = minKeycode, keycodes
		ev.FirstKeyAct, ev.NKeyActs = minKeycode, keycodes
		ev.VirtualMods = 1<<xkbVmods - 1
	}

	for _, c := range s.xkbSelected(proto.XkbSubMapNotify, uint32(changed)) {
		c.send(ev)
	}
}

func (c *client) xkbDevice(spec proto.XkbDeviceSpec) error {
	if !c.xkb {
		return bad(proto.BadAccess, 0)
	}

	if spec != proto.XkbIDUseCoreKbd && spec != xiKeyboard {
		return bad(proto.XkbBadKeyboard, proto.XkbErrorBadDevice<<24|uint32(spec))
	}

	return nil
}

func (c *client) XkbUseExtension(q *proto.XkbUseExtensionRequest) (*proto.XkbUseExtensionReply, error) {
	supported := q.WantedMajor == 1
	if supported {
		c.xkb = true
	}

	return &proto.XkbUseExtensionReply{Supported: supported, ServerMajor: 1, ServerMinor: 0}, nil
}

func (c *client) XkbSelectEvents(q *proto.XkbSelectEventsRequest) error {
	if err := c.xkbDevice(q.DeviceSpec); err != nil {
		return err
	}

	if q.AffectWhich>>xkbEvents != 0 {
		return bad(proto.BadValue, uint32(q.AffectWhich))
	}

	if q.Clear&q.SelectAll != 0 {
		return bad(proto.BadMatch, uint32(q.Clear&q.SelectAll))
	}

	details := [xkbEvents][2]uint32{
		{uint32(q.AffectNewKeyboard), uint32(q.NewKeyboardDetails)}, {uint32(q.AffectMap), uint32(q.Map)},
		{uint32(q.AffectState), uint32(q.StateDetails)}, {q.AffectCtrls, q.CtrlDetails},
		{q.AffectIndicatorState, q.IndicatorStateDetails}, {q.AffectIndicatorMap, q.IndicatorMapDetails},
		{uint32(q.AffectNames), uint32(q.NamesDetails)}, {uint32(q.AffectCompat), uint32(q.CompatDetails)},
		{uint32(q.AffectBell), uint32(q.BellDetails)}, {uint32(q.AffectMsgDetails), uint32(q.MsgDetails)},
		{uint32(q.AffectAccessX), uint32(q.AccessXDetails)}, {uint32(q.AffectExtDev), uint32(q.ExtdevDetails)},
	}

	masks := c.xkbMasks

	for kind := range xkbEvents {
		bit := uint16(1) << kind

		switch {
		case q.AffectWhich&bit == 0:
		case q.Clear&bit != 0:
			masks[kind] = 0
		case q.SelectAll&bit != 0:
			masks[kind] = xkbEventDetails[kind]
		default:
			affect, value := details[kind][0], details[kind][1]

			if affect&^xkbEventDetails[kind] != 0 {
				return bad(proto.BadValue, affect)
			}

			if value&^affect != 0 {
				return bad(proto.BadMatch, value)
			}

			masks[kind] = masks[kind]&^affect | value
		}
	}

	c.xkbMasks = masks

	return nil
}

func (c *client) XkbBell(q *proto.XkbBellRequest) error {
	if err := c.xkbDevice(q.DeviceSpec); err != nil {
		return err
	}

	s := c.s

	if q.Percent < -100 || q.Percent > 100 {
		return bad(proto.BadValue, uint32(q.Percent))
	}

	if q.Name != 0 {
		if err := s.atom(q.Name); err != nil {
			return err
		}
	}

	if q.Window != 0 {
		if _, err := s.window(q.Window); err != nil {
			return err
		}
	}

	if q.ForceSound && q.EventOnly {
		return bad(proto.BadMatch, 0)
	}

	control := &s.keys.control
	percent, pitch, duration := int(control.BellPercent), control.BellPitch, control.BellDuration

	if q.Percent >= 0 {
		percent += (100 - percent) * int(q.Percent) / 100
	} else {
		percent += percent * int(q.Percent) / 100
	}

	if q.Pitch > 0 {
		pitch = uint16(q.Pitch)
	}

	if q.Duration > 0 {
		duration = uint16(q.Duration)
	}

	audible := s.keys.xkb.EnabledControls&proto.XkbBoolCtrlAudibleBellMask != 0

	if !q.EventOnly && (audible || q.ForceSound) {
		s.ring()
	}

	if q.ForceSound {
		return nil
	}

	ev := &proto.XkbBellNotifyEvent{
		Time: s.now(), DeviceID: xiKeyboard, BellClass: proto.XkbBellClassResultKbdFeedbackClass, Percent: uint8(percent),
		Pitch: pitch, Duration: duration, Name: q.Name, Window: q.Window, EventOnly: q.EventOnly,
	}

	for _, o := range s.xkbSelected(proto.XkbSubBellNotify, 1) {
		o.send(ev)
	}

	return nil
}

func (c *client) XkbGetState(q *proto.XkbGetStateRequest) (*proto.XkbGetStateReply, error) {
	if err := c.xkbDevice(q.DeviceSpec); err != nil {
		return nil, err
	}

	st := c.s.xkbState()

	return &proto.XkbGetStateReply{
		DeviceID: xiKeyboard, Mods: st.mods(), BaseMods: st.base, LatchedMods: st.latched, LockedMods: st.locked,
		Group: st.group, LockedGroup: st.lockedGroup, LatchedGroup: int16(st.latchedGroup),
		CompatState: st.compat(), GrabMods: st.mods(), CompatGrabMods: st.compat(), LookupMods: st.mods(), CompatLookupMods: st.compat(),
		PtrBtnState: st.buttons,
	}, nil
}

func (c *client) XkbLatchLockState(q *proto.XkbLatchLockStateRequest) error {
	if err := c.xkbDevice(q.DeviceSpec); err != nil {
		return err
	}

	if q.LatchGroup && q.GroupLatch > 3 {
		return bad(proto.BadValue, uint32(q.GroupLatch))
	}

	if q.LockGroup && q.GroupLock > 3 {
		return bad(proto.BadValue, uint32(q.GroupLock))
	}

	kb := &c.s.keys
	old := c.s.xkbState()

	kb.locked = kb.locked&^q.AffectModLocks | q.ModLocks&q.AffectModLocks
	kb.latched = kb.latched&^q.AffectModLatches | q.ModLatches&q.AffectModLatches

	if q.LockGroup {
		kb.lockedGroup = q.GroupLock
	}

	if q.LatchGroup {
		kb.latchedGroup = uint8(q.GroupLatch)
	}

	c.s.xkbStateNotify(old, 0, 0, proto.XkbMajorOpcode, proto.XkbOpLatchLockState)

	return nil
}

func (kb *keyboard) xkbControls() *proto.XkbGetControlsReply {
	reply := kb.xkb
	reply.DeviceID = xiKeyboard
	reply.NumGroups = uint8(kb.groups())
	reply.PerKeyRepeat = kb.control.AutoRepeats
	reply.EnabledControls &^= proto.XkbBoolCtrlRepeatKeys

	if kb.control.GlobalAutoRepeat == proto.AutoRepeatModeOn {
		reply.EnabledControls |= proto.XkbBoolCtrlRepeatKeys
	}

	return &reply
}

func (c *client) XkbGetControls(q *proto.XkbGetControlsRequest) (*proto.XkbGetControlsReply, error) {
	if err := c.xkbDevice(q.DeviceSpec); err != nil {
		return nil, err
	}

	return c.s.keys.xkbControls(), nil
}

func (c *client) XkbSetControls(q *proto.XkbSetControlsRequest) error {
	if err := c.xkbDevice(q.DeviceSpec); err != nil {
		return err
	}

	kb := &c.s.keys
	old := *kb.xkbControls()
	next := old
	change := q.ChangeControls
	has := func(bit uint32) bool { return change&bit != 0 }

	if change&^(xkbBoolControls|proto.XkbControlGroupsWrap|proto.XkbControlInternalMods|proto.XkbControlIgnoreLockMods|
		proto.XkbControlPerKeyRepeat|proto.XkbControlControlsEnabled) != 0 {
		return bad(proto.BadValue, change)
	}

	if q.AffectInternalVirtualMods>>xkbVmods != 0 || q.AffectIgnoreLockVirtualMods>>xkbVmods != 0 {
		return bad(proto.BadValue, uint32(q.AffectInternalVirtualMods|q.AffectIgnoreLockVirtualMods))
	}

	_, _, vmods := kb.modmap()

	resolve := func(real uint8, virtual uint16) uint8 {
		for v := range xkbVmods {
			if virtual&(1<<v) != 0 {
				real |= vmods[v]
			}
		}

		return real
	}

	if has(proto.XkbControlInternalMods) {
		next.InternalModsRealMods = next.InternalModsRealMods&^q.AffectInternalRealMods | q.InternalRealMods&q.AffectInternalRealMods
		next.InternalModsVmods = next.InternalModsVmods&^q.AffectInternalVirtualMods | q.InternalVirtualMods&q.AffectInternalVirtualMods
		next.InternalModsMask = resolve(next.InternalModsRealMods, next.InternalModsVmods)
	}

	if has(proto.XkbControlIgnoreLockMods) {
		next.IgnoreLockModsRealMods = next.IgnoreLockModsRealMods&^q.AffectIgnoreLockRealMods | q.IgnoreLockRealMods&q.AffectIgnoreLockRealMods
		next.IgnoreLockModsVmods = next.IgnoreLockModsVmods&^q.AffectIgnoreLockVirtualMods | q.IgnoreLockVirtualMods&q.AffectIgnoreLockVirtualMods
		next.IgnoreLockModsMask = resolve(next.IgnoreLockModsRealMods, next.IgnoreLockModsVmods)
	}

	if has(proto.XkbControlControlsEnabled) {
		if q.AffectEnabledControls&^xkbBoolControls != 0 {
			return bad(proto.BadValue, q.AffectEnabledControls)
		}

		if q.EnabledControls&^q.AffectEnabledControls != 0 {
			return bad(proto.BadMatch, q.EnabledControls)
		}

		next.EnabledControls = next.EnabledControls&^q.AffectEnabledControls | q.EnabledControls
	}

	if has(proto.XkbBoolCtrlRepeatKeys) {
		if q.RepeatDelay == 0 || q.RepeatInterval == 0 {
			return bad(proto.BadValue, 0)
		}

		next.RepeatDelay, next.RepeatInterval = q.RepeatDelay, q.RepeatInterval
	}

	if has(proto.XkbBoolCtrlSlowKeys) {
		if q.SlowKeysDelay == 0 {
			return bad(proto.BadValue, 0)
		}

		next.SlowKeysDelay = q.SlowKeysDelay
	}

	if has(proto.XkbBoolCtrlBounceKeys) {
		if q.DebounceDelay == 0 {
			return bad(proto.BadValue, 0)
		}

		next.DebounceDelay = q.DebounceDelay
	}

	if has(proto.XkbBoolCtrlMouseKeys) {
		if q.MouseKeysDfltBtn > 5 {
			return bad(proto.BadValue, uint32(q.MouseKeysDfltBtn))
		}

		next.MouseKeysDfltBtn = q.MouseKeysDfltBtn
	}

	if has(proto.XkbBoolCtrlMouseKeysAccel) {
		if q.MouseKeysDelay == 0 || q.MouseKeysInterval == 0 || q.MouseKeysTimeToMax == 0 || q.MouseKeysMaxSpeed == 0 || q.MouseKeysCurve < -1000 {
			return bad(proto.BadValue, 0)
		}

		next.MouseKeysDelay, next.MouseKeysInterval = q.MouseKeysDelay, q.MouseKeysInterval
		next.MouseKeysTimeToMax, next.MouseKeysMaxSpeed, next.MouseKeysCurve = q.MouseKeysTimeToMax, q.MouseKeysMaxSpeed, q.MouseKeysCurve
	}

	if has(proto.XkbControlGroupsWrap) {
		mode := q.GroupsWrap & 0xc0
		if mode == 0xc0 || mode == proto.XkbGroupsWrapRedirectIntoRange && int(q.GroupsWrap&0xf) >= kb.groups() {
			return bad(proto.BadValue, uint32(q.GroupsWrap))
		}

		next.GroupsWrap = q.GroupsWrap
	}

	if has(proto.XkbBoolCtrlAccessXKeys) {
		next.AccessXOption = q.AccessXOptions
	}

	if has(proto.XkbBoolCtrlAccessXTimeoutMask) {
		if q.AccessXTimeout == 0 {
			return bad(proto.BadValue, 0)
		}

		next.AccessXTimeout = q.AccessXTimeout
		next.AccessXTimeoutMask, next.AccessXTimeoutValues = q.AccessXTimeoutMask, q.AccessXTimeoutValues
		next.AccessXTimeoutOptionsMask, next.AccessXTimeoutOptionsValues = q.AccessXTimeoutOptionsMask, q.AccessXTimeoutOptionsValues
	}

	if has(proto.XkbControlPerKeyRepeat) {
		next.PerKeyRepeat = q.PerKeyRepeat
	}

	kb.xkb = next
	kb.control.AutoRepeats = next.PerKeyRepeat
	kb.control.GlobalAutoRepeat = proto.AutoRepeatModeOff

	if next.EnabledControls&proto.XkbBoolCtrlRepeatKeys != 0 {
		kb.control.GlobalAutoRepeat = proto.AutoRepeatModeOn
	}

	c.s.xkbControlsNotify(&old, proto.XkbMajorOpcode, proto.XkbOpSetControls)

	return nil
}

func (s *Server) xkbControlsNotify(old *proto.XkbGetControlsReply, major, minor uint8) {
	now := s.keys.xkbControls()

	var changed uint32

	set := func(differs bool, bit uint32) {
		if differs {
			changed |= bit
		}
	}

	set(now.EnabledControls != old.EnabledControls, proto.XkbControlControlsEnabled)
	set(now.RepeatDelay != old.RepeatDelay || now.RepeatInterval != old.RepeatInterval, proto.XkbBoolCtrlRepeatKeys)
	set(now.SlowKeysDelay != old.SlowKeysDelay, proto.XkbBoolCtrlSlowKeys)
	set(now.DebounceDelay != old.DebounceDelay, proto.XkbBoolCtrlBounceKeys)
	set(now.MouseKeysDfltBtn != old.MouseKeysDfltBtn, proto.XkbBoolCtrlMouseKeys)
	set(now.MouseKeysDelay != old.MouseKeysDelay || now.MouseKeysInterval != old.MouseKeysInterval || now.MouseKeysTimeToMax != old.MouseKeysTimeToMax ||
		now.MouseKeysMaxSpeed != old.MouseKeysMaxSpeed || now.MouseKeysCurve != old.MouseKeysCurve, proto.XkbBoolCtrlMouseKeysAccel)
	set(now.AccessXOption != old.AccessXOption, proto.XkbBoolCtrlAccessXKeys)
	set(now.AccessXTimeout != old.AccessXTimeout || now.AccessXTimeoutMask != old.AccessXTimeoutMask || now.AccessXTimeoutValues != old.AccessXTimeoutValues ||
		now.AccessXTimeoutOptionsMask != old.AccessXTimeoutOptionsMask || now.AccessXTimeoutOptionsValues != old.AccessXTimeoutOptionsValues,
		proto.XkbBoolCtrlAccessXTimeoutMask)
	set(now.GroupsWrap != old.GroupsWrap, proto.XkbControlGroupsWrap)
	set(now.InternalModsMask != old.InternalModsMask || now.InternalModsRealMods != old.InternalModsRealMods || now.InternalModsVmods != old.InternalModsVmods,
		proto.XkbControlInternalMods)
	set(now.IgnoreLockModsMask != old.IgnoreLockModsMask || now.IgnoreLockModsRealMods != old.IgnoreLockModsRealMods ||
		now.IgnoreLockModsVmods != old.IgnoreLockModsVmods, proto.XkbControlIgnoreLockMods)
	set(now.PerKeyRepeat != old.PerKeyRepeat, proto.XkbControlPerKeyRepeat)

	if changed == 0 {
		return
	}

	ev := &proto.XkbControlsNotifyEvent{
		Time: s.now(), DeviceID: xiKeyboard, NumGroups: now.NumGroups, ChangedControls: changed, EnabledControls: now.EnabledControls,
		EnabledControlChanges: now.EnabledControls ^ old.EnabledControls, RequestMajor: major, RequestMinor: minor,
	}

	for _, c := range s.xkbSelected(proto.XkbSubControlsNotify, changed) {
		c.send(ev)
	}
}

func keyRange(first proto.Keycode, count uint8) (int, int, error) {
	if count == 0 {
		return 0, 0, nil
	}

	if first < minKeycode {
		return 0, 0, bad(proto.BadValue, uint32(first))
	}

	if int(first)+int(count) > maxKeycode+1 {
		return 0, 0, bad(proto.BadValue, uint32(count))
	}

	return int(first), int(count), nil
}

func (kb *keyboard) keyTypes() []proto.XkbKeyType {
	_, _, vmods := kb.modmap()
	num := vmods[xkbNumLock]

	types := []proto.XkbKeyType{
		{NumLevels: 1},
		{ModsMask: proto.ModMaskShift, ModsMods: proto.ModMaskShift, NumLevels: 2, Map: []proto.XkbKTMapEntry{
			{Active: true, ModsMask: proto.ModMaskShift, Level: 1, ModsMods: proto.ModMaskShift},
		}},
		{ModsMask: proto.ModMaskShift | proto.ModMaskLock, ModsMods: proto.ModMaskShift | proto.ModMaskLock, NumLevels: 2, Map: []proto.XkbKTMapEntry{
			{Active: true, ModsMask: proto.ModMaskShift, Level: 1, ModsMods: proto.ModMaskShift},
			{Active: true, ModsMask: proto.ModMaskLock, Level: 1, ModsMods: proto.ModMaskLock},
		}},
		{ModsMask: proto.ModMaskShift | num, ModsMods: proto.ModMaskShift, ModsVmods: 1 << xkbNumLock, NumLevels: 2, Map: []proto.XkbKTMapEntry{
			{Active: true, ModsMask: proto.ModMaskShift, Level: 1, ModsMods: proto.ModMaskShift},
			{Active: num != 0, ModsMask: num, Level: 1, ModsVmods: 1 << xkbNumLock},
		}},
	}

	for i := range types {
		types[i].NMapEntries = uint8(len(types[i].Map))
	}

	return types
}

func xkbInterprets() []proto.XkbSymInterpret {
	const none = 0xff

	list := make([]proto.XkbSymInterpret, 0, 5)

	for _, sym := range []proto.Keysym{symCapsLock, symShiftLock, symNumLock, symScrollLock} {
		list = append(list, proto.XkbSymInterpret{
			Sym: sym, Match: proto.XkbSymInterpretMatchAnyOfOrNone, VirtualMod: none,
			Action: proto.XkbSIAction{Type: proto.XkbSATypeLockMods, Data: [7]uint8{proto.XkbSAUseModMapMods}},
		})
	}

	return append(list, proto.XkbSymInterpret{
		Mods: 0xff, Match: proto.XkbSymInterpretMatchAnyOf, VirtualMod: none,
		Action: proto.XkbSIAction{Type: proto.XkbSATypeSetMods, Data: [7]uint8{proto.XkbSAUseModMapMods}},
	})
}

func (kb *keyboard) action(code int, mods uint8) proto.XkbAction {
	kind := uint8(proto.XkbSATypeSetMods)
	if kb.lockMods(uint8(code)) != 0 {
		kind = proto.XkbSATypeLockMods
	}

	return proto.XkbAction{kind, 0, mods, mods}
}

func (c *client) XkbGetMap(q *proto.XkbGetMapRequest) (*proto.XkbGetMapReply, error) {
	if err := c.xkbDevice(q.DeviceSpec); err != nil {
		return nil, err
	}

	if q.Full&q.Partial != 0 {
		return nil, bad(proto.BadMatch, uint32(q.Full&q.Partial))
	}

	if (q.Full|q.Partial)>>8 != 0 {
		return nil, bad(proto.BadValue, uint32(q.Full|q.Partial))
	}

	kb := &c.s.keys
	reply := &proto.XkbGetMapReply{DeviceID: xiKeyboard, MinKeyCode: minKeycode, MaxKeyCode: maxKeycode, Present: q.Full | q.Partial, TotalTypes: xkbTypes}
	real, virtual, vmods := kb.modmap()

	span := func(part uint16, first proto.Keycode, count uint8) (int, int, error) {
		switch {
		case q.Full&part != 0:
			return minKeycode, keycodes, nil
		case q.Partial&part != 0:
			return keyRange(first, count)
		}

		return 0, 0, nil
	}

	switch {
	case q.Full&proto.XkbMapPartKeyTypes != 0:
		reply.NTypes = xkbTypes
	case q.Partial&proto.XkbMapPartKeyTypes != 0:
		if int(q.FirstType)+int(q.NTypes) > xkbTypes {
			return nil, bad(proto.BadValue, uint32(q.NTypes))
		}

		reply.FirstType, reply.NTypes = q.FirstType, q.NTypes
	}

	reply.TypesRtrn = kb.keyTypes()[reply.FirstType:][:reply.NTypes]

	first, count, err := span(proto.XkbMapPartKeySyms, q.FirstKeySym, q.NKeySyms)
	if err != nil {
		return nil, err
	}

	reply.FirstKeySym, reply.NKeySyms = proto.Keycode(first), uint8(count)

	for code := first; code < first+count; code++ {
		key := kb.xkbKey(code)
		reply.SymsRtrn = append(reply.SymsRtrn, proto.XkbKeySymMap{KtIndex: key.types, GroupInfo: uint8(key.groups), Width: uint8(key.width), Syms: key.syms})
		reply.TotalSyms += uint16(len(key.syms))
	}

	if first, count, err = span(proto.XkbMapPartKeyActions, q.FirstKeyAction, q.NKeyActions); err != nil {
		return nil, err
	}

	reply.FirstKeyAction, reply.NKeyActions = proto.Keycode(first), uint8(count)

	for code := first; code < first+count; code++ {
		n := 0

		if mods := real[code-minKeycode]; mods != 0 {
			n = len(kb.xkbKey(code).syms)

			for range n {
				reply.ActsRtrnActs = append(reply.ActsRtrnActs, kb.action(code, mods))
			}
		}

		reply.ActsRtrnCount = append(reply.ActsRtrnCount, uint8(n))
		reply.TotalActions += uint16(n)
	}

	if first, count, err = span(proto.XkbMapPartKeyBehaviors, q.FirstKeyBehavior, q.NKeyBehaviors); err != nil {
		return nil, err
	}

	reply.FirstKeyBehavior, reply.NKeyBehaviors = proto.Keycode(first), uint8(count)

	switch {
	case q.Full&proto.XkbMapPartVirtualMods != 0:
		reply.VirtualMods = 1<<xkbVmods - 1
	case q.Partial&proto.XkbMapPartVirtualMods != 0:
		reply.VirtualMods = q.VirtualMods & (1<<xkbVmods - 1)
	}

	for v := range xkbVmods {
		if reply.VirtualMods&(1<<v) != 0 {
			reply.VmodsRtrn = append(reply.VmodsRtrn, vmods[v])
		}
	}

	if first, count, err = span(proto.XkbMapPartExplicitComponents, q.FirstKeyExplicit, q.NKeyExplicit); err != nil {
		return nil, err
	}

	reply.FirstKeyExplicit, reply.NKeyExplicit = proto.Keycode(first), uint8(count)

	if first, count, err = span(proto.XkbMapPartModifierMap, q.FirstModMapKey, q.NModMapKeys); err != nil {
		return nil, err
	}

	reply.FirstModMapKey, reply.NModMapKeys = proto.Keycode(first), uint8(count)

	for code := first; code < first+count; code++ {
		if mods := real[code-minKeycode]; mods != 0 {
			reply.ModmapRtrn = append(reply.ModmapRtrn, proto.XkbKeyModMap{Keycode: proto.Keycode(code), Mods: mods})
		}
	}

	reply.TotalModMapKeys = uint8(len(reply.ModmapRtrn))

	if first, count, err = span(proto.XkbMapPartVirtualModMap, q.FirstVModMapKey, q.NVModMapKeys); err != nil {
		return nil, err
	}

	reply.FirstVModMapKey, reply.NVModMapKeys = proto.Keycode(first), uint8(count)

	for code := first; code < first+count; code++ {
		if mods := virtual[code-minKeycode]; mods != 0 {
			reply.VmodmapRtrn = append(reply.VmodmapRtrn, proto.XkbKeyVModMap{Keycode: proto.Keycode(code), Vmods: mods})
		}
	}

	reply.TotalVModMapKeys = uint8(len(reply.VmodmapRtrn))

	return reply, nil
}

func (c *client) XkbGetCompatMap(q *proto.XkbGetCompatMapRequest) (*proto.XkbGetCompatMapReply, error) {
	if err := c.xkbDevice(q.DeviceSpec); err != nil {
		return nil, err
	}

	interprets := xkbInterprets()
	first, count := int(q.FirstSI), int(q.NSI)

	if q.GetAllSI {
		first, count = 0, len(interprets)
	}

	if first+count > len(interprets) {
		return nil, bad(proto.BadValue, uint32(first+count))
	}

	reply := &proto.XkbGetCompatMapReply{DeviceID: xiKeyboard, GroupsRtrn: q.Groups & 0xf, FirstSIRtrn: uint16(first), NTotalSI: uint16(len(interprets))}
	reply.SiRtrn = interprets[first : first+count]
	reply.GroupRtrn = make([]proto.XkbModDef, bits.OnesCount8(reply.GroupsRtrn))

	return reply, nil
}

func (c *client) XkbGetIndicatorState(q *proto.XkbGetIndicatorStateRequest) (*proto.XkbGetIndicatorStateReply, error) {
	if err := c.xkbDevice(q.DeviceSpec); err != nil {
		return nil, err
	}

	return &proto.XkbGetIndicatorStateReply{DeviceID: xiKeyboard, State: c.s.keys.leds()}, nil
}

func (c *client) XkbGetIndicatorMap(q *proto.XkbGetIndicatorMapRequest) (*proto.XkbGetIndicatorMapReply, error) {
	if err := c.xkbDevice(q.DeviceSpec); err != nil {
		return nil, err
	}

	reply := &proto.XkbGetIndicatorMapReply{DeviceID: xiKeyboard, Which: q.Which, RealIndicators: 1<<xkbIndicators - 1}

	for i := range 32 {
		if q.Which&(1<<i) == 0 {
			continue
		}

		var m proto.XkbIndicatorMap
		if i < xkbIndicators {
			m = c.s.keys.indicatorMap(i)
		}

		reply.Maps = append(reply.Maps, m)
	}

	reply.NIndicators = uint8(len(reply.Maps))

	return reply, nil
}

func (c *client) XkbGetNamedIndicator(q *proto.XkbGetNamedIndicatorRequest) (*proto.XkbGetNamedIndicatorReply, error) {
	if err := c.xkbDevice(q.DeviceSpec); err != nil {
		return nil, err
	}

	if q.LedClass != proto.XkbLedClassDfltXIClass && q.LedClass != proto.XkbLedClassKbdFeedbackClass {
		return nil, bad(proto.XkbBadKeyboard, proto.XkbErrorBadClass<<24|uint32(q.LedClass))
	}

	if q.LedID != proto.XkbIDDfltXIId && q.LedID != 0 {
		return nil, bad(proto.XkbBadKeyboard, proto.XkbErrorBadId<<24|uint32(q.LedID))
	}

	if err := c.s.atom(q.Indicator); err != nil {
		return nil, err
	}

	reply := &proto.XkbGetNamedIndicatorReply{DeviceID: xiKeyboard, Indicator: q.Indicator, Supported: true, Ndx: proto.XkbIDXINone & 0xff}

	for i, name := range xkbIndicatorNames {
		if c.s.atomIDs[name] != q.Indicator {
			continue
		}

		m := c.s.keys.indicatorMap(i)

		reply.Found, reply.Ndx, reply.On = true, uint8(i), c.s.keys.leds()&(1<<i) != 0
		reply.MapFlags, reply.MapWhichGroups, reply.MapGroups, reply.MapWhichMods = m.Flags, m.WhichGroups, m.Groups, m.WhichMods
		reply.MapMods, reply.MapRealMods, reply.MapVmod, reply.MapCtrls = m.Mods, m.RealMods, m.Vmods, m.Ctrls
	}

	return reply, nil
}

func (c *client) XkbGetNames(q *proto.XkbGetNamesRequest) (*proto.XkbGetNamesReply, error) {
	if err := c.xkbDevice(q.DeviceSpec); err != nil {
		return nil, err
	}

	if q.Which>>14 != 0 {
		return nil, bad(proto.BadValue, q.Which)
	}

	s := c.s
	name := s.intern("iks")
	which := q.Which &^ (proto.XkbNameDetailGeometry | proto.XkbNameDetailKeyAliases | proto.XkbNameDetailRGNames)

	reply := &proto.XkbGetNamesReply{
		DeviceID: xiKeyboard, Which: which, MinKeyCode: minKeycode, MaxKeyCode: maxKeycode, NTypes: xkbTypes,
		KeycodesName: name, SymbolsName: name, PhysSymbolsName: name, TypesName: name, CompatName: name,
	}

	has := func(bit uint32) bool { return which&bit != 0 }

	if has(proto.XkbNameDetailKeyTypeNames) {
		for _, n := range xkbTypeNames {
			reply.TypeNames = append(reply.TypeNames, s.intern(n))
		}
	}

	if has(proto.XkbNameDetailKTLevelNames) {
		for _, levels := range xkbLevelNames {
			reply.NLevelsPerType = append(reply.NLevelsPerType, uint8(len(levels)))

			for _, n := range levels {
				reply.KtLevelNames = append(reply.KtLevelNames, s.intern(n))
			}
		}

		reply.NKTLevels = uint16(len(reply.KtLevelNames))
	}

	if has(proto.XkbNameDetailIndicatorNames) {
		reply.Indicators = 1<<xkbIndicators - 1

		for _, n := range xkbIndicatorNames {
			reply.IndicatorNames = append(reply.IndicatorNames, s.intern(n))
		}
	}

	if has(proto.XkbNameDetailVirtualModNames) {
		reply.VirtualMods = 1<<xkbVmods - 1

		for _, n := range xkbVmodNames {
			reply.VirtualModNames = append(reply.VirtualModNames, s.intern(n))
		}
	}

	if has(proto.XkbNameDetailGroupNames) {
		reply.GroupNames = 1<<s.keys.groups() - 1

		for g := range s.keys.groups() {
			reply.Groups = append(reply.Groups, s.intern(fmt.Sprintf("Group%d", g+1)))
		}
	}

	if has(proto.XkbNameDetailKeyNames) {
		reply.FirstKey, reply.NKeys = minKeycode, keycodes

		for code := minKeycode; code <= maxKeycode; code++ {
			var key proto.XkbKeyName
			copy(key.Name[:], fmt.Sprintf("I%03d", code))
			reply.KeyNames = append(reply.KeyNames, key)
		}
	}

	return reply, nil
}

func (c *client) XkbPerClientFlags(q *proto.XkbPerClientFlagsRequest) (*proto.XkbPerClientFlagsReply, error) {
	if err := c.xkbDevice(q.DeviceSpec); err != nil {
		return nil, err
	}

	if q.Change&^xkbPerClient != 0 {
		return nil, bad(proto.BadValue, q.Change)
	}

	if q.Value&^q.Change != 0 {
		return nil, bad(proto.BadMatch, q.Value)
	}

	auto := q.Change&proto.XkbPerClientFlagAutoResetControls != 0

	if auto && q.CtrlsToChange&^xkbBoolControls != 0 {
		return nil, bad(proto.BadValue, q.CtrlsToChange)
	}

	if auto && (q.AutoCtrls&^q.CtrlsToChange != 0 || q.AutoCtrlsValues&^q.AutoCtrls != 0) {
		return nil, bad(proto.BadMatch, q.AutoCtrls)
	}

	c.xkbFlags = c.xkbFlags&^q.Change | q.Value

	if auto {
		c.xkbAuto = c.xkbAuto&^q.CtrlsToChange | q.AutoCtrls
		c.xkbAutoValues = c.xkbAutoValues&^q.CtrlsToChange | q.AutoCtrlsValues
	}

	return &proto.XkbPerClientFlagsReply{
		DeviceID: xiKeyboard, Supported: xkbPerClient, Value: c.xkbFlags, AutoCtrls: c.xkbAuto, AutoCtrlsValues: c.xkbAutoValues,
	}, nil
}

func (s *Server) xkbReset(c *client) {
	if c.xkbFlags&proto.XkbPerClientFlagAutoResetControls == 0 || c.xkbAuto == 0 {
		return
	}

	kb := &s.keys
	old := *kb.xkbControls()

	kb.xkb.EnabledControls = old.EnabledControls&^c.xkbAuto | c.xkbAutoValues&c.xkbAuto
	kb.control.GlobalAutoRepeat = proto.AutoRepeatModeOff

	if kb.xkb.EnabledControls&proto.XkbBoolCtrlRepeatKeys != 0 {
		kb.control.GlobalAutoRepeat = proto.AutoRepeatModeOn
	}

	s.xkbControlsNotify(&old, 0, 0)
}

func (c *client) XkbListComponents(q *proto.XkbListComponentsRequest) (*proto.XkbListComponentsReply, error) {
	if err := c.xkbDevice(q.DeviceSpec); err != nil {
		return nil, err
	}

	return &proto.XkbListComponentsReply{DeviceID: xiKeyboard}, nil
}

func (c *client) XkbGetKbdByName(q *proto.XkbGetKbdByNameRequest) (*proto.XkbGetKbdByNameReply, error) {
	if err := c.xkbDevice(q.DeviceSpec); err != nil {
		return nil, err
	}

	return &proto.XkbGetKbdByNameReply{DeviceID: xiKeyboard, MinKeyCode: minKeycode, MaxKeyCode: maxKeycode}, nil
}

func (c *client) XkbGetDeviceInfo(q *proto.XkbGetDeviceInfoRequest) (*proto.XkbGetDeviceInfoReply, error) {
	if err := c.xkbDevice(q.DeviceSpec); err != nil {
		return nil, err
	}

	if q.Wanted>>5 != 0 {
		return nil, bad(proto.BadValue, uint32(q.Wanted))
	}

	return &proto.XkbGetDeviceInfoReply{
		DeviceID: xiKeyboard, Supported: proto.XkbXIFeatureKeyboards, Unsupported: q.Wanted &^ proto.XkbXIFeatureKeyboards,
		HasOwnState: true, DfltKbdFB: proto.XkbIDXINone, DfltLedFB: proto.XkbIDXINone, Name: "Virtual core keyboard",
	}, nil
}

func (c *client) XkbSetDebuggingFlags(q *proto.XkbSetDebuggingFlagsRequest) (*proto.XkbSetDebuggingFlagsReply, error) {
	if !c.xkb {
		return nil, bad(proto.BadAccess, 0)
	}

	return &proto.XkbSetDebuggingFlagsReply{}, nil
}

func (c *client) xkbUnsupported(spec proto.XkbDeviceSpec) error {
	if err := c.xkbDevice(spec); err != nil {
		return err
	}

	return bad(proto.BadImplementation, 0)
}

func (c *client) XkbSetMap(q *proto.XkbSetMapRequest) error {
	return c.xkbUnsupported(q.DeviceSpec)
}

func (c *client) XkbSetCompatMap(q *proto.XkbSetCompatMapRequest) error {
	return c.xkbUnsupported(q.DeviceSpec)
}

func (c *client) XkbSetIndicatorMap(q *proto.XkbSetIndicatorMapRequest) error {
	return c.xkbUnsupported(q.DeviceSpec)
}

func (c *client) XkbSetNamedIndicator(q *proto.XkbSetNamedIndicatorRequest) error {
	s := c.s

	if err := c.xkbDevice(q.DeviceSpec); err != nil {
		return err
	}

	if q.LedClass != proto.XkbLedClassDfltXIClass && q.LedClass != proto.XkbLedClassKbdFeedbackClass {
		return bad(proto.XkbBadKeyboard, proto.XkbErrorBadClass<<24|uint32(q.LedClass))
	}

	if q.LedID != proto.XkbIDDfltXIId && q.LedID != 0 {
		return bad(proto.XkbBadKeyboard, proto.XkbErrorBadId<<24|uint32(q.LedID))
	}

	if err := s.atom(q.Indicator); err != nil {
		return err
	}

	led := slices.IndexFunc(xkbIndicatorNames[:], func(name string) bool { return s.atomIDs[name] == q.Indicator })
	if led < 0 && !q.CreateMap {
		return nil
	}

	if led < 0 || q.SetMap {
		return bad(proto.BadImplementation, 0)
	}

	if q.SetState {
		before := s.keys.leds()

		if q.On {
			s.keys.control.LedMask |= 1 << led
		} else {
			s.keys.control.LedMask &^= 1 << led
		}

		s.ledsChanged(before)
	}

	return nil
}

func (c *client) XkbGetGeometry(q *proto.XkbGetGeometryRequest) (*proto.XkbGetGeometryReply, error) {
	if err := c.xkbDevice(q.DeviceSpec); err != nil {
		return nil, err
	}

	if q.Name != 0 {
		if err := c.s.atom(q.Name); err != nil {
			return nil, err
		}
	}

	return &proto.XkbGetGeometryReply{DeviceID: xiKeyboard, Name: q.Name}, nil
}

func (c *client) XkbSetNames(q *proto.XkbSetNamesRequest) error {
	return c.xkbUnsupported(q.DeviceSpec)
}

func (c *client) XkbSetDeviceInfo(q *proto.XkbSetDeviceInfoRequest) error {
	return c.xkbUnsupported(q.DeviceSpec)
}
