package iks

import (
	"slices"
	"time"

	"github.com/gen2brain/iks/internal/proto"
)

type saverWatch struct {
	c    *client
	mask uint32
}

type saverState struct {
	active   bool
	timer    *time.Timer
	watchers []saverWatch
	suspends map[*client]int
	owner    *client
}

func (s *Server) saverKind() uint8 {
	switch {
	case s.screenSaver.owner != nil:
		return proto.ScreenSaverKindExternal
	case s.saver.PreferBlanking != proto.BlankingNotPreferred:
		return proto.ScreenSaverKindBlanked
	}

	return proto.ScreenSaverKindInternal
}

func (s *Server) saverSet(active, forced bool) {
	sv := &s.screenSaver

	if sv.active == active {
		return
	}

	sv.active = active

	state := uint8(proto.ScreenSaverStateOff)
	if active {
		state = proto.ScreenSaverStateOn
	}

	for _, w := range sv.watchers {
		if w.mask&proto.ScreenSaverEventNotifyMask != 0 {
			w.c.send(&proto.ScreenSaverNotifyEvent{State: state, Time: s.now(), Root: rootID, Kind: s.saverKind(), Forced: forced})
		}
	}

	s.saverArm()
}

func (s *Server) saverIdle() uint64 {
	now := s.ticks()

	return now - min(now, s.sync.lastInput)
}

func (s *Server) saverArm() {
	sv := &s.screenSaver

	if sv.timer != nil {
		sv.timer.Stop()
		sv.timer = nil
	}

	if s.closed || sv.active || s.saver.Timeout == 0 || len(sv.suspends) > 0 {
		return
	}

	limit, idle := 1000*uint64(s.saver.Timeout), s.saverIdle()
	if idle >= limit {
		s.saverSet(true, false)
		return
	}

	sv.timer = time.AfterFunc(time.Duration(limit-idle)*time.Millisecond, func() {
		s.locked("screen saver timer", func() {
			s.saverArm()
			s.settle()
		})
	})
}

func (s *Server) saverInput() {
	s.saverSet(false, false)
}

func (s *Server) saverForget(c *client) {
	sv := &s.screenSaver
	sv.watchers = slices.DeleteFunc(sv.watchers, func(w saverWatch) bool { return w.c == c })

	if sv.owner == c {
		sv.owner = nil
	}

	if _, ok := sv.suspends[c]; ok {
		delete(sv.suspends, c)
		s.saverArm()
	}
}

func (c *client) ScreenSaverQueryVersion(q *proto.ScreenSaverQueryVersionRequest) (*proto.ScreenSaverQueryVersionReply, error) {
	return &proto.ScreenSaverQueryVersionReply{ServerMajorVersion: 1, ServerMinorVersion: 1}, nil
}

func (c *client) ScreenSaverQueryInfo(q *proto.ScreenSaverQueryInfoRequest) (*proto.ScreenSaverQueryInfoReply, error) {
	s := c.s

	if _, _, err := s.drawable(q.Drawable); err != nil {
		return nil, err
	}

	limit, idle := 1000*uint64(s.saver.Timeout), s.saverIdle()
	reply := &proto.ScreenSaverQueryInfoReply{State: proto.ScreenSaverStateDisabled, MsSinceUserInput: uint32(idle), Kind: s.saverKind()}

	switch {
	case s.screenSaver.active:
		reply.State = proto.ScreenSaverStateOn

		if limit != 0 {
			reply.MsUntilServer = uint32(idle - min(idle, limit))
		}
	case limit != 0:
		reply.State, reply.MsUntilServer = proto.ScreenSaverStateOff, uint32(limit-min(idle, limit))
	}

	for _, w := range s.screenSaver.watchers {
		if w.c == c {
			reply.EventMask = w.mask
		}
	}

	return reply, nil
}

func (c *client) ScreenSaverSelectInput(q *proto.ScreenSaverSelectInputRequest) error {
	sv := &c.s.screenSaver

	if _, _, err := c.s.drawable(q.Drawable); err != nil {
		return err
	}

	sv.watchers = slices.DeleteFunc(sv.watchers, func(w saverWatch) bool { return w.c == c })

	if q.EventMask != 0 {
		sv.watchers = append(sv.watchers, saverWatch{c: c, mask: q.EventMask})
	}

	return nil
}

func (c *client) ScreenSaverSetAttributes(q *proto.ScreenSaverSetAttributesRequest) error {
	sv := &c.s.screenSaver

	if _, _, err := c.s.drawable(q.Drawable); err != nil {
		return err
	}

	if sv.owner != nil && sv.owner != c {
		return bad(proto.BadAccess, 0)
	}

	if q.Class > proto.WindowClassInputOnly {
		return bad(proto.BadValue, uint32(q.Class))
	}

	if q.ValueMask >= proto.CWCursor<<1 {
		return bad(proto.BadValue, q.ValueMask)
	}

	sv.owner = c

	return nil
}

func (c *client) ScreenSaverUnsetAttributes(q *proto.ScreenSaverUnsetAttributesRequest) error {
	sv := &c.s.screenSaver

	if _, _, err := c.s.drawable(q.Drawable); err != nil {
		return err
	}

	if sv.owner == c {
		sv.owner = nil
	}

	return nil
}

func (c *client) ScreenSaverSuspend(q *proto.ScreenSaverSuspendRequest) error {
	sv := &c.s.screenSaver

	switch count := sv.suspends[c]; {
	case q.Suspend != 0:
		if sv.suspends == nil {
			sv.suspends = map[*client]int{}
		}

		sv.suspends[c] = count + 1
	case count > 1:
		sv.suspends[c] = count - 1
	case count == 1:
		delete(sv.suspends, c)
	}

	c.s.saverArm()

	return nil
}
