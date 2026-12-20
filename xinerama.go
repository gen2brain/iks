package iks

import (
	"github.com/gen2brain/iks/internal/proto"
)

func (c *client) XineramaQueryVersion(q *proto.XineramaQueryVersionRequest) (*proto.XineramaQueryVersionReply, error) {
	return &proto.XineramaQueryVersionReply{Major: 1, Minor: 1}, nil
}

func (c *client) XineramaGetState(q *proto.XineramaGetStateRequest) (*proto.XineramaGetStateReply, error) {
	if _, err := c.s.window(q.Window); err != nil {
		return nil, err
	}

	return &proto.XineramaGetStateReply{State: 1, Window: q.Window}, nil
}

func (c *client) XineramaGetScreenCount(q *proto.XineramaGetScreenCountRequest) (*proto.XineramaGetScreenCountReply, error) {
	if _, err := c.s.window(q.Window); err != nil {
		return nil, err
	}

	return &proto.XineramaGetScreenCountReply{ScreenCount: 1, Window: q.Window}, nil
}

func (c *client) XineramaGetScreenSize(q *proto.XineramaGetScreenSizeRequest) (*proto.XineramaGetScreenSizeReply, error) {
	s := c.s

	if _, err := s.window(q.Window); err != nil {
		return nil, err
	}

	if q.Screen != 0 {
		return nil, bad(proto.BadValue, q.Screen)
	}

	return &proto.XineramaGetScreenSizeReply{Width: uint32(s.root.width), Height: uint32(s.root.height), Window: q.Window}, nil
}

func (c *client) XineramaIsActive(q *proto.XineramaIsActiveRequest) (*proto.XineramaIsActiveReply, error) {
	return &proto.XineramaIsActiveReply{State: 1}, nil
}

func (c *client) XineramaQueryScreens(q *proto.XineramaQueryScreensRequest) (*proto.XineramaQueryScreensReply, error) {
	root := c.s.root

	return &proto.XineramaQueryScreensReply{ScreenInfo: []proto.XineramaScreenInfo{{Width: root.width, Height: root.height}}}, nil
}
