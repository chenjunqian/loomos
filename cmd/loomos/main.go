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
	"syscall"
	"text/tabwriter"
	"time"

	cordis "github.com/chenjunqian/cordis-go"
	gom "github.com/egoist/mygo"

	"loomos/internal/agentrt"
	"loomos/internal/host"
	loader "loomos/internal/loader/yaegi"
	"loomos/internal/logging"
	"loomos/internal/pluginmgr"
	renderer "loomos/internal/renderer/mygo"
	"loomos/internal/sessionstore"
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

	home, err := pluginmgr.DefaultRoot()
	if err != nil {
		log.Fatalf("loomos: resolve loomos home: %v", err)
	}
	logger, err := logging.New(logging.Options{
		Dir:      logging.DefaultRoot(home),
		Console:  os.Stderr,
		MinLevel: logging.LevelFromEnv(),
	})
	if err != nil {
		logger = logging.NewConsole(os.Stderr)
		logger.Warn("host", "file logging disabled", map[string]any{"error": err.Error()})
	}
	defer func() {
		logger.Info("host", "loomos stopped", nil)
		_ = logger.Close()
	}()
	restoreStdLog := logger.RedirectStandard()
	defer restoreStdLog()
	logger.Info("host", "loomos starting", map[string]any{
		"home": home,
		"logs": logging.DefaultRoot(home),
		"pid":  os.Getpid(),
	})

	root := cordis.New(cordis.WithBaseContext(ctx))
	defer root.Fiber().Dispose()
	h := host.New()
	h.SetStateRoot(home)
	h.SetLogger(logger)

	winCtl := newAppWindowController(h)
	h.SetWindowController(winCtl)
	h.SetURLOpener(func(raw string) error { return gom.Shell.OpenExternal(raw) })
	h.SetPathOpener(func(path string) error { return gom.Shell.OpenPath(path) })
	h.SetSecretBackend(newHostSecretBackend(home, logger))
	h.SetFolderPicker(func(ctx context.Context, title, defaultPath string) (string, bool, error) {
		if title == "" {
			title = "Select workspace folder"
		}
		parent := winCtl.MainWindow()
		paths, err := gom.Dialog.Open(gom.OpenDialogOptions{
			Parent:            parent,
			Title:             title,
			DefaultPath:       defaultPath,
			ButtonLabel:       "Select",
			Directory:         true,
			Multiple:          false,
			CreateDirectories: true,
		})
		if err != nil {
			return "", false, err
		}
		if len(paths) == 0 {
			return "", false, nil
		}
		return paths[0], true, nil
	})
	h.SetFilePicker(func(ctx context.Context, title string, multiple bool) ([]string, error) {
		if title == "" {
			title = "Attach files"
		}
		parent := winCtl.MainWindow()
		paths, err := gom.Dialog.Open(gom.OpenDialogOptions{
			Parent:      parent,
			Title:       title,
			ButtonLabel: "Attach",
			Directory:   false,
			Multiple:    multiple,
		})
		if err != nil {
			return nil, err
		}
		return paths, nil
	})
	h.SetClipboardWriter(func(text string) error {
		gom.Clipboard.WriteText(text)
		return nil
	})
	l := loader.New(root, h)

	coreLoaded, err := l.LoadCorePlugins(coreplugins.Core)
	if err != nil {
		fatal(logger, "load core plugins failed", err)
	}
	logger.Info("host", "core plugins loaded", map[string]any{"count": len(coreLoaded)})

	storeDir := *userPluginsDir
	if storeDir == "" {
		storeDir = pluginmgr.New(home).PluginsDir
	} else if abs, err := filepath.Abs(storeDir); err == nil {
		storeDir = abs
	}
	userLoaded, err := l.LoadUserPluginsDir(storeDir)
	if err != nil {
		fatal(logger, "load user plugins failed", err)
	}
	logger.Info("host", "user plugins loaded", map[string]any{
		"count": len(userLoaded),
		"dir":   storeDir,
	})

	store, err := sessionstore.New(sessionstore.DefaultRoot(home))
	if err != nil {
		fatal(logger, "open session store failed", err)
	}
	rt := agentrt.New(h, store)
	defer rt.Close()

	publishPlugins(h, l)
	for _, event := range []string{"loomos:plugin.loaded", "loomos:plugin.unloaded"} {
		h.OnListener(event, func(any) { publishPlugins(h, l) })
	}
	h.RegisterCommand("plugin.reload", func(ctx context.Context, args []any) (any, error) {
		if len(args) == 0 {
			return nil, fmt.Errorf("plugin.reload requires a plugin id")
		}
		id, _ := args[0].(string)
		return nil, l.Reload(id)
	})
	h.RegisterCommand("plugin.disable", func(ctx context.Context, args []any) (any, error) {
		if len(args) == 0 {
			return nil, fmt.Errorf("plugin.disable requires a plugin id")
		}
		id, _ := args[0].(string)
		return nil, l.Unload(id)
	})
	h.RegisterCommand("plugin.enable", func(ctx context.Context, args []any) (any, error) {
		if len(args) == 0 {
			return nil, fmt.Errorf("plugin.enable requires a plugin id")
		}
		id, _ := args[0].(string)
		if l.Get(id) != nil {
			return id, nil
		}
		dir := filepath.Join(storeDir, filepath.FromSlash(id))
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			lp, err := l.LoadDir(dir)
			if err != nil {
				return nil, err
			}
			return lp.Name, nil
		}
		return nil, fmt.Errorf("plugin %s is not available locally", id)
	})

	// Plugin unload hook used by plugins that expose a runtime unload action.
	h.OnListener("loomos:unload", func(payload any) {
		name, ok := payload.(string)
		if !ok || name == "" {
			return
		}
		go func() {
			if err := l.Unload(name); err != nil && !errors.Is(err, os.ErrNotExist) {
				logger.Warn("host", "unload plugin failed", map[string]any{
					"plugin": name,
					"error":  err.Error(),
				})
			}
		}()
	})

	// Startup renders the agent page when present, otherwise the default page.
	if h.HasPage("agent") {
		h.Navigate("agent")
	} else if id := h.DefaultPageID(); id != "" {
		h.Navigate(id)
	}

	r := renderer.New(h)

	invalidateCh := make(chan struct{}, 1)
	go func() {
		for range invalidateCh {
			// Coalesce bursts of host notifications into a single repaint.
			time.Sleep(8 * time.Millisecond)
			select {
			case <-invalidateCh:
			default:
			}
			winCtl.InvalidateAll()
		}
	}()
	h.OnChange(func() {
		select {
		case invalidateCh <- struct{}{}:
		default:
		}
	})

	gom.App.WhenReady(func() {
		w := gom.NewWindow(gom.WindowOptions{
			Title:   "loomos",
			Width:   960,
			Height:  640,
			Content: r.Content(),
		})
		winCtl.SetMain(w)
	})
	if err := gom.App.Run(); err != nil {
		fatal(logger, "mygo application failed", err)
	}
}

func fatal(logger *logging.Logger, message string, err error) {
	fields := map[string]any{}
	if err != nil {
		fields["error"] = err.Error()
	}
	logger.Error("host", message, fields)
	_ = logger.Close()
	os.Exit(1)
}

func publishPlugins(h *host.Host, l *loader.Loader) {
	names := l.Names()
	list := make([]any, 0, len(names))
	for _, id := range names {
		lp := l.Get(id)
		if lp == nil {
			continue
		}
		caps := make([]any, len(lp.Manifest.Capabilities))
		for i, c := range lp.Manifest.Capabilities {
			caps[i] = c
		}
		entry := map[string]any{
			"id":           id,
			"name":         lp.Manifest.Name,
			"version":      lp.Manifest.Version,
			"description":  lp.Manifest.Description,
			"display_name": lp.Manifest.DisplayName,
			"capabilities": caps,
			"contributes":  lp.Manifest.Contributes,
			"loaded":       true,
		}
		list = append(list, entry)
	}
	h.EnsureSignal("plugins.list", []any{})
	_ = h.SetSignalValue("plugins.list", list)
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
