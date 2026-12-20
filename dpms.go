package iks

import (
	"slices"

	"github.com/gen2brain/iks/internal/proto"
)

type dpmsState struct {
	standby  uint16
	suspend  uint16
	off      uint16
	enabled  bool
	level    uint16
	watchers []*client
}

func (s *Server) dpmsNotify() {
	for _, c := range s.dpms.watchers {
		c.send(&proto.DPMSInfoNotifyEvent{Timestamp: s.now(), PowerLevel: s.dpms.level, State: s.dpms.enabled})
	}
}

func (s *Server) dpmsLevel(level uint16) {
	if s.dpms.level != level {
		s.dpms.level = level
		s.dpmsNotify()
	}
}

func (s *Server) dpmsForget(c *client) {
	s.dpms.watchers = slices.DeleteFunc(s.dpms.watchers, func(o *client) bool { return o == c })
}

func (c *client) DPMSGetVersion(q *proto.DPMSGetVersionRequest) (*proto.DPMSGetVersionReply, error) {
	return &proto.DPMSGetVersionReply{ServerMajorVersion: 1, ServerMinorVersion: 2}, nil
}

func (c *client) DPMSCapable(q *proto.DPMSCapableRequest) (*proto.DPMSCapableReply, error) {
	return &proto.DPMSCapableReply{Capable: true}, nil
}

func (c *client) DPMSGetTimeouts(q *proto.DPMSGetTimeoutsRequest) (*proto.DPMSGetTimeoutsReply, error) {
	d := &c.s.dpms

	return &proto.DPMSGetTimeoutsReply{StandbyTimeout: d.standby, SuspendTimeout: d.suspend, OffTimeout: d.off}, nil
}

func (c *client) DPMSSetTimeouts(q *proto.DPMSSetTimeoutsRequest) error {
	if q.OffTimeout != 0 && q.OffTimeout < q.SuspendTimeout {
		return bad(proto.BadValue, uint32(q.OffTimeout))
	}

	if q.SuspendTimeout != 0 && q.SuspendTimeout < q.StandbyTimeout {
		return bad(proto.BadValue, uint32(q.SuspendTimeout))
	}

	d := &c.s.dpms
	d.standby, d.suspend, d.off = q.StandbyTimeout, q.SuspendTimeout, q.OffTimeout

	return nil
}

func (c *client) DPMSEnable(q *proto.DPMSEnableRequest) error {
	if !c.s.dpms.enabled {
		c.s.dpms.enabled = true
		c.s.dpmsNotify()
	}

	return nil
}

func (c *client) DPMSDisable(q *proto.DPMSDisableRequest) error {
	s := c.s

	if s.dpms.enabled || s.dpms.level != proto.DPMSDPMSModeOn {
		s.dpms.enabled, s.dpms.level = false, proto.DPMSDPMSModeOn
		s.dpmsNotify()
	}

	return nil
}

func (c *client) DPMSForceLevel(q *proto.DPMSForceLevelRequest) error {
	if !c.s.dpms.enabled {
		return bad(proto.BadMatch, 0)
	}

	if q.PowerLevel > proto.DPMSDPMSModeOff {
		return bad(proto.BadValue, uint32(q.PowerLevel))
	}

	c.s.dpmsLevel(q.PowerLevel)

	return nil
}

func (c *client) DPMSInfo(q *proto.DPMSInfoRequest) (*proto.DPMSInfoReply, error) {
	return &proto.DPMSInfoReply{PowerLevel: c.s.dpms.level, State: c.s.dpms.enabled}, nil
}

func (c *client) DPMSSelectInput(q *proto.DPMSSelectInputRequest) error {
	s := c.s

	switch q.EventMask {
	case proto.DPMSEventMaskInfoNotify:
		if !slices.Contains(s.dpms.watchers, c) {
			s.dpms.watchers = append(s.dpms.watchers, c)
		}
	case 0:
		s.dpmsForget(c)
	default:
		return bad(proto.BadValue, q.EventMask)
	}

	return nil
}
