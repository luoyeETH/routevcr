package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"

	"github.com/luoyeETH/routevcr/internal/config"
	"github.com/luoyeETH/routevcr/internal/demo"
	"github.com/luoyeETH/routevcr/internal/server"
	"github.com/luoyeETH/routevcr/internal/vcr"
)

// Version is overridden at release build time via -ldflags.
var Version = "0.3.4"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stderr)
		return 2
	}

	switch args[0] {
	case "serve":
		return cmdServe(args[1:], stdout, stderr)
	case "check-config":
		return cmdCheckConfig(args[1:], stdout, stderr)
	case "cassettes":
		return cmdCassettes(args[1:], stdout, stderr)
	case "demo":
		return cmdDemo(args[1:], stdout, stderr)
	case "version", "-v", "--version":
		fmt.Fprintf(stdout, "routevcr %s\n", Version)
		return 0
	case "help", "-h", "--help":
		printUsage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown command %q\n\n", args[0])
		printUsage(stderr)
		return 2
	}
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, `routevcr — Single-Binary Go Multi-Model Router, Budget Breaker & SSE VCR Proxy

Usage:
  routevcr <command> [flags]

Commands:
  serve           Start the HTTP LLM gateway, Prometheus /metrics, and /ui inspector
  check-config    Validate a YAML or JSON routevcr configuration file
  cassettes       List or inspect recorded VCR cassettes (list | inspect)
  demo            Run a self-contained local failover, VCR replay, and budget showcase
  version         Print version information

Run 'routevcr <command> -h' for command-specific flags.
`)
}

func cmdServe(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "", "path to YAML or JSON config file")
	listen := fs.String("listen", "", "override server listen address (e.g. :8080)")
	vcrMode := fs.String("vcr-mode", "", "override VCR mode (passthrough|record|replay)")
	cassetteDir := fs.String("cassette-dir", "", "override VCR cassette directory")

	if err := fs.Parse(args); err != nil {
		return 2
	}

	var (
		cfg *config.Config
		err error
	)
	if *cfgPath != "" {
		cfg, err = config.LoadFile(*cfgPath)
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
	} else {
		cfg = &config.Config{
			VCR: config.VCRConfig{Mode: config.VCRReplay},
		}
		cfg.ApplyDefaults()
	}

	if *listen != "" {
		cfg.Server.Listen = *listen
	}
	if *vcrMode != "" {
		cfg.VCR.Mode = config.VCRMode(*vcrMode)
	}
	if *cassetteDir != "" {
		cfg.VCR.CassetteDir = *cassetteDir
	}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}

	gw, err := server.New(cfg)
	if err != nil {
		fmt.Fprintf(stderr, "error initializing gateway: %v\n", err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	fmt.Fprintf(stdout, "routevcr %s listening on %s (vcr=%s providers=%d routes=%d ui=%s metrics=%s)\n",
		Version, cfg.Server.Listen, cfg.VCR.Mode, len(cfg.Providers), len(cfg.Routes), cfg.UI.Path, cfg.Telemetry.MetricsPath)

	if err := gw.ListenAndServe(ctx); err != nil {
		fmt.Fprintf(stderr, "server error: %v\n", err)
		return 1
	}
	return 0
}

func cmdCheckConfig(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check-config", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "", "path to YAML or JSON config file")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	path := *cfgPath
	if path == "" && fs.NArg() > 0 {
		path = fs.Arg(0)
	}
	if path == "" {
		fmt.Fprintln(stderr, "error: -config <path> is required")
		return 2
	}

	cfg, err := config.LoadFile(path)
	if err != nil {
		fmt.Fprintf(stderr, "config invalid: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "config valid: %s (listen=%s providers=%d routes=%d keys=%d vcr=%s)\n",
		path, cfg.Server.Listen, len(cfg.Providers), len(cfg.Routes), len(cfg.Budgets.Keys), cfg.VCR.Mode)
	return 0
}

func cmdCassettes(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: routevcr cassettes <list|inspect> [flags]")
		return 2
	}

	switch args[0] {
	case "list":
		fs := flag.NewFlagSet("cassettes list", flag.ContinueOnError)
		fs.SetOutput(stderr)
		dir := fs.String("dir", "./cassettes", "cassette directory")
		asJSON := fs.Bool("json", false, "output JSON")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		store := vcr.NewStore(*dir)
		list, err := store.List()
		if err != nil {
			fmt.Fprintf(stderr, "error listing cassettes: %v\n", err)
			return 1
		}
		if *asJSON {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(list)
			return 0
		}
		if len(list) == 0 {
			fmt.Fprintf(stdout, "no cassettes found in %s\n", *dir)
			return 0
		}
		tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "KEY\tPATH\tPROVIDER\tMODEL\tMODE\tCHUNKS\tTOKENS\tSTATUS")
		for _, c := range list {
			mode := "json"
			if c.IsSSE {
				mode = "sse"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%d\t%d\t%d\n",
				c.Key, c.Path, c.Provider, c.Model, mode, c.ChunkCount, c.TotalTok, c.Status)
		}
		_ = tw.Flush()
		return 0

	case "inspect":
		fs := flag.NewFlagSet("cassettes inspect", flag.ContinueOnError)
		fs.SetOutput(stderr)
		dir := fs.String("dir", "./cassettes", "cassette directory")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if fs.NArg() == 0 {
			fmt.Fprintln(stderr, "error: cassette key is required")
			return 2
		}
		key := strings.TrimSuffix(fs.Arg(0), ".json")
		store := vcr.NewStore(*dir)
		c, err := store.Load(key)
		if err != nil {
			if errors.Is(err, vcr.ErrCassetteNotFound) {
				fmt.Fprintf(stderr, "cassette %q not found in %s\n", key, *dir)
			} else {
				fmt.Fprintf(stderr, "error inspecting cassette: %v\n", err)
			}
			return 1
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(c)
		return 0

	default:
		fmt.Fprintf(stderr, "unknown cassettes subcommand %q (expected list or inspect)\n", args[0])
		return 2
	}
}

func cmdDemo(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	fs.SetOutput(stderr)
	keep := fs.String("keep-cassettes", "", "optional directory to retain recorded demo cassettes")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if err := demo.Run(demo.Options{Out: stdout, KeepCassettes: *keep}); err != nil {
		fmt.Fprintf(stderr, "demo failed: %v\n", err)
		return 1
	}
	return 0
}
