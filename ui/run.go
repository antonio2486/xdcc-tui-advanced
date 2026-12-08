package ui

import (
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"xdcc-cli/logx"
)

// Run starts the TUI in the alternate screen and blocks until it quits.
// While it runs, logx writes only to the log file and to the log panel.
func Run(cfg Config) error {
	p := tea.NewProgram(New(cfg), tea.WithAltScreen())

	// One goroutine forwards log lines in order; the sink never blocks and
	// drops lines if the panel falls behind (the log file has them all).
	lines := make(chan logMsg, 64)
	done := make(chan struct{})
	forwarded := make(chan struct{})
	go func() {
		defer close(forwarded)
		for {
			select {
			case l := <-lines:
				p.Send(l)
			case <-done:
				return
			}
		}
	}()
	logx.SetQuiet(true)
	logx.SetSink(func(tag, line string) {
		select {
		case lines <- logMsg{tag: tag, line: line}:
		default:
		}
	})

	final, err := p.Run()

	logx.SetSink(nil)
	close(done)
	<-forwarded
	logx.SetQuiet(false)

	if cfg.Pool != nil {
		cfg.Pool.Close() // QUIT on every server
		time.Sleep(500 * time.Millisecond)
	} else if m, ok := final.(Model); ok && m.CancelledAny() {
		// leave time for QUIT to reach the servers, so bots free the slots
		time.Sleep(500 * time.Millisecond)
	}
	return err
}
