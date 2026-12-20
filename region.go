package iks

import (
	"slices"

	"github.com/gen2brain/iks/internal/proto"
)

type rect struct {
	x0, y0, x1, y1 int
}

func (r rect) empty() bool { return r.x0 >= r.x1 || r.y0 >= r.y1 }

func (r rect) intersect(o rect) rect {
	return rect{max(r.x0, o.x0), max(r.y0, o.y0), min(r.x1, o.x1), min(r.y1, o.y1)}
}

type band struct {
	y0, y1 int
	walls  []int
}

type region struct {
	bands []band
}

func rectRegion(r rect) region {
	if r.empty() {
		return region{}
	}

	return region{[]band{{r.y0, r.y1, []int{r.x0, r.x1}}}}
}

func unionRects(rects []rect) region {
	switch len(rects) {
	case 0:
		return region{}
	case 1:
		return rectRegion(rects[0])
	}

	half := len(rects) / 2

	return unionRects(rects[:half]).union(unionRects(rects[half:]))
}

func unionRegions(parts []region) region {
	switch len(parts) {
	case 0:
		return region{}
	case 1:
		return parts[0]
	}

	half := len(parts) / 2

	return unionRegions(parts[:half]).union(unionRegions(parts[half:]))
}

func wireRects(list []proto.Rectangle, dx, dy int) region {
	rects := make([]rect, len(list))
	for i, rc := range list {
		x, y := int(rc.X)+dx, int(rc.Y)+dy
		rects[i] = rect{x, y, x + int(rc.Width), y + int(rc.Height)}
	}

	return unionRects(rects)
}

func (r region) empty() bool { return len(r.bands) == 0 }

func (r *region) addRow(y int, walls []int) {
	if len(walls) == 0 {
		return
	}

	if n := len(r.bands); n > 0 && r.bands[n-1].y1 == y && slices.Equal(r.bands[n-1].walls, walls) {
		r.bands[n-1].y1 = y + 1
		return
	}

	r.bands = append(r.bands, band{y, y + 1, walls})
}

func combineWalls(a, b []int, op func(bool, bool) bool) []int {
	var out []int

	i, j := 0, 0
	inA, inB, cur := false, false, false

	for i < len(a) || j < len(b) {
		var x int

		if j >= len(b) || (i < len(a) && a[i] <= b[j]) {
			x = a[i]
		} else {
			x = b[j]
		}

		for i < len(a) && a[i] == x {
			inA = !inA
			i++
		}

		for j < len(b) && b[j] == x {
			inB = !inB
			j++
		}

		if next := op(inA, inB); next != cur {
			out = append(out, x)
			cur = next
		}
	}

	return out
}

func combine(a, b region, op func(bool, bool) bool) region {
	const inf = int(^uint(0) >> 1)

	var out region

	i, j := 0, 0
	y := -inf

	for i < len(a.bands) || j < len(b.bands) {
		top := inf

		if i < len(a.bands) {
			top = min(top, max(a.bands[i].y0, y))
		}

		if j < len(b.bands) {
			top = min(top, max(b.bands[j].y0, y))
		}

		bottom := inf

		pick := func(bands []band, k int) []int {
			if k >= len(bands) {
				return nil
			}

			if bands[k].y0 > top {
				bottom = min(bottom, bands[k].y0)
				return nil
			}

			bottom = min(bottom, bands[k].y1)

			return bands[k].walls
		}

		wa, wb := pick(a.bands, i), pick(b.bands, j)

		if walls := combineWalls(wa, wb, op); len(walls) > 0 {
			if n := len(out.bands); n > 0 && out.bands[n-1].y1 == top && slices.Equal(out.bands[n-1].walls, walls) {
				out.bands[n-1].y1 = bottom
			} else {
				out.bands = append(out.bands, band{top, bottom, walls})
			}
		}

		y = bottom

		if i < len(a.bands) && a.bands[i].y1 <= y {
			i++
		}

		if j < len(b.bands) && b.bands[j].y1 <= y {
			j++
		}
	}

	return out
}

func (r region) union(o region) region {
	if r.empty() {
		return o
	}

	if o.empty() {
		return r
	}

	return combine(r, o, func(a, b bool) bool { return a || b })
}

func (r region) single() (rect, bool) {
	if len(r.bands) != 1 || len(r.bands[0].walls) != 2 {
		return rect{}, false
	}

	bd := r.bands[0]

	return rect{bd.walls[0], bd.y0, bd.walls[1], bd.y1}, true
}

func (r *region) push(y0, y1 int, walls []int) {
	if len(walls) == 0 || y0 >= y1 {
		return
	}

	if n := len(r.bands); n > 0 && r.bands[n-1].y1 == y0 && slices.Equal(r.bands[n-1].walls, walls) {
		r.bands[n-1].y1 = y1
		return
	}

	r.bands = append(r.bands, band{y0, y1, walls})
}

func (r region) first(y int) int {
	i, _ := slices.BinarySearchFunc(r.bands, y, func(bd band, y int) int {
		if bd.y1 <= y {
			return -1
		}

		return 1
	})

	return i
}

func (r region) intersectRect(c rect) region {
	var out region

	for _, bd := range r.bands[r.first(c.y0):] {
		if bd.y0 >= c.y1 {
			break
		}

		var walls []int

		for k := 0; k+1 < len(bd.walls); k += 2 {
			if a, b := max(bd.walls[k], c.x0), min(bd.walls[k+1], c.x1); a < b {
				walls = append(walls, a, b)
			}
		}

		out.push(max(bd.y0, c.y0), min(bd.y1, c.y1), walls)
	}

	return out
}

func (r region) subtractRect(c rect) region {
	from := r.first(c.y0)
	if from == len(r.bands) || r.bands[from].y0 >= c.y1 {
		return r
	}

	out := region{make([]band, from, len(r.bands)+2)}
	copy(out.bands, r.bands[:from])

	to := from

	for ; to < len(r.bands) && r.bands[to].y0 < c.y1; to++ {
		bd := r.bands[to]

		var walls []int

		for k := 0; k+1 < len(bd.walls); k += 2 {
			a, b := bd.walls[k], bd.walls[k+1]

			if b <= c.x0 || a >= c.x1 {
				walls = append(walls, a, b)
				continue
			}

			if a < c.x0 {
				walls = append(walls, a, c.x0)
			}

			if b > c.x1 {
				walls = append(walls, c.x1, b)
			}
		}

		out.push(bd.y0, min(bd.y1, c.y0), bd.walls)
		out.push(max(bd.y0, c.y0), min(bd.y1, c.y1), walls)
		out.push(max(bd.y0, c.y1), bd.y1, bd.walls)
	}

	if to < len(r.bands) {
		out.push(r.bands[to].y0, r.bands[to].y1, r.bands[to].walls)
		out.bands = append(out.bands, r.bands[to+1:]...)
	}

	return out
}

func (r region) intersect(o region) region {
	if r.empty() || o.empty() {
		return region{}
	}

	if c, ok := o.single(); ok {
		return r.intersectRect(c)
	}

	if c, ok := r.single(); ok {
		return o.intersectRect(c)
	}

	return combine(r, o, func(a, b bool) bool { return a && b })
}

func (r region) subtract(o region) region {
	if r.empty() || o.empty() {
		return r
	}

	if c, ok := o.single(); ok {
		return r.subtractRect(c)
	}

	return combine(r, o, func(a, b bool) bool { return a && !b })
}

func (r region) translate(dx, dy int) region {
	if dx == 0 && dy == 0 || r.empty() {
		return r
	}

	out := region{make([]band, len(r.bands))}

	for i, bd := range r.bands {
		walls := make([]int, len(bd.walls))
		for k, x := range bd.walls {
			walls[k] = x + dx
		}

		out.bands[i] = band{bd.y0 + dy, bd.y1 + dy, walls}
	}

	return out
}

func (r region) rects() []rect {
	var out []rect

	for _, bd := range r.bands {
		for k := 0; k+1 < len(bd.walls); k += 2 {
			out = append(out, rect{bd.walls[k], bd.y0, bd.walls[k+1], bd.y1})
		}
	}

	return out
}

func (r region) bounds() rect {
	if r.empty() {
		return rect{}
	}

	b := rect{r.bands[0].walls[0], r.bands[0].y0, r.bands[0].walls[0], r.bands[len(r.bands)-1].y1}

	for _, bd := range r.bands {
		b.x0 = min(b.x0, bd.walls[0])
		b.x1 = max(b.x1, bd.walls[len(bd.walls)-1])
	}

	return b
}

func (r region) find(y int) (int, bool) {
	return slices.BinarySearchFunc(r.bands, y, func(bd band, y int) int {
		switch {
		case bd.y1 <= y:
			return -1
		case bd.y0 > y:
			return 1
		}

		return 0
	})
}

func (r region) row(y int) []int {
	i, found := r.find(y)
	if !found {
		return nil
	}

	return r.bands[i].walls
}

func (r region) contains(x, y int) bool {
	walls := r.row(y)

	for k := 0; k+1 < len(walls); k += 2 {
		if x >= walls[k] && x < walls[k+1] {
			return true
		}
	}

	return false
}

func (r region) equal(o region) bool {
	return slices.EqualFunc(r.bands, o.bands, func(a, b band) bool {
		return a.y0 == b.y0 && a.y1 == b.y1 && slices.Equal(a.walls, b.walls)
	})
}
