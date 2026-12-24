// manbo carries the UDP of a local client to one server that runs Mimic, in
// Mimic's TCP-shaped segments. See ../../README.md.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"runtime"
	"syscall"

	"github.com/10ta/sing-box-ut/tools/manbo/internal/backend"
)

// version is set by the linker.
var version = "dev"

const compatible = "Mimic 0.7.1 and 0.7.2, no padding, no max-window"

const usage = `usage:
  manbo run   -listen 127.0.0.1:PORT -remote IP:PORT [options]
  manbo check -remote IP:PORT [options]
  manbo version
`

type config struct {
	listen  netip.AddrPort
	options backend.Options
	verbose bool
}

func main() {
	os.Exit(execute(os.Args[1:], os.Stdout, os.Stderr))
}

func execute(args []string, stdout, stderr io.Writer) int {
	command := ""
	if len(args) > 0 {
		command, args = args[0], args[1:]
	}
	var err error
	switch command {
	case "version":
		fmt.Fprintf(stdout, "manbo %s %s/%s %s\nspeaks: %s\n", version, runtime.GOOS, runtime.GOARCH, runtime.Version(), compatible)
		return 0
	case "check", "run":
		var c config
		c, err = parse(command, args, stderr)
		switch {
		case errors.Is(err, flag.ErrHelp):
			return 0
		case err != nil:
		case command == "check":
			return check(c, stdout)
		default:
			err = run(c, log.New(stderr, "", log.LstdFlags))
		}
	default:
		fmt.Fprint(stderr, usage)
		return 2
	}
	if err != nil {
		fmt.Fprintln(stderr, "manbo:", err)
		return 1
	}
	return 0
}

func parse(command string, args []string, stderr io.Writer) (config, error) {
	var (
		c              config
		listen, remote string
		mark           uint
	)
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&remote, "remote", "", "the server's `IP:PORT`, where Mimic has a filter for it")
	flags.StringVar(&c.options.Interface, "interface", "", "use this network interface instead of the routed one")
	flags.UintVar(&mark, "mark", 0, "routing mark of outgoing packets (Linux; on Android the default passes by the VPN)")
	flags.StringVar(&c.options.WinDivertDir, "windivert", "", "`folder` of WinDivert.dll and WinDivert64.sys (Windows; default: next to manbo)")
	if command == "run" {
		flags.StringVar(&listen, "listen", "", "local UDP entry, a loopback `IP:PORT`")
		flags.BoolVar(&c.verbose, "v", false, "log each path and, every 5 s, the counters")
	}
	if err := flags.Parse(args); err != nil {
		return c, err
	}
	if flags.NArg() > 0 {
		return c, fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	if mark > 0xffffffff {
		return c, errors.New("-mark does not fit 32 bits")
	}
	c.options.Mark = uint32(mark)
	var err error
	if c.options.Remote, err = endpoint("remote", remote); err != nil {
		return c, err
	}
	if addr := c.options.Remote.Addr(); addr.IsUnspecified() || addr.IsLoopback() || addr.IsMulticast() {
		return c, errors.New("-remote must be the address of another machine")
	}
	if command != "run" {
		return c, nil
	}
	if c.listen, err = endpoint("listen", listen); err != nil {
		return c, err
	}
	if !c.listen.Addr().IsLoopback() {
		return c, errors.New("-listen must be a loopback address: the entry has no authentication")
	}
	if c.listen.Addr().Is4() != c.options.Remote.Addr().Is4() {
		// Hachimi counts header bytes by the address family it dials.
		return c, errors.New("-listen and -remote must be of one address family (127.0.0.1 or [::1])")
	}
	return c, nil
}

func endpoint(name, value string) (netip.AddrPort, error) {
	if value == "" {
		return netip.AddrPort{}, fmt.Errorf("-%s is required", name)
	}
	parsed, err := netip.ParseAddrPort(value)
	if err != nil {
		return parsed, fmt.Errorf("-%s: %w (a literal IP address and a port)", name, err)
	}
	if parsed.Port() == 0 || parsed.Addr().Zone() != "" {
		return parsed, fmt.Errorf("-%s: needs a port and no zone", name)
	}
	return netip.AddrPortFrom(parsed.Addr().Unmap(), parsed.Port()), nil
}

func check(c config, stdout io.Writer) int {
	fmt.Fprintf(stdout, "manbo %s, speaks %s\n", version, compatible)
	fmt.Fprintln(stdout, "takes the resources of one connection for a moment, sends nothing")
	failed := 0
	for _, result := range backend.Inspect(c.options) {
		if result.Err != nil {
			failed = 1
			fmt.Fprintf(stdout, "FAIL  %s: %v\n", result.Name, result.Err)
			continue
		}
		fmt.Fprintf(stdout, "ok    %s: %s\n", result.Name, result.Detail)
	}
	fmt.Fprintln(stdout, "not checked: whether the server runs Mimic with a filter for this port, whether its version and options match, what the network lets through")
	return failed
}

func run(c config, logger *log.Logger) error {
	b, err := backend.New(c.options)
	if err != nil {
		return err
	}
	defer b.Close()
	local, err := b.Route()
	if err != nil {
		return err
	}
	conn, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(c.listen))
	if err != nil {
		return err
	}
	read, write := backend.RaiseBuffers(conn)

	r := newRelay(b, c.options.Remote, conn, logger.Printf, c.verbose)
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	failed := make(chan error, 1)
	go func() { failed <- r.run() }()
	logger.Printf("ready: %v -> %v, leaving from %v, local buffers %d/%d KiB; the server has not been contacted",
		c.listen, c.options.Remote, local, read>>10, write>>10)
	select {
	case s := <-signals:
		logger.Printf("%v, stopping", s)
		r.close()
		err = <-failed
	case err = <-failed:
		r.close()
	}
	logger.Printf("%s", r.summary())
	return err
}
