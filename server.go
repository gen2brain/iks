package iks

import (
	"cmp"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/gen2brain/iks/internal/proto"
)

const (
	maxScratch = 1 << 23
	maxWindows = 1 << 16
	maxNesting = 256

	maxProperties       = 256 << 20
	maxDeviceProperty   = 1 << 20
	maxDeviceProperties = 256
	maxHides            = 1024
	maxWork             = 1 << 28

	rootID     proto.Window   = 0x101
	colormapID proto.Colormap = 0x102
	overlayID  proto.Window   = 0x103
	visualID   proto.Visualid = 0x21
	argbVisual proto.Visualid = 0x22

	idMask     = 0x1fffff
	idShift    = 21
	maxClients = 256

	maxRequest    = 0xffff
	maxBigRequest = 0x400000

	cookieName = "MIT-MAGIC-COOKIE-1"
)

var ErrClosed = errors.New("iks: server closed")

var errFull = errors.New("iks: no free client slot")

const (
	flushTimeout = 2 * time.Second
	setupTimeout = 30 * time.Second
)

type Config struct {
	Width     int
	Height    int
	DPI       int
	Cookie    []byte
	Bell      func()
	Clipboard func(text string)
	Fault     func(err error)
	Trace     func(client int, request string, err error)

	WindowManager bool
}

type Server struct {
	mu           sync.Mutex
	grab         *sync.Cond
	grabber      *client
	cfg          Config
	start        time.Time
	clients      [maxClients]*client
	res          map[uint32]any
	atoms        []string
	atomIDs      map[string]proto.Atom
	root         *window
	sels         map[proto.Atom]*selection
	selWatch     []selectionWatch
	cursorWatch  []cursorWatch
	hides        []*client
	serials      uint32
	wm           *wm
	clip         *clipboard
	locals       []*local
	spare        []uint32
	shade        []float32
	stale        bool
	windows      int
	bell         chan struct{}
	arriving     map[net.Conn]struct{}
	ended        bool
	propBytes    int64
	sync         syncState
	stores       []*window
	soiled       []*canvas
	damages      []*damage
	pres         presentState
	overlay      *window
	overlayUsers []*client
	dpms         dpmsState
	screenSaver  saverState
	work         int64
	xiProps      [2][]*property
	rr           randr
	focus        focus
	saver        proto.GetScreenSaverReply
	pointer      struct{ x, y int16 }
	closed       bool
	fb           canvas
	pixels       int64
	faces        map[string]*face
	fontList     []fontName
	fixed        *font
	wide         *font
	keys         keyboard
	mouse        pointerControl
	in           inputState
	dirty        bool
	damage       rect
	updates      chan struct{}
	arrow        *cursor
	shown        *cursor
	anim         cursorAnim
}

func New(cfg Config) *Server {
	if cfg.Width <= 0 {
		cfg.Width = 1024
	}

	if cfg.Height <= 0 {
		cfg.Height = 768
	}

	cfg.Width, cfg.Height = min(cfg.Width, maxScreen), min(cfg.Height, maxScreen)

	if cfg.DPI <= 0 {
		cfg.DPI = 96
	}

	s := &Server{
		cfg:     cfg,
		start:   time.Now(),
		res:     map[uint32]any{},
		atomIDs: map[string]proto.Atom{},
		sels:    map[proto.Atom]*selection{},
	}

	s.grab = sync.NewCond(&s.mu)
	s.updates = make(chan struct{}, 1)
	s.keys = newKeyboard()
	s.mouse = pointerControl{buttons: []uint8{1, 2, 3, 4, 5, 6, 7, 8, 9}, numerator: 2, denominator: 1, threshold: 4}

	s.atoms = append(s.atoms, "")
	for _, name := range predefined {
		s.intern(name)
	}

	s.root = &window{
		id:     rootID,
		width:  uint16(cfg.Width),
		height: uint16(cfg.Height),
		depth:  24,
		class:  proto.WindowClassInputOutput,
		visual: visualID,
		mapped: true,
	}
	s.root.attr = defaultAttributes()
	s.root.attr.colormap = colormapID
	s.root.attr.back = background{kind: backPixel}
	s.root.visibility = visibilityNone
	s.in.window = s.root
	s.fb = newCanvas(cfg.Width, cfg.Height, 24)
	s.rr.use(cfg.Width, cfg.Height)
	s.rr.primary = outputID
	s.dirty = true
	s.res[uint32(rootID)] = s.root
	s.root.props = []*property{{name: s.intern("_XKB_RULES_NAMES"), typ: proto.AtomSTRING, format: 8, data: []byte("evdev\x00pc105\x00us\x00\x00\x00")}}
	s.startSync()
	s.res[uint32(colormapID)] = &colormap{id: colormapID, visual: visualID}
	s.focus = focus{window: proto.Window(proto.InputFocusPointerRoot), revertTo: proto.InputFocusPointerRoot}
	s.settle()

	if cfg.WindowManager {
		s.startWM()
		s.settle()
	}

	if cfg.Clipboard != nil {
		s.startClipboard()
	}

	if cfg.Bell != nil {
		s.bell = make(chan struct{}, 1)

		go func() {
			for range s.bell {
				cfg.Bell()
			}
		}()
	}

	s.announce()

	return s
}

func (s *Server) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.clip != nil && !s.closed {
		close(s.clip.wake)
	}

	if s.bell != nil && !s.closed {
		close(s.bell)
	}

	s.closed = true

	if s.sync.timer != nil {
		s.sync.timer.Stop()
	}

	if s.pres.timer != nil {
		s.pres.timer.Stop()
	}

	if s.screenSaver.timer != nil {
		s.screenSaver.timer.Stop()
	}

	if s.anim.timer != nil {
		s.anim.timer.Stop()
	}

	for _, c := range s.clients {
		if c != nil && !c.gone && c.conn != nil {
			c.hangup()
		}
	}

	for conn := range s.arriving {
		go conn.Close()
	}

	if !s.ended {
		s.ended = true
		close(s.updates)
	}
}

func (s *Server) arrive(conn net.Conn, coming bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !coming {
		delete(s.arriving, conn)
		return true
	}

	if s.closed {
		return false
	}

	if s.arriving == nil {
		s.arriving = map[net.Conn]struct{}{}
	}

	s.arriving[conn] = struct{}{}

	return true
}

func (s *Server) ticks() uint64 {
	return uint64(max(time.Since(s.start).Milliseconds(), 1))
}

func (s *Server) now() proto.Timestamp {
	return max(proto.Timestamp(s.ticks()), 1)
}

func (s *Server) stamp(t proto.Timestamp) uint64 {
	now := s.ticks()
	if t == proto.TimeCurrentTime {
		return now
	}

	v := now&^0xffffffff | uint64(t)

	switch {
	case v > now+1<<31 && v >= 1<<32:
		v -= 1 << 32
	case v+1<<31 < now:
		v += 1 << 32
	}

	return v
}

func pad(n int) int { return (n + 3) &^ 3 }

func (s *Server) Serve(conn net.Conn) error {
	defer conn.Close()

	if !s.arrive(conn, true) {
		return ErrClosed
	}

	c, err := s.accept(conn)
	s.arrive(conn, false)

	if err != nil {
		return err
	}

	go c.write(conn)

	err = c.read()

	s.mu.Lock()
	fault := s.try("the disconnect", func() { s.remove(c) })
	s.mu.Unlock()

	if fault != nil {
		s.mu.Lock()

		if slot := c.base >> idShift; s.clients[slot] == c && !c.retained {
			fault = errors.Join(fault, s.try("the cleanup", func() { s.release(c) }))
		}

		s.mu.Unlock()
	}

	s.faulted(fault)

	select {
	case <-c.done:
	case <-time.After(flushTimeout):
		conn.Close()
		<-c.done
	}

	if errors.Is(err, io.EOF) {
		err = nil
	}

	return errors.Join(err, fault)
}

func (s *Server) try(what string, f func()) (err error) {
	defer func() {
		s.announce()

		if v := recover(); v != nil {
			s.rescue()
			err = fmt.Errorf("iks: panic in %s: %v\n%s", what, v, debug.Stack())
		}
	}()

	s.work = 0
	f()

	return nil
}

func (s *Server) spend(r rect) bool {
	if !r.empty() {
		s.work += int64(r.x1-r.x0) * int64(r.y1-r.y0)
	}

	return s.work <= maxWork
}

func (s *Server) rescue() {
	defer func() { recover() }()

	for _, l := range s.locals {
		l.busy = false
	}

	if g := s.in.pointerGrab; g != nil && g.c.local != nil {
		s.ungrabPointer()
	}

	if g := s.in.keyGrab; g != nil && g.c.local != nil {
		s.ungrabKeyboard()
	}
}

func (s *Server) faulted(err error) {
	switch {
	case err == nil:
	case s.cfg.Fault != nil:
		s.cfg.Fault(err)
	default:
		log.Print(err)
	}
}

func (s *Server) locked(what string, f func()) {
	s.mu.Lock()
	err := s.try(what, f)
	s.mu.Unlock()

	s.faulted(err)
}

func (s *Server) refuse(conn net.Conn, order proto.Order, reason string) error {
	w := proto.NewWriter(order)
	w.Begin()
	(&proto.SetupFailed{ProtocolMajorVersion: 11, Length: uint16(pad(len(reason)) / 4), Reason: reason}).Write(w)
	w.Align(4)
	conn.Write(w.B)

	return errors.New("iks: connection refused: " + reason)
}

func (s *Server) accept(conn net.Conn) (*client, error) {
	conn.SetReadDeadline(time.Now().Add(setupTimeout))
	defer conn.SetReadDeadline(time.Time{})

	head := make([]byte, 12)
	if _, err := io.ReadFull(conn, head); err != nil {
		return nil, err
	}

	var order proto.Order

	switch head[0] {
	case 'l':
		order = binary.LittleEndian
	case 'B':
		order = binary.BigEndian
	default:
		return nil, errors.New("iks: not an X11 connection")
	}

	nameLen, dataLen := int(order.Uint16(head[6:])), int(order.Uint16(head[8:]))

	auth := make([]byte, pad(nameLen)+pad(dataLen))
	if _, err := io.ReadFull(conn, auth); err != nil {
		return nil, err
	}

	if major := order.Uint16(head[2:]); major != 11 {
		return nil, s.refuse(conn, order, "unsupported protocol version")
	}

	if s.cfg.Cookie != nil {
		name, data := auth[:nameLen], auth[pad(nameLen):pad(nameLen)+dataLen]
		if string(name) != cookieName || subtle.ConstantTimeCompare(data, s.cfg.Cookie) != 1 {
			return nil, s.refuse(conn, order, "Authorization required, but no authorization protocol specified")
		}
	}

	c, err := s.admit(conn, order)
	if errors.Is(err, errFull) {
		return nil, s.refuse(conn, order, "Maximum number of clients reached")
	}

	return c, err
}

func (s *Server) admit(conn net.Conn, order proto.Order) (*client, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return nil, ErrClosed
	}

	slot := 0

	for i := 1; i < clipSlot; i++ {
		if s.clients[i] == nil {
			slot = i
			break
		}
	}

	if slot == 0 {
		return nil, errFull
	}

	c := &client{
		s:     s,
		conn:  conn,
		order: order,
		base:  uint32(slot) << idShift,
		w:     proto.NewWriter(order),
		wake:  make(chan struct{}, 1),
		room:  make(chan struct{}, 1),
		done:  make(chan struct{}),
	}
	s.clients[slot] = c

	c.w.Begin()
	s.setup(c).Write(c.w)
	order.PutUint16(c.w.B[6:], uint16((len(c.w.B)-8)/4))
	c.flush()

	return c, nil
}

func (s *Server) internal(slot uint32, handle func(proto.Event), accept func(proto.Event) bool) *client {
	c := &client{
		s: s, order: binary.LittleEndian, base: slot << idShift, w: proto.NewWriter(binary.LittleEndian),
		local: &local{handle: handle, accept: accept},
	}

	s.clients[slot] = c
	s.locals = append(s.locals, c.local)

	return c
}

func (s *Server) ring() {
	if s.bell == nil || s.closed {
		return
	}

	select {
	case s.bell <- struct{}{}:
	default:
	}
}

func (s *Server) weights(n int) []float32 {
	if n > maxScratch {
		return make([]float32, n)
	}

	if cap(s.shade) < n {
		s.shade = make([]float32, n)
	}

	clear(s.shade[:n])

	return s.shade[:n]
}

func (s *Server) scratch(n int) []uint32 {
	if n > maxScratch {
		return make([]uint32, n)
	}

	if cap(s.spare) < n {
		s.spare = make([]uint32, n)
	}

	return s.spare[:n]
}

func (s *Server) mm(pixels int) uint16 {
	return uint16((pixels*254 + s.cfg.DPI*5) / (s.cfg.DPI * 10))
}

func (s *Server) setup(c *client) *proto.Setup {
	mmWidth, mmHeight := s.screenMM()

	return &proto.Setup{
		Status:                   1,
		ProtocolMajorVersion:     11,
		ProtocolMinorVersion:     0,
		ReleaseNumber:            1,
		ResourceIdBase:           c.base,
		ResourceIdMask:           idMask,
		MaximumRequestLength:     maxRequest,
		ImageByteOrder:           proto.ImageOrderLSBFirst,
		BitmapFormatBitOrder:     proto.ImageOrderLSBFirst,
		BitmapFormatScanlineUnit: 32,
		BitmapFormatScanlinePad:  32,
		MinKeycode:               8,
		MaxKeycode:               255,
		Vendor:                   "iks",
		PixmapFormats: []proto.Format{
			{Depth: 1, BitsPerPixel: 1, ScanlinePad: 32},
			{Depth: 4, BitsPerPixel: 8, ScanlinePad: 32},
			{Depth: 8, BitsPerPixel: 8, ScanlinePad: 32},
			{Depth: 24, BitsPerPixel: 32, ScanlinePad: 32},
			{Depth: 32, BitsPerPixel: 32, ScanlinePad: 32},
		},
		Roots: []proto.Screen{{
			Root:                rootID,
			DefaultColormap:     colormapID,
			WhitePixel:          0xffffff,
			BlackPixel:          0,
			CurrentInputMasks:   s.root.allMasks(),
			WidthInPixels:       s.root.width,
			HeightInPixels:      s.root.height,
			WidthInMillimeters:  mmWidth,
			HeightInMillimeters: mmHeight,
			MinInstalledMaps:    1,
			MaxInstalledMaps:    1,
			RootVisual:          visualID,
			BackingStores:       proto.BackingStoreNotUseful,
			RootDepth:           24,
			AllowedDepths: []proto.Depth{
				{Depth: 24, Visuals: []proto.Visualtype{{
					VisualId:        visualID,
					Class:           proto.VisualClassTrueColor,
					BitsPerRgbValue: 8,
					ColormapEntries: 256,
					RedMask:         0xff0000,
					GreenMask:       0x00ff00,
					BlueMask:        0x0000ff,
				}}},
				{Depth: 1},
				{Depth: 4},
				{Depth: 8},
				{Depth: 32, Visuals: []proto.Visualtype{{
					VisualId:        argbVisual,
					Class:           proto.VisualClassTrueColor,
					BitsPerRgbValue: 8,
					ColormapEntries: 256,
					RedMask:         0xff0000,
					GreenMask:       0x00ff00,
					BlueMask:        0x0000ff,
				}}},
			},
		}},
	}
}

func (s *Server) remove(c *client) {
	if c.gone {
		return
	}

	c.gone = true
	close(c.wake)

	if s.grabber == c {
		s.grabber = nil
		s.grab.Broadcast()
	}

	s.unwatch(c, nil)

	for atom, sel := range s.sels {
		if sel.client == c {
			s.selectionNotify(atom, sel, proto.XFixesSelectionEventSelectionClientClose)
			sel.client, sel.owner = nil, nil
		}
	}

	s.releaseGrabs(c)
	s.xkbReset(c)
	s.rrForget(c)
	s.syncForget(c)
	s.dpmsForget(c)
	s.saverForget(c)
	s.unselect(s.root, c)

	if c.closeDown != proto.CloseDownDestroyAll {
		c.retained = true
	} else {
		s.release(c)
	}

	s.resumeWM()
	s.settle()
}

func (s *Server) release(c *client) {
	s.restoreSaveSet(c)
	s.compositeForget(c)

	var tops []*window

	for id, r := range s.res {
		if w, ok := r.(*window); ok && id&^idMask == c.base && (w.parent == nil || uint32(w.parent.id)&^idMask != c.base) {
			tops = append(tops, w)
		}
	}

	slices.SortFunc(tops, func(a, b *window) int { return cmp.Compare(a.id, b.id) })

	for _, w := range tops {
		s.destroy(w)
	}

	for id := range s.res {
		if id&^idMask == c.base {
			s.drop(id)
		}
	}

	s.presentRun()

	s.clients[c.base>>idShift] = nil
}

func (s *Server) owner(id uint32) *client {
	return s.clients[id>>idShift&(maxClients-1)]
}
