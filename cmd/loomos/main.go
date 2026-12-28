// Command loomos starts the host: it initializes cordis-go, loads embedded
// core plugins and user plugins from ~/.loomos/plugins, and opens the MyGo
// native window. It also provides the `loomos plugin ...` management CLI.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"text/tabwriter"

	cordis "github.com/chenjunqian/cordis-go"
	gom "github.com/egoist/mygo"

	"loomos/internal/host"
	loader "loomos/internal/loader/yaegi"
	"loomos/internal/pluginmgr"
	renderer "loomos/internal/renderer/mygo"
	coreplugins "loomos/plugins"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "plugin" {
		os.Exit(runPluginCLI(os.Args[2:], os.Stdout, os.Stderr))
	}

	userPluginsDir := flag.String("user-plugins", "", "override user plugin store directory (default ~/.loomos/plugins)")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	root := cordis.New(cordis.WithBaseContext(ctx))
	defer root.Fiber().Dispose()

	h := host.New()
	l := loader.New(root, h)

	if _, err := l.LoadCorePlugins(coreplugins.Core); err != nil {
		log.Fatalf("loomos: load core plugins: %v", err)
	}

	storeDir := *userPluginsDir
	if storeDir == "" {
		home, err := pluginmgr.DefaultRoot()
		if err != nil {
			log.Fatalf("loomos: resolve plugin store: %v", err)
		}
		storeDir = pluginmgr.New(home).PluginsDir
	} else if abs, err := filepath.Abs(storeDir); err == nil {
		storeDir = abs
	}
	if _, err := l.LoadUserPluginsDir(storeDir); err != nil {
		log.Fatalf("loomos: load user plugins from %s: %v", storeDir, err)
	}

	// Test hook used by the agent/hello plugins' unload buttons.
	h.OnListener("loomos:unload", func(payload any) {
		name, ok := payload.(string)
		if !ok || name == "" {
			return
		}
		go func() {
			if err := l.Unload(name); err != nil && !errors.Is(err, os.ErrNotExist) {
				log.Printf("loomos: unload plugin %s: %v", name, err)
			}
		}()
	})

	// Startup renders the agent page when present, then hello, then the shell.
	switch {
	case h.HasPage("agent"):
		h.Navigate("agent")
	case h.HasPage("hello"):
		h.Navigate("hello")
	default:
		if id := h.DefaultPageID(); id != "" {
			h.Navigate(id)
		}
	}

	r := renderer.New(h)

	var winMu sync.Mutex
	var win *gom.Window
	h.OnChange(func() {
		winMu.Lock()
		w := win
		winMu.Unlock()
		if w != nil {
			w.Invalidate()
		}
	})

	gom.App.WhenReady(func() {
		w := gom.NewWindow(gom.WindowOptions{
			Title:   "loomos",
			Width:   960,
			Height:  640,
			Content: r.Content(),
		})
		winMu.Lock()
		win = w
		winMu.Unlock()
	})
	if err := gom.App.Run(); err != nil {
		log.Fatal(err)
	}
}

func runPluginCLI(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printPluginUsage(stderr)
		return 2
	}
	home, err := pluginmgr.DefaultRoot()
	if err != nil {
		fmt.Fprintf(stderr, "loomos: %v\n", err)
		return 1
	}
	mgr := pluginmgr.New(home)

	switch args[0] {
	case "install":
		fs := flag.NewFlagSet("plugin install", flag.ContinueOnError)
		fs.SetOutput(stderr)
		ref := fs.String("ref", "", "git ref (branch, tag or commit) to check out")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if fs.NArg() != 1 {
			fmt.Fprintln(stderr, "usage: loomos plugin install <git-url|local-path> [--ref <ref>]")
			return 2
		}
		source := fs.Arg(0)
		var rec pluginmgr.Record
		if st, statErr := os.Stat(source); statErr == nil && st.IsDir() {
			rec, err = mgr.InstallLocal(source)
		} else {
			rec, err = mgr.InstallGit(source, *ref)
		}
		if err != nil {
			fmt.Fprintf(stderr, "loomos: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "installed %s (%s)\n", rec.ID, mgr.PluginsDir)
		return 0

	case "list":
		records, err := mgr.List()
		if err != nil {
			fmt.Fprintf(stderr, "loomos: %v\n", err)
			return 1
		}
		if len(records) == 0 {
			fmt.Fprintln(stdout, "no user plugins installed")
			return 0
		}
		tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tVERSION\tSOURCE\tREF\tCOMMIT")
		for _, rec := range records {
			ref := rec.Ref
			if ref == "" {
				ref = "-"
			}
			commit := rec.Commit
			if commit == "" {
				commit = "-"
			}
			version := rec.Version
			if version == "" {
				version = "-"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", rec.ID, version, rec.Source, ref, commit)
		}
		_ = tw.Flush()
		return 0

	case "uninstall":
		if len(args) != 2 {
			fmt.Fprintln(stderr, "usage: loomos plugin uninstall <plugin-id>")
			return 2
		}
		if err := mgr.Uninstall(args[1]); err != nil {
			fmt.Fprintf(stderr, "loomos: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "uninstalled %s\n", args[1])
		return 0

	case "update":
		if len(args) != 2 {
			fmt.Fprintln(stderr, "usage: loomos plugin update <plugin-id>")
			return 2
		}
		rec, err := mgr.Update(args[1])
		if err != nil {
			fmt.Fprintf(stderr, "loomos: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "updated %s\n", rec.ID)
		return 0

	case "help", "-h", "--help":
		printPluginUsage(stdout)
		return 0

	default:
		fmt.Fprintf(stderr, "loomos: unknown plugin command %q\n", args[0])
		printPluginUsage(stderr)
		return 2
	}
}

func printPluginUsage(w io.Writer) {
	fmt.Fprintln(w, `usage: loomos plugin <command> [args]

commands:
  install <git-url|local-path> [--ref <ref>]   install a plugin into ~/.loomos/plugins
  list                                         list installed user plugins
  update <plugin-id>                           reinstall/update an installed plugin
  uninstall <plugin-id>                        remove an installed plugin`)
}
