package iks

import (
	"strings"

	"github.com/gen2brain/iks/internal/proto"
)

func (s *Server) colormap(id proto.Colormap) error {
	if _, ok := s.res[uint32(id)].(*colormap); !ok {
		return bad(proto.BadColormap, uint32(id))
	}

	return nil
}

func rgb16(pixel uint32) (uint16, uint16, uint16) {
	return uint16(pixel>>16&0xff) * 0x101, uint16(pixel>>8&0xff) * 0x101, uint16(pixel&0xff) * 0x101
}

func (c *client) CreateColormap(q *proto.CreateColormapRequest) error {
	s := c.s

	if err := c.fresh(uint32(q.Mid)); err != nil {
		return err
	}

	if _, err := s.window(q.Window); err != nil {
		return err
	}

	if visualDepth(q.Visual) == 0 || q.Alloc != proto.ColormapAllocNone {
		return bad(proto.BadMatch, 0)
	}

	s.res[uint32(q.Mid)] = &colormap{id: q.Mid, visual: q.Visual}

	return nil
}

func (c *client) CopyColormapAndFree(q *proto.CopyColormapAndFreeRequest) error {
	if err := c.fresh(uint32(q.Mid)); err != nil {
		return err
	}

	src, ok := c.s.res[uint32(q.SrcCmap)].(*colormap)
	if !ok {
		return bad(proto.BadColormap, uint32(q.SrcCmap))
	}

	c.s.res[uint32(q.Mid)] = &colormap{id: q.Mid, visual: src.visual}

	return nil
}

func (c *client) FreeColormap(q *proto.FreeColormapRequest) error {
	if err := c.s.colormap(q.Cmap); err != nil {
		return err
	}

	if q.Cmap != colormapID {
		delete(c.s.res, uint32(q.Cmap))
	}

	return nil
}

func (c *client) InstallColormap(q *proto.InstallColormapRequest) error {
	return c.s.colormap(q.Cmap)
}

func (c *client) UninstallColormap(q *proto.UninstallColormapRequest) error {
	return c.s.colormap(q.Cmap)
}

func (c *client) ListInstalledColormaps(q *proto.ListInstalledColormapsRequest) (*proto.ListInstalledColormapsReply, error) {
	if _, err := c.s.window(q.Window); err != nil {
		return nil, err
	}

	return &proto.ListInstalledColormapsReply{Cmaps: []proto.Colormap{colormapID}}, nil
}

func (c *client) AllocColor(q *proto.AllocColorRequest) (*proto.AllocColorReply, error) {
	if err := c.s.colormap(q.Cmap); err != nil {
		return nil, err
	}

	pixel := uint32(q.Red>>8)<<16 | uint32(q.Green>>8)<<8 | uint32(q.Blue>>8)
	r, g, b := rgb16(pixel)

	return &proto.AllocColorReply{Red: r, Green: g, Blue: b, Pixel: pixel}, nil
}

func (c *client) AllocNamedColor(q *proto.AllocNamedColorRequest) (*proto.AllocNamedColorReply, error) {
	if err := c.s.colormap(q.Cmap); err != nil {
		return nil, err
	}

	pixel, ok := colorNames[strings.ToLower(q.Name)]
	if !ok {
		return nil, bad(proto.BadName, 0)
	}

	r, g, b := rgb16(pixel)

	return &proto.AllocNamedColorReply{Pixel: pixel, ExactRed: r, ExactGreen: g, ExactBlue: b, VisualRed: r, VisualGreen: g, VisualBlue: b}, nil
}

func (c *client) LookupColor(q *proto.LookupColorRequest) (*proto.LookupColorReply, error) {
	if err := c.s.colormap(q.Cmap); err != nil {
		return nil, err
	}

	pixel, ok := colorNames[strings.ToLower(q.Name)]
	if !ok {
		return nil, bad(proto.BadName, 0)
	}

	r, g, b := rgb16(pixel)

	return &proto.LookupColorReply{ExactRed: r, ExactGreen: g, ExactBlue: b, VisualRed: r, VisualGreen: g, VisualBlue: b}, nil
}

func (c *client) QueryColors(q *proto.QueryColorsRequest) (*proto.QueryColorsReply, error) {
	if err := c.s.colormap(q.Cmap); err != nil {
		return nil, err
	}

	reply := &proto.QueryColorsReply{Colors: make([]proto.Rgb, len(q.Pixels))}
	for i, pixel := range q.Pixels {
		reply.Colors[i].Red, reply.Colors[i].Green, reply.Colors[i].Blue = rgb16(pixel)
	}

	return reply, nil
}

func (c *client) FreeColors(q *proto.FreeColorsRequest) error {
	return c.s.colormap(q.Cmap)
}

func (c *client) StoreColors(q *proto.StoreColorsRequest) error {
	if err := c.s.colormap(q.Cmap); err != nil {
		return err
	}

	return bad(proto.BadAccess, 0)
}

func (c *client) StoreNamedColor(q *proto.StoreNamedColorRequest) error {
	if err := c.s.colormap(q.Cmap); err != nil {
		return err
	}

	return bad(proto.BadAccess, 0)
}

func (c *client) AllocColorCells(q *proto.AllocColorCellsRequest) (*proto.AllocColorCellsReply, error) {
	if err := c.s.colormap(q.Cmap); err != nil {
		return nil, err
	}

	return nil, bad(proto.BadAccess, 0)
}

func (c *client) AllocColorPlanes(q *proto.AllocColorPlanesRequest) (*proto.AllocColorPlanesReply, error) {
	if err := c.s.colormap(q.Cmap); err != nil {
		return nil, err
	}

	return nil, bad(proto.BadAccess, 0)
}
