package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/png"
	"log"
	"net"
	"os"
	"os/signal"
	"runtime/pprof"
	"strings"
	"syscall"
	"time"

	"github.com/gen2brain/iks"
)

func shot(server *iks.Server, name string) error {
	var img *image.NRGBA

	server.Frame(func(pix []uint32, width, height int, damage image.Rectangle) {
		img = image.NewNRGBA(image.Rect(0, 0, width, height))

		for i, v := range pix {
			img.Pix[i*4], img.Pix[i*4+1], img.Pix[i*4+2], img.Pix[i*4+3] = byte(v>>16), byte(v>>8), byte(v), 0xff
		}
	})

	cur := server.Cursor()
	px, py := server.Pointer()

	for y := range cur.Height {
		for x := range cur.Width {
			v := cur.Pix[y*cur.Width+x]
			at := image.Pt(px-cur.HotX+x, py-cur.HotY+y)

			if v>>24 != 0 && at.In(img.Rect) {
				i := img.PixOffset(at.X, at.Y)
				img.Pix[i], img.Pix[i+1], img.Pix[i+2] = byte(v>>16), byte(v>>8), byte(v)
			}
		}
	}

	f, err := os.Create(name)
	if err != nil {
		return err
	}

	if err := png.Encode(f, img); err != nil {
		f.Close()
		return err
	}

	return f.Close()
}

func control(server *iks.Server, name string) {
	f, err := os.Open(name)
	if err != nil {
		log.Print(err)
		return
	}

	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		args := strings.Fields(sc.Text())
		if len(args) == 0 {
			continue
		}

		var a, b int

		switch args[0] {
		case "motion":
			if _, err := fmt.Sscan(strings.Join(args[1:], " "), &a, &b); err == nil {
				server.Motion(a, b)
			}
		case "button", "key":
			if _, err := fmt.Sscan(strings.Join(args[1:], " "), &a, &b); err != nil {
				continue
			}

			if args[0] == "button" {
				server.Button(a, b != 0)
			} else {
				server.Key(a, b != 0)
			}
		case "keysym":
			if _, err := fmt.Sscanf(strings.Join(args[1:], " "), "%v %d", &a, &b); err == nil {
				server.KeySym(uint32(a), b != 0)
			}
		case "clipboard":
			server.SetClipboard(strings.Join(args[1:], " "))
		case "resize":
			if _, err := fmt.Sscan(strings.Join(args[1:], " "), &a, &b); err == nil {
				server.Resize(a, b)
			}
		case "sleep":
			if _, err := fmt.Sscan(strings.Join(args[1:], " "), &a); err == nil {
				time.Sleep(time.Duration(a) * time.Millisecond)
			}
		case "shot":
			if len(args) > 1 {
				if err := shot(server, args[1]); err != nil {
					log.Print(err)
				}
			}
		}
	}

	if err := sc.Err(); err != nil {
		log.Print(err)
	}
}

func main() {
	socket := flag.String("socket", "", "unix socket to listen on")
	display := flag.Int("display", -1, "display number: listen on /tmp/.X11-unix/X<n>")
	size := flag.String("size", "1024x768", "screen size")
	png := flag.String("shot", "", "PNG file written on SIGUSR1")
	script := flag.String("control", "", "file or FIFO with input commands: motion X Y, button N 0|1, key CODE 0|1, keysym SYM 0|1, resize W H, clipboard TEXT, sleep MS, shot FILE")
	verbose := flag.Bool("v", false, "log connections")
	trace := flag.Bool("trace", false, "log every request")
	manage := flag.Bool("wm", false, "run the built-in window manager")
	cpuProfile := flag.String("cpuprofile", "", "file for a CPU profile of the whole run")
	memProfile := flag.String("memprofile", "", "file for an allocation profile written at exit")
	flag.Parse()

	if *display >= 0 {
		*socket = fmt.Sprintf("/tmp/.X11-unix/X%d", *display)
	}

	var cfg iks.Config
	if _, err := fmt.Sscanf(*size, "%dx%d", &cfg.Width, &cfg.Height); err != nil || *socket == "" {
		flag.Usage()
		os.Exit(2)
	}

	ln, err := net.Listen("unix", *socket)
	if err != nil {
		log.Fatal(err)
	}

	if *cpuProfile != "" {
		f, err := os.Create(*cpuProfile)
		if err != nil {
			log.Fatal(err)
		}

		defer f.Close()

		if err := pprof.StartCPUProfile(f); err != nil {
			log.Fatal(err)
		}

		defer pprof.StopCPUProfile()
	}

	if *memProfile != "" {
		defer func() {
			f, err := os.Create(*memProfile)
			if err != nil {
				log.Print(err)
				return
			}

			defer f.Close()

			if err := pprof.Lookup("allocs").WriteTo(f, 0); err != nil {
				log.Print(err)
			}
		}()
	}

	cfg.WindowManager = *manage

	if *verbose {
		cfg.Clipboard = func(text string) { log.Printf("clipboard %q", text) }
	}

	if *trace {
		cfg.Trace = func(client int, request string, err error) {
			if err != nil {
				log.Printf("%d %s: %v", client, request, err)
			} else {
				log.Printf("%d %s", client, request)
			}
		}
	}

	server := iks.New(cfg)

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)

	go func() {
		<-stop
		ln.Close()
		server.Close()
	}()

	if *png != "" {
		dump := make(chan os.Signal, 1)
		signal.Notify(dump, syscall.SIGUSR1)

		go func() {
			for range dump {
				if err := shot(server, *png); err != nil {
					log.Print(err)
				}
			}
		}()
	}

	if *script != "" {
		go control(server, *script)
	}

	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}

			log.Print(err)
			time.Sleep(100 * time.Millisecond)

			continue
		}

		go func() {
			err := server.Serve(conn)
			if *verbose {
				log.Printf("client gone: %v", err)
			}
		}()
	}
}
