package iks

import (
	"time"

	"github.com/gen2brain/iks/internal/proto"
)

func (s *Server) feed(in input) {
	s.syncInput()
	s.dpmsLevel(proto.DPMSDPMSModeOn)
	s.saverInput()
	s.enqueue(in)
}

func (c *client) TestGetVersion(q *proto.TestGetVersionRequest) (*proto.TestGetVersionReply, error) {
	return &proto.TestGetVersionReply{MajorVersion: 2, MinorVersion: 2}, nil
}

func (c *client) TestCompareCursor(q *proto.TestCompareCursorRequest) (*proto.TestCompareCursorReply, error) {
	s := c.s

	w, err := s.window(q.Window)
	if err != nil {
		return nil, err
	}

	var want *cursor

	switch q.Cursor {
	case proto.TestCursorNone:
	case proto.TestCursorCurrent:
		want = s.currentCursor()
	default:
		cu, ok := s.res[uint32(q.Cursor)].(*cursor)
		if !ok {
			return nil, bad(proto.BadCursor, uint32(q.Cursor))
		}

		want = cu
	}

	var have *cursor

	for at := w; at != nil && have == nil; at = at.parent {
		have = at.attr.cursor
	}

	if have == nil && q.Cursor == proto.TestCursorCurrent {
		have = s.arrow
	}

	return &proto.TestCompareCursorReply{Same: have == want}, nil
}

func (c *client) TestFakeInput(q *proto.TestFakeInputRequest) error {
	s := c.s

	var in input

	switch q.Type {
	case proto.EvKeyPress, proto.EvKeyRelease:
		if q.Detail < minKeycode || int(q.Detail) > maxKeycode {
			return bad(proto.BadValue, uint32(q.Detail))
		}

		in = input{kind: inputKey, detail: q.Detail, down: q.Type == proto.EvKeyPress}
	case proto.EvButtonPress, proto.EvButtonRelease:
		if q.Detail == 0 || int(q.Detail) > len(s.mouse.buttons) {
			return bad(proto.BadValue, uint32(q.Detail))
		}

		in = input{kind: inputButton, detail: q.Detail, down: q.Type == proto.EvButtonPress}
	case proto.EvMotionNotify:
		if q.Detail > 1 {
			return bad(proto.BadValue, uint32(q.Detail))
		}

		if q.Root != 0 {
			if _, err := s.window(q.Root); err != nil {
				return err
			}

			if q.Root != rootID {
				return bad(proto.BadValue, uint32(q.Root))
			}
		}

		in = input{kind: inputMotion, x: int(q.RootX), y: int(q.RootY)}
		if q.Detail == 1 {
			in.x, in.y = in.x+int(s.pointer.x), in.y+int(s.pointer.y)
		}
	default:
		return bad(proto.BadValue, uint32(q.Type))
	}

	if q.Deviceid != 0 {
		return bad(proto.BadValue, uint32(q.Deviceid))
	}

	if q.Time == 0 {
		s.feed(in)
		return nil
	}

	c.asleep = true

	time.AfterFunc(time.Duration(q.Time)*time.Millisecond, func() {
		s.locked("XTEST delay", func() {
			c.asleep = false
			s.grab.Broadcast()

			if !s.closed && !c.gone {
				s.feed(in)
				s.settle()
				s.refreshCursor()
			}
		})
	})

	return nil
}

func (c *client) TestGrabControl(q *proto.TestGrabControlRequest) error {
	c.impervious = q.Impervious
	c.s.grab.Broadcast()

	return nil
}
