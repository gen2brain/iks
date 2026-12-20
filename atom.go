package iks

import (
	"github.com/gen2brain/iks/internal/proto"
)

var predefined = []string{
	"PRIMARY", "SECONDARY", "ARC", "ATOM", "BITMAP", "CARDINAL",
	"COLORMAP", "CURSOR", "CUT_BUFFER0", "CUT_BUFFER1", "CUT_BUFFER2", "CUT_BUFFER3",
	"CUT_BUFFER4", "CUT_BUFFER5", "CUT_BUFFER6", "CUT_BUFFER7", "DRAWABLE", "FONT",
	"INTEGER", "PIXMAP", "POINT", "RECTANGLE", "RESOURCE_MANAGER", "RGB_COLOR_MAP",
	"RGB_BEST_MAP", "RGB_BLUE_MAP", "RGB_DEFAULT_MAP", "RGB_GRAY_MAP", "RGB_GREEN_MAP", "RGB_RED_MAP",
	"STRING", "VISUALID", "WINDOW", "WM_COMMAND", "WM_HINTS", "WM_CLIENT_MACHINE",
	"WM_ICON_NAME", "WM_ICON_SIZE", "WM_NAME", "WM_NORMAL_HINTS", "WM_SIZE_HINTS", "WM_ZOOM_HINTS",
	"MIN_SPACE", "NORM_SPACE", "MAX_SPACE", "END_SPACE", "SUPERSCRIPT_X", "SUPERSCRIPT_Y",
	"SUBSCRIPT_X", "SUBSCRIPT_Y", "UNDERLINE_POSITION", "UNDERLINE_THICKNESS", "STRIKEOUT_ASCENT", "STRIKEOUT_DESCENT",
	"ITALIC_ANGLE", "X_HEIGHT", "QUAD_WIDTH", "WEIGHT", "POINT_SIZE", "RESOLUTION",
	"COPYRIGHT", "NOTICE", "FONT_NAME", "FAMILY_NAME", "FULL_NAME", "CAP_HEIGHT",
	"WM_CLASS", "WM_TRANSIENT_FOR",
}

func (s *Server) intern(name string) proto.Atom {
	if id, ok := s.atomIDs[name]; ok {
		return id
	}

	id := proto.Atom(len(s.atoms))
	s.atoms = append(s.atoms, name)
	s.atomIDs[name] = id

	return id
}

func (s *Server) atom(id proto.Atom) error {
	if id == 0 || int(id) >= len(s.atoms) {
		return bad(proto.BadAtom, uint32(id))
	}

	return nil
}

func (c *client) InternAtom(q *proto.InternAtomRequest) (*proto.InternAtomReply, error) {
	if q.OnlyIfExists {
		return &proto.InternAtomReply{Atom: c.s.atomIDs[q.Name]}, nil
	}

	return &proto.InternAtomReply{Atom: c.s.intern(q.Name)}, nil
}

func (c *client) GetAtomName(q *proto.GetAtomNameRequest) (*proto.GetAtomNameReply, error) {
	if err := c.s.atom(q.Atom); err != nil {
		return nil, err
	}

	return &proto.GetAtomNameReply{Name: c.s.atoms[q.Atom]}, nil
}
