package main

import (
	"errors"
	"flag"
	"fmt"
	"image"
	"image/png"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gen2brain/iks"
)

func shot(server *iks.Server, name string) error {
	var img *image.NRGBA

	server.Frame(func(pix []uint32, width, height int) {
		img = image.NewNRGBA(image.Rect(0, 0, width, height))

		for i, v := range pix {
			img.Pix[i*4], img.Pix[i*4+1], img.Pix[i*4+2], img.Pix[i*4+3] = byte(v>>16), byte(v>>8), byte(v), 0xff
		}
	})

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

func main() {
	socket := flag.String("socket", "", "unix socket to listen on")
	display := flag.Int("display", -1, "display number: listen on /tmp/.X11-unix/X<n>")
	size := flag.String("size", "1024x768", "screen size")
	png := flag.String("shot", "", "PNG file written on SIGUSR1")
	verbose := flag.Bool("v", false, "log connections")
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
