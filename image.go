package iks

import (
	"encoding/binary"

	"github.com/gen2brain/iks/internal/proto"
)

func bitmapStride(width int) int {
	return (width + 31) / 32 * 4
}

func (c *client) PutImage(q *proto.PutImageRequest) error {
	p, g, err := c.s.painter(q.Drawable, q.Gc)
	if err != nil {
		return err
	}

	width, height, pad := int(q.Width), int(q.Height), int(q.LeftPad)
	depth := p.depth
	mask := depthMask(depth)
	stride, planes := bitmapStride(width+pad), 1

	switch q.Format {
	case proto.ImageFormatZPixmap:
		if q.Depth != depth || pad != 0 {
			return bad(proto.BadMatch, 0)
		}

		switch depth {
		case 1:
		case 4, 8:
			stride = (width + 3) &^ 3
		default:
			stride = width * 4
		}
	case proto.ImageFormatXYBitmap:
		if q.Depth != 1 || pad > 31 {
			return bad(proto.BadMatch, 0)
		}
	case proto.ImageFormatXYPixmap:
		if q.Depth != depth || pad > 31 {
			return bad(proto.BadMatch, 0)
		}

		planes = int(depth)
	default:
		return bad(proto.BadValue, uint32(q.Format))
	}

	if int64(len(q.Data)) < int64(stride)*int64(height)*int64(planes) {
		return proto.ErrLength
	}

	dx, dy := int(q.DstX), int(q.DstY)
	p.clip, p.bounded = p.clip.intersect(rectRegion(rect{p.ox + dx, p.oy + dy, p.ox + dx + width, p.oy + dy + height})), false

	need := p.local()
	if need.empty() {
		return nil
	}

	cols, rows := need.x1-need.x0, need.y1-need.y0
	buf := c.s.scratch(cols * rows)
	fg, bg := g.fg&mask, g.bg&mask

	for y := range rows {
		sy := need.y0 - dy + y
		out := buf[y*cols:][:cols]

		if q.Format == proto.ImageFormatZPixmap && (depth == 4 || depth == 8) {
			line := q.Data[sy*stride+need.x0-dx:]
			for x := range out {
				out[x] = uint32(line[x]) & mask
			}

			continue
		}

		if q.Format == proto.ImageFormatZPixmap && depth != 1 {
			line := q.Data[sy*stride+(need.x0-dx)*4:]
			for x := range out {
				out[x] = binary.LittleEndian.Uint32(line[x*4:]) & mask
			}

			continue
		}

		clear(out)

		for n := range planes {
			line := q.Data[(n*height+sy)*stride:]
			shift := planes - 1 - n

			for x := range out {
				sx := need.x0 - dx + x + pad
				out[x] |= uint32(line[sx/8]>>(sx%8)) & 1 << shift
			}
		}

		if q.Format == proto.ImageFormatXYBitmap {
			for x, v := range out {
				if v != 0 {
					out[x] = fg
				} else {
					out[x] = bg
				}
			}
		}
	}

	p.blit(buf, cols, need.x0, need.y0, cols, rows)

	return nil
}

func (c *client) GetImage(q *proto.GetImageRequest) (*proto.GetImageReply, error) {
	s := c.s

	cv, w, err := s.drawable(q.Drawable)
	if err != nil {
		return nil, err
	}

	if q.Format != proto.ImageFormatXYPixmap && q.Format != proto.ImageFormatZPixmap {
		return nil, bad(proto.BadValue, uint32(q.Format))
	}

	x, y, width, height := int(q.X), int(q.Y), int(q.Width), int(q.Height)
	area := rect{x, y, x + width, y + height}
	reply := &proto.GetImageReply{Depth: cv.depth}

	if w != nil {
		if w.class == proto.WindowClassInputOnly || !w.viewable() {
			return nil, bad(proto.BadMatch, 0)
		}

		border := int(w.border)
		if area.x0 < -border || area.y0 < -border || area.x1 > int(w.width)+border || area.y1 > int(w.height)+border {
			return nil, bad(proto.BadMatch, 0)
		}

		area = rect{area.x0 + w.ox, area.y0 + w.oy, area.x1 + w.ox, area.y1 + w.oy}
		reply.Depth, reply.Visual = w.depth, w.visual
	}

	if area.intersect(cv.bounds()) != area {
		return nil, bad(proto.BadMatch, 0)
	}

	depth := int(reply.Depth)
	planes := q.PlaneMask & depthMask(reply.Depth)
	at := func(px, py int) uint32 { return cv.pix[(area.y0+py)*cv.width+area.x0+px] & planes }

	switch {
	case q.Format == proto.ImageFormatZPixmap && depth == 1:
		stride := bitmapStride(width)
		reply.Data = make([]byte, stride*height)

		for py := range height {
			for px := range width {
				reply.Data[py*stride+px/8] |= byte(at(px, py)) << (px % 8)
			}
		}
	case q.Format == proto.ImageFormatZPixmap && (depth == 4 || depth == 8):
		stride := pad(width)
		reply.Data = make([]byte, stride*height)

		for py := range height {
			for px := range width {
				reply.Data[py*stride+px] = byte(at(px, py))
			}
		}
	case q.Format == proto.ImageFormatZPixmap:
		reply.Data = make([]byte, width*height*4)

		for py := range height {
			for px := range width {
				binary.LittleEndian.PutUint32(reply.Data[(py*width+px)*4:], at(px, py))
			}
		}
	default:
		stride := bitmapStride(width)

		for n := depth - 1; n >= 0; n-- {
			if planes&(1<<n) == 0 {
				continue
			}

			plane := make([]byte, stride*height)

			for py := range height {
				for px := range width {
					plane[py*stride+px/8] |= byte(at(px, py)>>n&1) << (px % 8)
				}
			}

			reply.Data = append(reply.Data, plane...)
		}
	}

	return reply, nil
}
