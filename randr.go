package iks

import (
	"fmt"
	"math"
	"slices"

	"github.com/gen2brain/iks/internal/proto"
)

const (
	crtcID   proto.RandRCrtc   = 0x110
	outputID proto.RandROutput = 0x111
	modeBase proto.RandRMode   = 0x120

	outputName = "default"
	maxModes   = 64
	maxScreen  = 16384
	rrEvents   = 1<<8 - 1
)

type rrSelect struct {
	c      *client
	window proto.Window
	mask   uint16
}

type rrMode struct {
	width, height int
}

type randr struct {
	modes     []rrMode
	current   int
	primary   proto.RandROutput
	changed   proto.Timestamp
	config    proto.Timestamp
	selectors []rrSelect
	mmWidth   uint16
	mmHeight  uint16
}

func (s *Server) screenMM() (uint16, uint16) {
	if s.rr.mmWidth != 0 {
		return s.rr.mmWidth, s.rr.mmHeight
	}

	return s.mm(int(s.root.width)), s.mm(int(s.root.height))
}

func (rr *randr) mode(id proto.RandRMode) int {
	if id < modeBase || int(id-modeBase) >= len(rr.modes) {
		return -1
	}

	return int(id - modeBase)
}

func (rr *randr) use(width, height int) bool {
	m := rrMode{width, height}

	if i := slices.Index(rr.modes, m); i >= 0 {
		rr.current = i
		return false
	}

	if len(rr.modes) == maxModes {
		keep := rr.modes[rr.current]
		rr.modes = append(rr.modes[:0], keep)
	}

	rr.modes = append(rr.modes, m)
	rr.current = len(rr.modes) - 1

	return true
}

func (m rrMode) info() (proto.RandRModeInfo, string) {
	name := fmt.Sprintf("%dx%d", m.width, m.height)

	return proto.RandRModeInfo{
		Width: uint16(m.width), Height: uint16(m.height), DotClock: uint32(m.width * m.height * 60),
		HsyncStart: uint16(m.width), HsyncEnd: uint16(m.width), Htotal: uint16(m.width),
		VsyncStart: uint16(m.height), VsyncEnd: uint16(m.height), Vtotal: uint16(m.height), NameLen: uint16(len(name)),
	}, name
}

func (s *Server) rrSelected(bit uint16) []rrSelect {
	var out []rrSelect

	for _, sel := range s.rr.selectors {
		if sel.mask&bit != 0 {
			out = append(out, sel)
		}
	}

	return out
}

func (s *Server) rrScreenNotify() {
	rr := &s.rr
	mmWidth, mmHeight := s.screenMM()

	for _, sel := range s.rrSelected(proto.RandRNotifyMaskScreenChange) {
		sel.c.send(&proto.RandRScreenChangeNotifyEvent{
			Rotation: proto.RandRRotationRotate0, Timestamp: rr.changed, ConfigTimestamp: rr.config, Root: rootID, RequestWindow: sel.window,
			SizeID: uint16(rr.current), Width: s.root.width, Height: s.root.height, Mwidth: mmWidth, Mheight: mmHeight,
		})
	}
}

func (s *Server) rrNotify(added bool) {
	rr := &s.rr
	now := s.now()
	rr.changed, rr.config = now, now
	width, height := s.root.width, s.root.height
	mode := modeBase + proto.RandRMode(rr.current)

	s.rrScreenNotify()

	note := func(bit uint16, code uint8, body func(proto.Window) interface{ Write(*proto.Writer) }) {
		for _, sel := range s.rrSelected(bit) {
			w := proto.NewWriter(sel.c.order)
			body(sel.window).Write(w)

			ev := &proto.RandRNotifyEvent{SubCode: code}
			copy(ev.U[:], w.B)
			sel.c.send(ev)
		}
	}

	note(proto.RandRNotifyMaskCrtcChange, proto.RandRNotifyCrtcChange, func(id proto.Window) interface{ Write(*proto.Writer) } {
		return &proto.RandRCrtcChange{
			Timestamp: now, Window: id, Crtc: crtcID, Mode: mode, Rotation: proto.RandRRotationRotate0, Width: width, Height: height,
		}
	})
	note(proto.RandRNotifyMaskOutputChange, proto.RandRNotifyOutputChange, func(id proto.Window) interface{ Write(*proto.Writer) } {
		return &proto.RandROutputChange{
			Timestamp: now, ConfigTimestamp: now, Window: id, Output: outputID, Crtc: crtcID, Mode: mode, Rotation: proto.RandRRotationRotate0,
		}
	})

	if added {
		note(proto.RandRNotifyMaskResourceChange, proto.RandRNotifyResourceChange, func(id proto.Window) interface{ Write(*proto.Writer) } {
			return &proto.RandRResourceChange{Timestamp: now, Window: id}
		})
	}
}

func (s *Server) Resize(width, height int) {
	s.locked("Resize", func() { s.resize(width, height) })
}

func (s *Server) resize(width, height int) {
	width, height = max(1, min(width, maxScreen)), max(1, min(height, maxScreen))

	if s.closed || width == int(s.root.width) && height == int(s.root.height) {
		return
	}

	fb := newCanvas(width, height, s.fb.depth)
	for y := range min(height, s.fb.height) {
		copy(fb.pix[y*width:][:min(width, s.fb.width)], s.fb.pix[y*s.fb.width:])
	}

	s.fb = fb
	s.root.width, s.root.height = uint16(width), uint16(height)

	if o := s.overlay; o != nil {
		o.width, o.height = s.root.width, s.root.height
		o.notify(func(event proto.Window) proto.Event {
			return &proto.ConfigureNotifyEvent{Event: event, Window: o.id, Width: o.width, Height: o.height, OverrideRedirect: true}
		})
	}
	s.pointer.x, s.pointer.y = min(s.pointer.x, int16(width-1)), min(s.pointer.y, int16(height-1))
	s.damage = rect{}
	s.damaged(fb.bounds())
	s.dirty = true

	s.root.send(proto.EventMaskStructureNotify, &proto.ConfigureNotifyEvent{Event: rootID, Window: rootID, Width: uint16(width), Height: uint16(height)})
	s.rr.mmWidth, s.rr.mmHeight = 0, 0
	s.rrNotify(s.rr.use(width, height))

	if s.wm != nil {
		s.wm.resized()
	}

	s.settle()
	s.refreshCursor()
}

func (c *client) rrWindow(id proto.Window) error {
	_, err := c.s.window(id)
	return err
}

func rrOutput(id proto.RandROutput) error {
	if id != outputID {
		return bad(proto.RandRBadOutput, uint32(id))
	}

	return nil
}

func rrCrtc(id proto.RandRCrtc) error {
	if id != crtcID {
		return bad(proto.RandRBadCrtc, uint32(id))
	}

	return nil
}

func (c *client) RandRQueryVersion(q *proto.RandRQueryVersionRequest) (*proto.RandRQueryVersionReply, error) {
	if q.MajorVersion < 1 || q.MajorVersion == 1 && q.MinorVersion < 5 {
		return &proto.RandRQueryVersionReply{MajorVersion: q.MajorVersion, MinorVersion: q.MinorVersion}, nil
	}

	return &proto.RandRQueryVersionReply{MajorVersion: 1, MinorVersion: 5}, nil
}

func (c *client) RandRSelectInput(q *proto.RandRSelectInputRequest) error {
	if err := c.rrWindow(q.Window); err != nil {
		return err
	}

	if q.Enable&^rrEvents != 0 {
		return bad(proto.BadValue, uint32(q.Enable))
	}

	rr := &c.s.rr
	rr.selectors = slices.DeleteFunc(rr.selectors, func(sel rrSelect) bool { return sel.c == c && sel.window == q.Window })

	if q.Enable != 0 {
		rr.selectors = append(rr.selectors, rrSelect{c, q.Window, q.Enable})
	}

	return nil
}

func (s *Server) rrForget(c *client) {
	s.rr.selectors = slices.DeleteFunc(s.rr.selectors, func(sel rrSelect) bool { return sel.c == c })
}

func (c *client) RandRGetScreenInfo(q *proto.RandRGetScreenInfoRequest) (*proto.RandRGetScreenInfoReply, error) {
	if err := c.rrWindow(q.Window); err != nil {
		return nil, err
	}

	rr := &c.s.rr
	reply := &proto.RandRGetScreenInfoReply{
		Rotations: proto.RandRRotationRotate0, Root: rootID, Timestamp: rr.changed, ConfigTimestamp: rr.config,
		SizeID: uint16(rr.current), Rotation: proto.RandRRotationRotate0, Rate: 60, NInfo: uint16(2 * len(rr.modes)),
	}

	for _, m := range rr.modes {
		reply.Sizes = append(reply.Sizes, proto.RandRScreenSize{Width: uint16(m.width), Height: uint16(m.height), Mwidth: c.s.mm(m.width), Mheight: c.s.mm(m.height)})
		reply.Rates = append(reply.Rates, proto.RandRRefreshRates{Rates: []uint16{60}})
	}

	return reply, nil
}

func (c *client) rrStatus(t, config proto.Timestamp) uint8 {
	rr := &c.s.rr

	switch {
	case config != rr.config:
		return proto.RandRSetConfigInvalidConfigTime
	case t != proto.TimeCurrentTime && t < rr.changed:
		return proto.RandRSetConfigInvalidTime
	}

	return proto.RandRSetConfigSuccess
}

func (c *client) RandRSetScreenConfig(q *proto.RandRSetScreenConfigRequest) (*proto.RandRSetScreenConfigReply, error) {
	if err := c.rrWindow(q.Window); err != nil {
		return nil, err
	}

	rr := &c.s.rr

	if int(q.SizeID) >= len(rr.modes) {
		return nil, bad(proto.BadValue, uint32(q.SizeID))
	}

	if q.Rotation != proto.RandRRotationRotate0 {
		return nil, bad(proto.BadMatch, uint32(q.Rotation))
	}

	if q.Rate != 0 && q.Rate != 60 {
		return nil, bad(proto.BadValue, uint32(q.Rate))
	}

	status := c.rrStatus(q.Timestamp, q.ConfigTimestamp)
	if status == proto.RandRSetConfigSuccess && int(q.SizeID) != rr.current {
		status = proto.RandRSetConfigFailed
	}

	return &proto.RandRSetScreenConfigReply{Status: status, NewTimestamp: rr.changed, ConfigTimestamp: rr.config, Root: rootID}, nil
}

func (c *client) RandRGetScreenSizeRange(q *proto.RandRGetScreenSizeRangeRequest) (*proto.RandRGetScreenSizeRangeReply, error) {
	if err := c.rrWindow(q.Window); err != nil {
		return nil, err
	}

	root := c.s.root

	return &proto.RandRGetScreenSizeRangeReply{MinWidth: root.width, MinHeight: root.height, MaxWidth: root.width, MaxHeight: root.height}, nil
}

func (c *client) RandRSetScreenSize(q *proto.RandRSetScreenSizeRequest) error {
	if err := c.rrWindow(q.Window); err != nil {
		return err
	}

	root := c.s.root

	if q.Width != root.width {
		return bad(proto.BadValue, uint32(q.Width))
	}

	if q.Height != root.height {
		return bad(proto.BadValue, uint32(q.Height))
	}

	if q.MmWidth == 0 || q.MmHeight == 0 {
		return bad(proto.BadValue, 0)
	}

	if q.MmWidth > math.MaxUint16 || q.MmHeight > math.MaxUint16 {
		return bad(proto.BadValue, max(q.MmWidth, q.MmHeight))
	}

	mmWidth, mmHeight := c.s.screenMM()
	if uint16(q.MmWidth) != mmWidth || uint16(q.MmHeight) != mmHeight {
		c.s.rr.mmWidth, c.s.rr.mmHeight = uint16(q.MmWidth), uint16(q.MmHeight)
		c.s.rr.changed = c.s.now()
		c.s.rrScreenNotify()
	}

	return nil
}

func (s *Server) rrResources() *proto.RandRGetScreenResourcesReply {
	rr := &s.rr
	reply := &proto.RandRGetScreenResourcesReply{
		Timestamp: rr.changed, ConfigTimestamp: rr.config, Crtcs: []proto.RandRCrtc{crtcID}, Outputs: []proto.RandROutput{outputID},
	}

	for i, m := range rr.modes {
		info, name := m.info()
		info.Id = uint32(modeBase) + uint32(i)
		reply.Modes = append(reply.Modes, info)
		reply.Names = append(reply.Names, name...)
	}

	return reply
}

func (c *client) RandRGetScreenResources(q *proto.RandRGetScreenResourcesRequest) (*proto.RandRGetScreenResourcesReply, error) {
	if err := c.rrWindow(q.Window); err != nil {
		return nil, err
	}

	return c.s.rrResources(), nil
}

func (c *client) RandRGetScreenResourcesCurrent(q *proto.RandRGetScreenResourcesCurrentRequest) (*proto.RandRGetScreenResourcesCurrentReply, error) {
	if err := c.rrWindow(q.Window); err != nil {
		return nil, err
	}

	reply := proto.RandRGetScreenResourcesCurrentReply(*c.s.rrResources())

	return &reply, nil
}

func (c *client) RandRGetOutputInfo(q *proto.RandRGetOutputInfoRequest) (*proto.RandRGetOutputInfoReply, error) {
	if err := rrOutput(q.Output); err != nil {
		return nil, err
	}

	rr := &c.s.rr
	root := c.s.root

	reply := &proto.RandRGetOutputInfoReply{
		Timestamp: rr.changed, Crtc: crtcID, MmWidth: uint32(c.s.mm(int(root.width))), MmHeight: uint32(c.s.mm(int(root.height))),
		Connection: proto.RandRConnectionConnected, NumPreferred: 1, Crtcs: []proto.RandRCrtc{crtcID}, Name: []uint8(outputName),
		Modes: []proto.RandRMode{modeBase + proto.RandRMode(rr.current)},
	}

	for i := range rr.modes {
		if i != rr.current {
			reply.Modes = append(reply.Modes, modeBase+proto.RandRMode(i))
		}
	}

	return reply, nil
}

func (c *client) RandRListOutputProperties(q *proto.RandRListOutputPropertiesRequest) (*proto.RandRListOutputPropertiesReply, error) {
	if err := rrOutput(q.Output); err != nil {
		return nil, err
	}

	return &proto.RandRListOutputPropertiesReply{}, nil
}

func (c *client) rrProperty(output proto.RandROutput, name proto.Atom) error {
	if err := rrOutput(output); err != nil {
		return err
	}

	return c.s.atom(name)
}

func (c *client) RandRQueryOutputProperty(q *proto.RandRQueryOutputPropertyRequest) (*proto.RandRQueryOutputPropertyReply, error) {
	if err := c.rrProperty(q.Output, q.Property); err != nil {
		return nil, err
	}

	return nil, bad(proto.BadName, uint32(q.Property))
}

func (c *client) RandRConfigureOutputProperty(q *proto.RandRConfigureOutputPropertyRequest) error {
	if err := c.rrProperty(q.Output, q.Property); err != nil {
		return err
	}

	return bad(proto.BadImplementation, 0)
}

func (c *client) RandRChangeOutputProperty(q *proto.RandRChangeOutputPropertyRequest) error {
	if err := c.rrProperty(q.Output, q.Property); err != nil {
		return err
	}

	return bad(proto.BadImplementation, 0)
}

func (c *client) RandRDeleteOutputProperty(q *proto.RandRDeleteOutputPropertyRequest) error {
	return c.rrProperty(q.Output, q.Property)
}

func (c *client) RandRGetOutputProperty(q *proto.RandRGetOutputPropertyRequest) (*proto.RandRGetOutputPropertyReply, error) {
	if err := c.rrProperty(q.Output, q.Property); err != nil {
		return nil, err
	}

	if q.Type != proto.GetPropertyTypeAny {
		if err := c.s.atom(q.Type); err != nil {
			return nil, err
		}
	}

	return &proto.RandRGetOutputPropertyReply{}, nil
}

func (c *client) RandRCreateMode(q *proto.RandRCreateModeRequest) (*proto.RandRCreateModeReply, error) {
	if err := c.rrWindow(q.Window); err != nil {
		return nil, err
	}

	return nil, bad(proto.BadImplementation, 0)
}

func (c *client) rrMode(id proto.RandRMode) error {
	if c.s.rr.mode(id) < 0 {
		return bad(proto.RandRBadMode, uint32(id))
	}

	return nil
}

func (c *client) RandRDestroyMode(q *proto.RandRDestroyModeRequest) error {
	if err := c.rrMode(q.Mode); err != nil {
		return err
	}

	return bad(proto.BadAccess, 0)
}

func (c *client) RandRAddOutputMode(q *proto.RandRAddOutputModeRequest) error {
	if err := rrOutput(q.Output); err != nil {
		return err
	}

	return c.rrMode(q.Mode)
}

func (c *client) RandRDeleteOutputMode(q *proto.RandRDeleteOutputModeRequest) error {
	if err := rrOutput(q.Output); err != nil {
		return err
	}

	if err := c.rrMode(q.Mode); err != nil {
		return err
	}

	return bad(proto.BadAccess, 0)
}

func (c *client) RandRGetCrtcInfo(q *proto.RandRGetCrtcInfoRequest) (*proto.RandRGetCrtcInfoReply, error) {
	if err := rrCrtc(q.Crtc); err != nil {
		return nil, err
	}

	rr := &c.s.rr
	root := c.s.root

	return &proto.RandRGetCrtcInfoReply{
		Timestamp: rr.changed, Width: root.width, Height: root.height, Mode: modeBase + proto.RandRMode(rr.current),
		Rotation: proto.RandRRotationRotate0, Rotations: proto.RandRRotationRotate0,
		Outputs: []proto.RandROutput{outputID}, Possible: []proto.RandROutput{outputID},
	}, nil
}

func (c *client) RandRSetCrtcConfig(q *proto.RandRSetCrtcConfigRequest) (*proto.RandRSetCrtcConfigReply, error) {
	if err := rrCrtc(q.Crtc); err != nil {
		return nil, err
	}

	rr := &c.s.rr

	if q.Mode != 0 {
		if err := c.rrMode(q.Mode); err != nil {
			return nil, err
		}
	}

	for _, o := range q.Outputs {
		if err := rrOutput(o); err != nil {
			return nil, err
		}
	}

	if (q.Mode == 0) != (len(q.Outputs) == 0) || len(q.Outputs) > 1 {
		return nil, bad(proto.BadMatch, 0)
	}

	if q.Mode != 0 && q.Rotation != proto.RandRRotationRotate0 {
		return nil, bad(proto.BadMatch, uint32(q.Rotation))
	}

	status := c.rrStatus(q.Timestamp, q.ConfigTimestamp)
	if status == proto.RandRSetConfigSuccess && (rr.mode(q.Mode) != rr.current || q.X != 0 || q.Y != 0) {
		status = proto.RandRSetConfigFailed
	}

	return &proto.RandRSetCrtcConfigReply{Status: status, Timestamp: rr.changed}, nil
}

func (c *client) RandRGetCrtcGammaSize(q *proto.RandRGetCrtcGammaSizeRequest) (*proto.RandRGetCrtcGammaSizeReply, error) {
	if err := rrCrtc(q.Crtc); err != nil {
		return nil, err
	}

	return &proto.RandRGetCrtcGammaSizeReply{}, nil
}

func (c *client) RandRGetCrtcGamma(q *proto.RandRGetCrtcGammaRequest) (*proto.RandRGetCrtcGammaReply, error) {
	if err := rrCrtc(q.Crtc); err != nil {
		return nil, err
	}

	return &proto.RandRGetCrtcGammaReply{}, nil
}

func (c *client) RandRSetCrtcGamma(q *proto.RandRSetCrtcGammaRequest) error {
	if err := rrCrtc(q.Crtc); err != nil {
		return err
	}

	if len(q.Red) != 0 {
		return bad(proto.BadMatch, uint32(len(q.Red)))
	}

	return nil
}

var rrIdentity = proto.RenderTransform{Matrix11: 1 << 16, Matrix22: 1 << 16, Matrix33: 1 << 16}

func (c *client) RandRSetCrtcTransform(q *proto.RandRSetCrtcTransformRequest) error {
	if err := rrCrtc(q.Crtc); err != nil {
		return err
	}

	if q.Transform != rrIdentity {
		return bad(proto.BadMatch, 0)
	}

	if q.FilterName != "" && q.FilterName != "nearest" || len(q.FilterParams) != 0 {
		return bad(proto.BadName, 0)
	}

	return nil
}

func (c *client) RandRGetCrtcTransform(q *proto.RandRGetCrtcTransformRequest) (*proto.RandRGetCrtcTransformReply, error) {
	if err := rrCrtc(q.Crtc); err != nil {
		return nil, err
	}

	return &proto.RandRGetCrtcTransformReply{PendingTransform: rrIdentity, CurrentTransform: rrIdentity}, nil
}

func (c *client) RandRGetPanning(q *proto.RandRGetPanningRequest) (*proto.RandRGetPanningReply, error) {
	if err := rrCrtc(q.Crtc); err != nil {
		return nil, err
	}

	return &proto.RandRGetPanningReply{Timestamp: c.s.rr.changed}, nil
}

func (c *client) RandRSetPanning(q *proto.RandRSetPanningRequest) (*proto.RandRSetPanningReply, error) {
	if err := rrCrtc(q.Crtc); err != nil {
		return nil, err
	}

	status := uint8(proto.RandRSetConfigSuccess)
	if *q != (proto.RandRSetPanningRequest{Crtc: q.Crtc, Timestamp: q.Timestamp}) {
		status = proto.RandRSetConfigFailed
	}

	return &proto.RandRSetPanningReply{Status: status, Timestamp: c.s.rr.changed}, nil
}

func (c *client) RandRSetOutputPrimary(q *proto.RandRSetOutputPrimaryRequest) error {
	if err := c.rrWindow(q.Window); err != nil {
		return err
	}

	if q.Output != 0 {
		if err := rrOutput(q.Output); err != nil {
			return err
		}
	}

	if c.s.rr.primary != q.Output {
		c.s.rr.primary = q.Output
		c.s.rrNotify(false)
	}

	return nil
}

func (c *client) RandRGetOutputPrimary(q *proto.RandRGetOutputPrimaryRequest) (*proto.RandRGetOutputPrimaryReply, error) {
	if err := c.rrWindow(q.Window); err != nil {
		return nil, err
	}

	return &proto.RandRGetOutputPrimaryReply{Output: c.s.rr.primary}, nil
}

func (c *client) RandRGetProviders(q *proto.RandRGetProvidersRequest) (*proto.RandRGetProvidersReply, error) {
	if err := c.rrWindow(q.Window); err != nil {
		return nil, err
	}

	return &proto.RandRGetProvidersReply{Timestamp: c.s.rr.changed}, nil
}

func (c *client) RandRGetMonitors(q *proto.RandRGetMonitorsRequest) (*proto.RandRGetMonitorsReply, error) {
	if err := c.rrWindow(q.Window); err != nil {
		return nil, err
	}

	root := c.s.root

	return &proto.RandRGetMonitorsReply{Timestamp: c.s.rr.changed, NOutputs: 1, Monitors: []proto.RandRMonitorInfo{{
		Name: c.s.intern(outputName), Primary: c.s.rr.primary == outputID, Automatic: true, Width: root.width, Height: root.height,
		WidthInMillimeters: uint32(c.s.mm(int(root.width))), HeightInMillimeters: uint32(c.s.mm(int(root.height))), Outputs: []proto.RandROutput{outputID},
	}}}, nil
}

func (c *client) RandRSetMonitor(q *proto.RandRSetMonitorRequest) error {
	if err := c.rrWindow(q.Window); err != nil {
		return err
	}

	return bad(proto.BadImplementation, 0)
}

func (c *client) RandRDeleteMonitor(q *proto.RandRDeleteMonitorRequest) error {
	if err := c.rrWindow(q.Window); err != nil {
		return err
	}

	if err := c.s.atom(q.Name); err != nil {
		return err
	}

	return bad(proto.BadValue, uint32(q.Name))
}

func (c *client) RandRCreateLease(q *proto.RandRCreateLeaseRequest) (*proto.RandRCreateLeaseReply, error) {
	if err := c.rrWindow(q.Window); err != nil {
		return nil, err
	}

	return nil, bad(proto.BadImplementation, 0)
}

func (c *client) RandRFreeLease(q *proto.RandRFreeLeaseRequest) error {
	return bad(proto.BadValue, uint32(q.Lid))
}

func (c *client) RandRGetProviderInfo(q *proto.RandRGetProviderInfoRequest) (*proto.RandRGetProviderInfoReply, error) {
	return nil, bad(proto.RandRBadProvider, uint32(q.Provider))
}

func (c *client) RandRSetProviderOffloadSink(q *proto.RandRSetProviderOffloadSinkRequest) error {
	return bad(proto.RandRBadProvider, uint32(q.Provider))
}

func (c *client) RandRSetProviderOutputSource(q *proto.RandRSetProviderOutputSourceRequest) error {
	return bad(proto.RandRBadProvider, uint32(q.Provider))
}

func (c *client) RandRListProviderProperties(q *proto.RandRListProviderPropertiesRequest) (*proto.RandRListProviderPropertiesReply, error) {
	return nil, bad(proto.RandRBadProvider, uint32(q.Provider))
}

func (c *client) RandRQueryProviderProperty(q *proto.RandRQueryProviderPropertyRequest) (*proto.RandRQueryProviderPropertyReply, error) {
	return nil, bad(proto.RandRBadProvider, uint32(q.Provider))
}

func (c *client) RandRConfigureProviderProperty(q *proto.RandRConfigureProviderPropertyRequest) error {
	return bad(proto.RandRBadProvider, uint32(q.Provider))
}

func (c *client) RandRChangeProviderProperty(q *proto.RandRChangeProviderPropertyRequest) error {
	return bad(proto.RandRBadProvider, uint32(q.Provider))
}

func (c *client) RandRDeleteProviderProperty(q *proto.RandRDeleteProviderPropertyRequest) error {
	return bad(proto.RandRBadProvider, uint32(q.Provider))
}

func (c *client) RandRGetProviderProperty(q *proto.RandRGetProviderPropertyRequest) (*proto.RandRGetProviderPropertyReply, error) {
	return nil, bad(proto.RandRBadProvider, uint32(q.Provider))
}
