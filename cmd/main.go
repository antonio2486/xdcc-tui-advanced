package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"xdcc-cli/config"
	"xdcc-cli/history"

	"github.com/charmbracelet/x/term"

	"xdcc-cli/accounts"
	"xdcc-cli/logx"
	"xdcc-cli/results"
	"xdcc-cli/search"
	"xdcc-cli/servers"
	"xdcc-cli/ui"
	"xdcc-cli/ui/theme"
	xdcc "xdcc-cli/xdcc"
)

const exitInterrupted = 130

var searchEngine *search.ProviderAggregator

func init() {
	searchEngine = search.NewProviderAggregator(
		&search.XdccEuProvider{},
		&search.XdccRocksProvider{},
	)
}

func formatSize(size int64) string { return ui.FormatSize(size) }

// addLogFlag adds the --log option shared by all commands.
func addLogFlag(fs *flag.FlagSet) *string {
	return fs.String("log", logx.DefaultPath(), "log file (empty string to disable)")
}

// addServersFlag adds the option pointing to the servers file.
func addServersFlag(fs *flag.FlagSet) *string {
	return fs.String("servers", servers.DefaultPath(), "known servers with optional registered nick (JSON, chmod 600)")
}

// loadServers reads the servers file, importing accounts.json the first time.
func loadServers(path string) *servers.List {
	l, migrated, err := servers.LoadOrMigrate(path, accounts.DefaultPath())
	if err != nil {
		fmt.Fprintln(os.Stderr, "ERROR:", err)
		os.Exit(1)
	}
	if migrated {
		fmt.Printf("imported %s into %s\n", accounts.DefaultPath(), path)
	}
	return l
}

// recordNetworks adds the networks of a search to the servers file (S-2).
func recordNetworks(path string, items []search.XdccFileInfo) {
	l, _, err := servers.LoadOrMigrate(path, accounts.DefaultPath())
	if err != nil {
		logx.Printf("search", "WARNING: servers file not updated: %v", err)
		return
	}
	nets := make([]string, 0, len(items))
	for _, f := range items {
		nets = append(nets, f.URL.Network)
	}
	if added := l.MergeFromResults(nets, time.Now()); added > 0 {
		logx.Printf("search", "%d new servers added to %s", added, path)
	}
	if err := servers.Save(path, l); err != nil {
		logx.Printf("search", "WARNING: servers file not updated: %v", err)
	}
}

// addResultsFlag adds the option pointing to the saved search results.
func addResultsFlag(fs *flag.FlagSet) *string {
	return fs.String("results", results.DefaultPath(), "file where the last search results are saved (used by IDs)")
}

func openLog(path string) {
	if err := logx.Open(path); err != nil {
		fmt.Fprintf(os.Stderr, "cannot open log file %s: %v (continuing without it)\n", path, err)
	}
}

func execSearch(args []string) {
	searchCmd := flag.NewFlagSet("search", flag.ExitOnError)
	serversPath := addServersFlag(searchCmd)
	logPath := addLogFlag(searchCmd)
	resultsPath := addResultsFlag(searchCmd)

	args = parseFlags(searchCmd, args)
	openLog(*logPath)
	defer logx.Close()

	if len(args) < 1 {
		fmt.Println("search: no keyword provided.")
		os.Exit(1)
	}

	query := strings.Join(args, " ")
	logx.Printf("search", "searching: %s", query)
	res, _ := searchEngine.Search(args)
	recordNetworks(*serversPath, res.Items)

	hits := make([]results.Hit, 0, len(res.Items))
	for _, f := range res.Items {
		hits = append(hits, results.Hit{Name: f.Name, Size: f.Size, URL: f.URL.String(), Provider: f.Provider})
	}
	saved := results.New(query, res.Truncated, hits)
	logx.Printf("search", "%d results in total, %d distinct files", len(hits), len(saved.Items))

	printResults(saved)
	if len(saved.Items) == 0 {
		fmt.Println("No results. The previous search (and its IDs) is kept.")
		return
	}
	if err := results.Save(*resultsPath, saved); err != nil {
		logx.Printf("search", "cannot save the results, IDs will not work: %v", err)
		return
	}
	printHint(saved)
}

// execFilter narrows the last search with more keywords, locally, without a
// new query to the search providers. Filters add up; --reset removes them.
func execFilter(args []string) {
	filterCmd := flag.NewFlagSet("filter", flag.ExitOnError)
	reset := filterCmd.Bool("reset", false, "remove all filters and show every result of the last search")
	resultsPath := addResultsFlag(filterCmd)
	args = parseFlags(filterCmd, args)

	if len(args) == 0 && !*reset {
		fmt.Println("usage: filter <keywords...> | filter --reset")
		os.Exit(1)
	}

	saved, err := results.Load(*resultsPath)
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}

	before := len(saved.Items)
	if *reset {
		saved.Filters = nil
	}
	saved.Filters = append(saved.Filters, args...)
	saved.ApplyFilters(search.MatchesAll)

	printResults(saved)
	fmt.Printf("\n%s: %d of %d files (before this filter: %d)\n", saved.Describe(), len(saved.Items), len(saved.All), before)
	if len(saved.Items) == 0 {
		fmt.Println("No results: nothing saved, the previous IDs are kept. Use 'xdcc filter --reset' to start over.")
		return
	}
	if err := results.Save(*resultsPath, saved); err != nil {
		fmt.Printf("cannot save the results, IDs will not work: %v\n", err)
		os.Exit(1)
	}
	printHint(saved)
}

// execSources lists the bots that offer the file of a group.
func execSources(args []string) {
	sourcesCmd := flag.NewFlagSet("sources", flag.ExitOnError)
	resultsPath := addResultsFlag(sourcesCmd)
	args = parseFlags(sourcesCmd, args)

	if len(args) != 1 {
		fmt.Println("usage: sources <ID>")
		os.Exit(1)
	}
	id, err := strconv.Atoi(args[0])
	if err != nil {
		fmt.Printf("invalid ID %q\n", args[0])
		os.Exit(1)
	}
	saved, err := results.Load(*resultsPath)
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	g, err := saved.Get(id)
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}

	fmt.Printf("%s  %s  (%s)\n\n", theme.AccentText.Render(results.FormatID(g.ID, len(saved.Items))), theme.Header.Render(g.Name), groupSize(g))
	fmt.Println(ui.SourcesTable(*g))
	fmt.Printf("\nDownload from a source with: %s\n", theme.AccentText.Render("xdcc get "+results.FormatID(g.ID, len(saved.Items))+":<#> -o ~/Downloads"))
}

func groupSize(g *results.Group) string { return ui.GroupSize(g) }

// printResults prints the current view of a saved search as a table.
func printResults(saved *results.Search) {
	inconsistent := false
	for i := range saved.Items {
		inconsistent = inconsistent || saved.Items[i].Inconsistent
	}
	fmt.Println(ui.ResultsTable(saved.Items))
	if inconsistent {
		fmt.Println(theme.Warn.Render("*") + " sources report different sizes: check them with " + theme.AccentText.Render("xdcc sources <ID>"))
	}
}

func printHint(saved *results.Search) {
	if saved.Truncated {
		fmt.Println("\n" + theme.Warn.Render("WARNING:") + " the search engine stopped at its result limit, some matches may be missing. Use a more specific keyword.")
	}
	first := results.FormatID(1, len(saved.Items))
	cmd := theme.AccentText.Render
	fmt.Printf("\nList the bots of a file:  %s          e.g. %s\n", cmd("xdcc sources <ID>"), cmd("xdcc sources "+first))
	fmt.Printf("Download:                 %s   e.g. %s\n", cmd("xdcc get <ID>[:<source>]"), cmd("xdcc get "+first+" -o ~/Downloads"))
	fmt.Printf("Narrow down:              %s\n", cmd("xdcc filter <keywords...>"))
}

// request is one download asked on the command line.
type request struct {
	url          *xdcc.IRCFile
	expectedName string // group file name; "" for raw URLs
	label        string // e.g. "03:2"
}

// resolveRequests turns command line arguments (irc:// URLs or selectors such
// as "3", "03:2", "1-5", "1,3") into requests.
func resolveRequests(args []string, resultsPath string) ([]request, error) {
	var reqs []request
	var saved *results.Search
	seenGroup := map[int]string{}
	seenURL := map[string]bool{}

	for _, arg := range args {
		if !results.IsSelector(arg) {
			u, err := xdcc.ParseURL(arg)
			if err != nil {
				return nil, fmt.Errorf("invalid url %s: %v", arg, err)
			}
			if !seenURL[u.String()] {
				seenURL[u.String()] = true
				reqs = append(reqs, request{url: u, label: u.Tag()})
			}
			continue
		}
		if saved == nil {
			var err error
			if saved, err = results.Load(resultsPath); err != nil {
				return nil, err
			}
			age := time.Since(saved.Time).Round(time.Minute)
			logx.Printf("", "using IDs from the search %s of %s (%s ago, %d files)",
				saved.Describe(), saved.Time.Format("2006-01-02 15:04"), age, len(saved.Items))
			if age > 24*time.Hour {
				logx.Printf("", "WARNING: that search is more than a day old, bots and packs may have changed")
			}
		}
		sels, err := results.ParseSelector(arg)
		if err != nil {
			return nil, err
		}
		for _, sel := range sels {
			g, err := saved.Get(sel.ID)
			if err != nil {
				return nil, err
			}
			n := sel.Source
			if n == 0 {
				n = 1
			}
			src, err := g.Source(n)
			if err != nil {
				return nil, err
			}
			label := fmt.Sprintf("%s:%d", results.FormatID(g.ID, len(saved.Items)), n)
			if prev, dup := seenGroup[g.ID]; dup {
				return nil, fmt.Errorf("%s and %s are the same file %q: choose one source per file", prev, label, g.Name)
			}
			seenGroup[g.ID] = label
			u, err := xdcc.ParseURL(src.URL)
			if err != nil {
				return nil, fmt.Errorf("source %s has an invalid url %s: %v", label, src.URL, err)
			}
			logx.Printf("", "%s -> %s (%s) from %s", label, g.Name, groupSize(g), src.URL)
			reqs = append(reqs, request{url: u, expectedName: g.Name, label: label})
		}
	}
	return reqs, nil
}

type outcome int

const (
	outcomeCompleted outcome = iota
	outcomeFailed
	outcomeInterrupted
)

// transferLoop follows a download to the end.
func transferLoop(tag string, transfer xdcc.Transfer, ctx context.Context) outcome {
	defer logx.SetStatus(tag, "")

	var fileSize int64 = -1
	var lastLogged time.Time
	logx.SetStatus(tag, tag+": waiting for the bot")

	for e := range transfer.PollEvents() {
		switch ev := e.(type) {
		case *xdcc.TransferStartedEvent:
			fileSize = ev.FileSize
			logx.SetStatus(tag, fmt.Sprintf("%s: starting %s", tag, ev.FileName))

		case *xdcc.TransferProgessEvent:
			line := progressLine(ev.Position, fileSize, ev.CurrentBps, ev.AvgBps)
			logx.SetStatus(tag, tag+" | "+line)
			// one progress line in the log (and on screen) every 30 seconds
			if time.Since(lastLogged) >= 30*time.Second {
				lastLogged = time.Now()
				logx.Printf(tag, "progress: %s", line)
			}

		case *xdcc.TransferCompletedEvent:
			if ev.AlreadyDone {
				logx.Printf(tag, "ALREADY DOWNLOADED: %s", ev.FilePath)
			} else {
				logSession(tag, ev.Session)
				logx.Printf(tag, "COMPLETED: %s", ev.FilePath)
			}
			return outcomeCompleted

		case *xdcc.TransferAbortedEvent:
			// the reason was already logged by whoever aborted
			logSession(tag, ev.Session)
			return outcomeFailed

		case *xdcc.TransferInterruptedEvent:
			why := "interrupted"
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				why = "stopped by --for"
			}
			logSession(tag, ev.Session)
			if ev.Session != nil {
				logx.Printf(tag, "%s: partial data saved in %s, run the same command (any source) to resume", strings.ToUpper(why), ev.Session.PartPath)
			} else {
				logx.Printf(tag, "%s before the transfer started", strings.ToUpper(why))
			}
			return outcomeInterrupted
		}
	}
	return outcomeFailed
}

// logSession logs the summary of one session (R-10).
func logSession(tag string, s *xdcc.SessionStats) {
	if s == nil {
		return
	}
	pos := xdcc.FormatSize(s.Position)
	if s.FileSize > 0 {
		pos += fmt.Sprintf(" of %s (%.1f%%)", xdcc.FormatSize(s.FileSize), float64(s.Position)*100/float64(s.FileSize))
	}
	logx.Printf(tag, "session: %s in %s, avg %s/s from %s; file at %s",
		xdcc.FormatSize(s.Bytes), s.Elapsed.Round(time.Second), xdcc.FormatSize(int64(s.AvgBps)), s.Source, pos)
}

func progressLine(pos, size int64, cur, avg float64) string {
	now := xdcc.FormatSize(int64(cur)) + "/s"
	mean := xdcc.FormatSize(int64(avg)) + "/s"
	if size <= 0 {
		return fmt.Sprintf("%s | now %s | avg %s", xdcc.FormatSize(pos), now, mean)
	}
	eta := "--"
	if cur > 0 {
		eta = time.Duration(float64(size-pos) / cur * float64(time.Second)).Round(time.Second).String()
	}
	return fmt.Sprintf("%s/%s (%.1f%%) | now %s | avg %s | ETA %s",
		xdcc.FormatSize(pos), xdcc.FormatSize(size), float64(pos)*100/float64(size), now, mean, eta)
}

func parseFlags(flagSet *flag.FlagSet, args []string) []string {
	flagIdx := findFirstFlag(args)
	if flagIdx < 0 {
		flagSet.Parse(nil)
		return args
	}
	flagSet.Parse(args[flagIdx:])
	return append(args[:flagIdx:flagIdx], flagSet.Args()...)
}

func findFirstFlag(args []string) int {
	for i, arg := range args {
		if strings.HasPrefix(arg, "-") {
			return i
		}
	}
	return -1
}

func loadUrlListFile(filePath string) []string {
	file, err := os.Open(filePath)
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	defer file.Close()

	urlList := make([]string, 0)

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ";") {
			continue
		}
		urlList = append(urlList, line)
	}

	if err := scanner.Err(); err != nil {
		fmt.Println(err)
		os.Exit(1)
	}

	return urlList
}

func printGetUsageAndExit(flagSet *flag.FlagSet) {
	fmt.Printf("usage: get <ID[:source]|url> [...] [-o dir] [-i file] [--restart] [--for 30s] [--ssl-only] [--wait 15m] [--log file]\n\nFlags:\n")
	flagSet.PrintDefaults()
	os.Exit(0)
}

// signalContext is cancelled on the first SIGINT/SIGTERM; a second one within
// 3 seconds exits immediately.
func signalContext() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan os.Signal, 2)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-ch
		logx.Printf("", "stopping: saving partial data (press Ctrl+C again within 3s to force exit)")
		cancel()
		select {
		case <-ch:
			logx.Printf("", "forced exit")
			logx.Close()
			os.Exit(exitInterrupted)
		case <-time.After(3 * time.Second):
		}
	}()
	return ctx, cancel
}

func execGet(args []string) {
	getCmd := flag.NewFlagSet("get", flag.ExitOnError)
	path := getCmd.String("o", "", "output directory (default: the saved one, see 'o' in the TUI, or ~/Downloads)")
	inputFile := getCmd.String("i", "", "file containing a list of urls or result IDs (one per line)")
	sslOnly := getCmd.Bool("ssl-only", false, "use verified SSL connections only (no less secure fallbacks)")
	wait := getCmd.Duration("wait", xdcc.DefaultWaitForSend, "max time to wait for the bot to start sending (e.g. 30m, 2h)")
	restart := getCmd.Bool("restart", false, "discard an existing partial download and start from zero")
	serversPath := addServersFlag(getCmd)
	forDur := getCmd.Duration("for", 0, "stop cleanly after this time, keeping the partial data (e.g. 30s); exit code 130")
	logPath := addLogFlag(getCmd)
	resultsPath := addResultsFlag(getCmd)

	args = parseFlags(getCmd, args)
	openLog(*logPath)
	defer logx.Close()

	if *inputFile != "" {
		args = append(args, loadUrlListFile(*inputFile)...)
	}
	if len(args) == 0 {
		printGetUsageAndExit(getCmd)
	}
	*path = resolveOutDir(*path)
	if p := logx.Path(); p != "" {
		logx.Printf("", "logging to %s", p)
	}

	srvList := loadServers(*serversPath)
	reqs, err := resolveRequests(args, *resultsPath)
	if err != nil {
		logx.Printf("", "ERROR: %v", err)
		logx.Close()
		os.Exit(1)
	}

	ctx, cancel := signalContext()
	defer cancel()
	if *forDur > 0 {
		ctx, cancel = context.WithTimeout(ctx, *forDur)
		defer cancel()
		logx.Printf("", "trial mode: stopping after %s", *forDur)
	}

	var mu sync.Mutex
	var failed, interrupted int
	count := func(o outcome) {
		mu.Lock()
		defer mu.Unlock()
		switch o {
		case outcomeFailed:
			failed++
		case outcomeInterrupted:
			interrupted++
		}
	}

	wg := sync.WaitGroup{}
	for _, r := range reqs {
		tag := r.label
		cfg := xdcc.Config{
			File:         *r.url,
			OutPath:      *path,
			SSLOnly:      *sslOnly,
			WaitForSend:  *wait,
			Ctx:          ctx,
			ExpectedName: r.expectedName,
			Restart:      *restart,
			Account:      srvList.Get(r.url.Network).Account(),
		}
		if cfg.Account != nil {
			logx.Printf(tag, "using the registered nick %s on %s", cfg.Account, r.url.Network)
		}
		// With a known name, lock the target before connecting (R-11).
		if r.expectedName != "" {
			part, err := xdcc.AcquirePart(*path, xdcc.SafeFileName(r.expectedName))
			if err != nil {
				logx.Printf(tag, "ERROR: %s: %v", r.expectedName, err)
				count(outcomeFailed)
				continue
			}
			cfg.Part = part
		}

		logx.Printf(tag, "request: %s", r.url.String())
		transfer := xdcc.NewTransfer(cfg)
		wg.Add(1)
		go func(cfg xdcc.Config) {
			defer wg.Done()
			if err := transfer.Start(); err != nil {
				if cfg.Part != nil {
					cfg.Part.Release()
				}
				if ctx.Err() != nil {
					logx.Printf(tag, "interrupted while connecting")
					count(outcomeInterrupted)
					return
				}
				logx.Printf(tag, "ERROR: cannot connect to the server: %v", err)
				count(outcomeFailed)
				return
			}
			count(transferLoop(tag, transfer, ctx))
		}(cfg)
	}
	wg.Wait()

	if interrupted > 0 || failed > 0 {
		// leave time for QUIT to reach the server, so the bot frees the slot
		time.Sleep(500 * time.Millisecond)
	}
	switch {
	case interrupted > 0:
		logx.Printf("", "%d of %d downloads interrupted (partial data kept), %d failed", interrupted, len(reqs), failed)
		logx.Close()
		os.Exit(exitInterrupted)
	case failed > 0:
		logx.Printf("", "%d of %d downloads failed", failed, len(reqs))
		logx.Close()
		os.Exit(1)
	}
}

const usage = "usage: xdcc [ui | search | filter | sources | get] ...\n" +
	"  xdcc            interactive interface (when run in a terminal)\n" +
	"  xdcc ui         interactive interface, with options (-o dir, ...)\n" +
	"  xdcc search     search, then use the IDs with sources/get"

// execUI starts the interactive interface (docs/DESIGN-tui.md).
func execUI(args []string) {
	uiCmd := flag.NewFlagSet("ui", flag.ExitOnError)
	path := uiCmd.String("o", "", "output directory (default: the saved one, see 'o' in the TUI, or ~/Downloads)")
	sslOnly := uiCmd.Bool("ssl-only", false, "use verified SSL connections only (no less secure fallbacks)")
	wait := uiCmd.Duration("wait", xdcc.DefaultWaitForSend, "max time to wait for the bot to start sending (e.g. 30m, 2h)")
	logPath := addLogFlag(uiCmd)
	resultsPath := addResultsFlag(uiCmd)
	serversPath := addServersFlag(uiCmd)
	uiCmd.Parse(args)
	loadServers(*serversPath) // checks permissions and imports accounts.json

	*path = resolveOutDir(*path)
	if !isTerminal() {
		fmt.Println("xdcc ui needs an interactive terminal; use search/get in scripts")
		os.Exit(1)
	}
	openLog(*logPath)
	defer logx.Close()

	pool := xdcc.NewPool(xdcc.PoolConfig{})
	err := ui.Run(ui.Config{
		Pool:        pool,
		OutDir:      *path,
		ConfigPath:  config.DefaultPath(),
		HistoryPath: history.DefaultPath(),
		ResultsPath: *resultsPath,
		SSLOnly:     *sslOnly,
		Wait:        *wait,
		ServersPath: *serversPath,
		Search: func(keywords []string) (*search.Result, error) {
			return searchEngine.Search(keywords)
		},
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// resolveOutDir returns the download directory: -o if given (it must
// exist), else the saved default or the system one (created if missing).
func resolveOutDir(flagDir string) string {
	if flagDir != "" {
		flagDir = config.ExpandHome(flagDir)
		if !config.IsDir(flagDir) {
			fmt.Printf("output directory %q does not exist\n", flagDir)
			os.Exit(1)
		}
		return flagDir
	}
	c, err := config.Load(config.DefaultPath())
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	dir := c.DownloadDirOrDefault()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Printf("cannot create the download directory %q: %v\n", dir, err)
		os.Exit(1)
	}
	return dir
}

func isTerminal() bool {
	return term.IsTerminal(os.Stdin.Fd()) && term.IsTerminal(os.Stdout.Fd())
}

func main() {
	if len(os.Args) < 2 {
		if isTerminal() {
			execUI(nil)
			return
		}
		fmt.Println(usage)
		os.Exit(1)
	}

	switch os.Args[1] {
	case "ui":
		execUI(os.Args[2:])
	case "search":
		execSearch(os.Args[2:])
	case "filter":
		execFilter(os.Args[2:])
	case "sources":
		execSources(os.Args[2:])
	case "get":
		execGet(os.Args[2:])
	case "-h", "--help", "help":
		fmt.Println(usage)
	default:
		fmt.Printf("no such command: %s\n%s\n", os.Args[1], usage)
		os.Exit(1)
	}
}
