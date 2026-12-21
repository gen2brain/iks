## iks

`iks` is an X11 server in pure Go. No CGo, no dependencies.

It has no display of its own: the program that embeds it hands in connections, shows the screen and feeds in
the input. That is what SSH X11 forwarding needs on machines without an X server.

### Usage

```go
s := iks.New(iks.Config{Width: 1280, Height: 800, WindowManager: true})
defer s.Close()

go s.Serve(conn)

for range s.Updates() {
	s.Frame(func(pix []uint32, width, height int, damage image.Rectangle) {
		// show the damaged part of pix
	})
}
```

```go
s.Motion(x, y)
s.Button(1, true)
s.KeySym(0x61, true)
```

### License

MIT. The fonts in `fonts/` have their own licenses, in the `COPYING` files beside them.
