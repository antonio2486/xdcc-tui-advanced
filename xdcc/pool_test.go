package xdcc

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"xdcc-cli/servers"
)

func fastPoolConfig() PoolConfig {
	return PoolConfig{
		Stagger:         50 * time.Millisecond,
		MaxInFlight:     4,
		Backoffs:        []time.Duration{80 * time.Millisecond, 160 * time.Millisecond},
		ConnectTimeout:  5 * time.Second,
		IdentifyTimeout: 300 * time.Millisecond,
	}
}

func serverFromFake(s *fakeServer) servers.Server {
	host, port := s.hostPort()
	return servers.Server{
		Host:        host,
		Port:        port,
		TLS:         "off",
		Autoconnect: true,
	}
}

func findSession(p *Pool, host string) (SessionInfo, bool) {
	for _, info := range p.Sessions() {
		if strings.EqualFold(info.Host, host) {
			return info, true
		}
	}
	return SessionInfo{}, false
}

func waitSessionState(t *testing.T, p *Pool, host string, want string, timeout time.Duration) SessionInfo {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last SessionInfo
	for time.Now().Before(deadline) {
		if info, ok := findSession(p, host); ok {
			last = info
			if info.State == want {
				return info
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("session %s did not reach state %q within %v (last=%+v)", host, want, timeout, last)
	return last
}

func waitUntil(t *testing.T, desc string, timeout time.Duration, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s (%v)", desc, timeout)
}

func TestPoolEnsureStatesAndNickServ(t *testing.T) {
	t.Run("random_nick", func(t *testing.T) {
		srv := newFakeServer(t)
		p := NewPool(fastPoolConfig())
		defer p.Close()

		sc := serverFromFake(srv)
		p.Ensure(sc)
		info := waitSessionState(t, p, sc.Host, "connected", 5*time.Second)
		if info.Nick == "" {
			t.Error("expected non-empty random Nick")
		}
		if info.Identified {
			t.Error("expected Identified=false without NickServ credentials")
		}
	})

	t.Run("nickserv_ok", func(t *testing.T) {
		srv := newFakeServer(t)
		srv.Accounts = map[string]string{"alice": "secret"}
		p := NewPool(fastPoolConfig())
		defer p.Close()

		sc := serverFromFake(srv)
		sc.Nick = "alice"
		sc.Password = "secret"
		p.Ensure(sc)

		info := waitSessionState(t, p, sc.Host, "identified", 5*time.Second)
		if !info.Identified || info.Nick != "alice" {
			t.Errorf("got %+v, want Identified=true Nick=alice", info)
		}
	})

	t.Run("wrong_password_no_retry", func(t *testing.T) {
		srv := newFakeServer(t)
		srv.Accounts = map[string]string{"alice": "secret"}
		p := NewPool(fastPoolConfig())
		defer p.Close()

		sc := serverFromFake(srv)
		sc.Nick = "alice"
		sc.Password = "wrong"
		p.Ensure(sc)

		info := waitSessionState(t, p, sc.Host, "failed", 5*time.Second)
		if !strings.Contains(strings.ToLower(info.LastError), "nickserv") {
			t.Errorf("LastError = %q, want it to mention NickServ", info.LastError)
		}

		// P-3: wrong password must NOT automatically retry.
		time.Sleep(250 * time.Millisecond)
		if got := srv.connCount(); got != 1 {
			t.Errorf("connCount after backoff = %d, want 1 (no retry on wrong password)", got)
		}
	})

	t.Run("nickserv_silent", func(t *testing.T) {
		srv := newFakeServer(t)
		srv.SilentNickServ = true
		cfg := fastPoolConfig()
		cfg.IdentifyTimeout = 200 * time.Millisecond
		p := NewPool(cfg)
		defer p.Close()

		sc := serverFromFake(srv)
		sc.Nick = "alice"
		sc.Password = "secret"
		p.Ensure(sc)

		// After IdentifyTimeout, session is usable (WaitReady succeeds, state connected).
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		waitUntil(t, "session created", 2*time.Second, func() bool { return p.Session(sc.Host) != nil })
		if err := p.Session(sc.Host).WaitReady(ctx); err != nil {
			t.Fatalf("WaitReady failed on silent NickServ: %v", err)
		}
		info, ok := findSession(p, sc.Host)
		if !ok || (info.State != "connected" && info.State != "identified") {
			t.Errorf("session after silent NickServ = %+v, want connected (usable)", info)
		}
	})
}

func TestPoolStaggerAndMaxInFlight(t *testing.T) {
	var inFlight int32
	var maxInFlight int32
	var mu sync.Mutex
	var acceptTimes []time.Time

	srvs := make([]*fakeServer, 6)
	for i := range srvs {
		ip := fmt.Sprintf("127.0.0.%d", i+2)
		s := newFakeServerAt(t, ip)
		s.WelcomeDelay = 120 * time.Millisecond
		s.OnConnect = func() {
			cur := atomic.AddInt32(&inFlight, 1)
			for {
				prev := atomic.LoadInt32(&maxInFlight)
				if cur <= prev || atomic.CompareAndSwapInt32(&maxInFlight, prev, cur) {
					break
				}
			}
			mu.Lock()
			acceptTimes = append(acceptTimes, time.Now())
			mu.Unlock()
		}
		s.OnWelcome = func() {
			atomic.AddInt32(&inFlight, -1)
		}
		srvs[i] = s
	}

	cfg := fastPoolConfig()
	cfg.Stagger = 50 * time.Millisecond
	cfg.MaxInFlight = 2
	p := NewPool(cfg)
	defer p.Close()

	for _, s := range srvs {
		p.Ensure(serverFromFake(s))
	}
	for _, s := range srvs {
		host, _ := s.hostPort()
		waitSessionState(t, p, host, "connected", 10*time.Second)
	}

	if got := atomic.LoadInt32(&maxInFlight); got > 2 {
		t.Errorf("max concurrent connecting = %d, want <= 2", got)
	}

	mu.Lock()
	sort.Slice(acceptTimes, func(i, j int) bool { return acceptTimes[i].Before(acceptTimes[j]) })
	span := acceptTimes[len(acceptTimes)-1].Sub(acceptTimes[0])
	mu.Unlock()

	// 6 staggered connects with 50ms stagger -> at least ~200ms total span.
	if span < 150*time.Millisecond {
		t.Errorf("6 connects completed in %v, expected staggering (~50ms apart)", span)
	}
}

func TestPoolReconnectAndUserDisconnect(t *testing.T) {
	srv := newFakeServer(t)
	p := NewPool(fastPoolConfig())
	defer p.Close()

	sc := serverFromFake(srv)
	p.Ensure(sc)
	waitSessionState(t, p, sc.Host, "connected", 5*time.Second)
	if srv.connCount() != 1 {
		t.Fatalf("connCount = %d, want 1", srv.connCount())
	}

	// Server drop -> reconnects after backoff.
	srv.DropAll()
	waitUntil(t, "reconnect after drop", 5*time.Second, func() bool {
		info, ok := findSession(p, sc.Host)
		return ok && info.State == "connected" && srv.connCount() >= 2
	})

	// User disconnect -> state disconnected and no further reconnects.
	p.Disconnect(sc.Host)
	waitSessionState(t, p, sc.Host, "disconnected", 5*time.Second)
	conns := srv.connCount()
	time.Sleep(250 * time.Millisecond)
	if got := srv.connCount(); got != conns {
		t.Errorf("connCount increased from %d to %d after user Disconnect", conns, got)
	}
	if info, _ := findSession(p, sc.Host); info.State != "disconnected" {
		t.Errorf("state after Disconnect = %q, want disconnected", info.State)
	}
}

func TestPoolSharedSessionTwoDownloadsSameChannel(t *testing.T) {
	dataA := payload(64 * 1024)
	dataB := payload(48 * 1024)
	srv := newFakeServer(t,
		&fakeBot{Name: "BotA", Data: dataA, FileName: "fileA.bin"},
		&fakeBot{Name: "BotB", Data: dataB, FileName: "fileB.bin"},
	)

	p := NewPool(fastPoolConfig())
	defer p.Close()

	sc := serverFromFake(srv)
	p.Ensure(sc)
	waitSessionState(t, p, sc.Host, "connected", 5*time.Second)
	sess := p.Session(sc.Host)

	dir := t.TempDir()
	var wg sync.WaitGroup
	errs := make(chan error, 2)

	startDL := func(bot, name string) {
		defer wg.Done()
		ev := run(t, Config{
			File:         srv.url(bot),
			OutPath:      dir,
			ExpectedName: name,
			Part:         lockedPart(t, dir, name),
			Session:      sess,
		})
		if _, ok := ev.(*TransferCompletedEvent); !ok {
			errs <- fmt.Errorf("%s: got %#v, want *TransferCompletedEvent", bot, ev)
		}
	}

	wg.Add(2)
	go startDL("BotA", "fileA.bin")
	go startDL("BotB", "fileB.bin")
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	gotA, err := os.ReadFile(filepath.Join(dir, "fileA.bin"))
	if err != nil || !bytes.Equal(gotA, dataA) {
		t.Errorf("fileA.bin mismatch (err=%v, len=%d)", err, len(gotA))
	}
	gotB, err := os.ReadFile(filepath.Join(dir, "fileB.bin"))
	if err != nil || !bytes.Equal(gotB, dataB) {
		t.Errorf("fileB.bin mismatch (err=%v, len=%d)", err, len(gotB))
	}

	if got := srv.connCount(); got != 1 {
		t.Errorf("IRC connCount = %d, want 1 (shared session)", got)
	}
	waitUntil(t, "single PART of #test", 3*time.Second, func() bool {
		return len(srv.partedChannels()) >= 1
	})
	if parted := srv.partedChannels(); len(parted) != 1 || !strings.EqualFold(parted[0], "#test") {
		t.Errorf("partedChannels = %v, want [#test] once", parted)
	}
	if info, _ := findSession(p, sc.Host); info.State != "connected" {
		t.Errorf("session state after downloads = %q, want connected", info.State)
	}
}

func TestPoolSameBotTwiceRefused(t *testing.T) {
	srv := newFakeServer(t, &fakeBot{
		Name:        "SlowBot",
		Data:        payload(512 * 1024),
		FileName:    "slow.bin",
		BytesPerSec: 128 * 1024,
	})
	p := NewPool(fastPoolConfig())
	defer p.Close()

	sc := serverFromFake(srv)
	p.Ensure(sc)
	waitSessionState(t, p, sc.Host, "connected", 5*time.Second)
	sess := p.Session(sc.Host)

	dir := t.TempDir()
	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()

	tr1 := NewTransfer(Config{
		File:         srv.url("SlowBot"),
		OutPath:      dir,
		Ctx:          ctx1,
		ExpectedName: "slow.bin",
		Part:         lockedPart(t, dir, "slow.bin"),
		Session:      sess,
	})
	if err := tr1.Start(); err != nil {
		t.Fatalf("tr1.Start: %v", err)
	}
	// Wait until tr1 has started receiving.
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-tr1.PollEvents():
			if _, ok := ev.(*TransferStartedEvent); ok {
				goto started
			}
		case <-deadline:
			t.Fatal("tr1 did not start")
		}
	}
started:

	// Second transfer from the SAME bot on the same session must be refused.
	tr2 := NewTransfer(Config{
		File:         srv.url("SlowBot"),
		OutPath:      dir,
		ExpectedName: "slow2.bin",
		Part:         lockedPart(t, dir, "slow2.bin"),
		Session:      sess,
	})
	if err := tr2.Start(); err == nil {
		select {
		case ev := <-tr2.PollEvents():
			if _, ok := ev.(*TransferAbortedEvent); !ok {
				t.Errorf("second transfer from same bot got %#v, want *TransferAbortedEvent", ev)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("second transfer from same bot neither failed Start nor emitted TransferAbortedEvent")
		}
	}

	cancel1()
}

func TestPoolDownloadWaitsForIdentifyingSession(t *testing.T) {
	data := payload(32 * 1024)
	srv := newFakeServer(t, &fakeBot{Name: "BotA", Data: data, FileName: "auth.bin"})
	srv.Accounts = map[string]string{"alice": "secret"}
	srv.RegisteredOnly = true
	srv.NickServDelay = 200 * time.Millisecond

	p := NewPool(fastPoolConfig())
	defer p.Close()

	sc := serverFromFake(srv)
	sc.Nick = "alice"
	sc.Password = "secret"
	p.Ensure(sc)

	waitUntil(t, "session created", 2*time.Second, func() bool { return p.Session(sc.Host) != nil })
	sess := p.Session(sc.Host)

	dir := t.TempDir()
	ev := run(t, Config{
		File:         srv.url("BotA"),
		OutPath:      dir,
		ExpectedName: "auth.bin",
		Part:         lockedPart(t, dir, "auth.bin"),
		Session:      sess,
	})
	if _, ok := ev.(*TransferCompletedEvent); !ok {
		t.Fatalf("download waiting on identifying session got %#v, want *TransferCompletedEvent", ev)
	}
}

func TestPoolDropWhileRequestingVsReceiving(t *testing.T) {
	data := payload(256 * 1024)
	srv := newFakeServer(t,
		&fakeBot{Name: "SlowBot", Data: data, FileName: "slow.bin", BytesPerSec: 128 * 1024},
		&fakeBot{Name: "SilentBot", NoAnswer: true, FileName: "silent.bin"},
	)
	p := NewPool(fastPoolConfig())
	defer p.Close()

	sc := serverFromFake(srv)
	p.Ensure(sc)
	waitSessionState(t, p, sc.Host, "connected", 5*time.Second)
	sess := p.Session(sc.Host)

	dir := t.TempDir()

	// Transfer 1: SlowBot -> wait until receiving.
	trRecv := NewTransfer(Config{
		File:         srv.url("SlowBot"),
		OutPath:      dir,
		ExpectedName: "slow.bin",
		Part:         lockedPart(t, dir, "slow.bin"),
		Session:      sess,
	})
	if err := trRecv.Start(); err != nil {
		t.Fatalf("trRecv.Start: %v", err)
	}
	waitStarted := time.After(5 * time.Second)
	for {
		select {
		case ev := <-trRecv.PollEvents():
			if _, ok := ev.(*TransferStartedEvent); ok {
				goto recvStarted
			}
		case <-waitStarted:
			t.Fatal("trRecv did not start")
		}
	}
recvStarted:

	// Transfer 2: SilentBot -> wait until requesting ("waiting").
	trReq := NewTransfer(Config{
		File:         srv.url("SilentBot"),
		OutPath:      dir,
		ExpectedName: "silent.bin",
		Part:         lockedPart(t, dir, "silent.bin"),
		Session:      sess,
		WaitForSend:  10 * time.Second,
	})
	if err := trReq.Start(); err != nil {
		t.Fatalf("trReq.Start: %v", err)
	}
	waitWaiting := time.After(5 * time.Second)
	for {
		select {
		case ev := <-trReq.PollEvents():
			if se, ok := ev.(*TransferStateEvent); ok && se.State == "waiting" {
				goto reqWaiting
			}
		case <-waitWaiting:
			t.Fatal("trReq did not enter waiting state")
		}
	}
reqWaiting:

	// Drop the IRC connection!
	srv.DropAll()

	// Transfer 2 (still requesting) must abort with lost-connection error.
	var reqTerminal TransferEvent
	reqTimeout := time.After(5 * time.Second)
	for reqTerminal == nil {
		select {
		case ev := <-trReq.PollEvents():
			switch ev.(type) {
			case *TransferAbortedEvent, *TransferCompletedEvent, *TransferInterruptedEvent:
				reqTerminal = ev
			}
		case <-reqTimeout:
			t.Fatal("trReq did not abort after DropAll")
		}
	}
	ae, ok := reqTerminal.(*TransferAbortedEvent)
	if !ok {
		t.Fatalf("trReq terminal event = %#v, want *TransferAbortedEvent", reqTerminal)
	}
	if !strings.Contains(strings.ToLower(ae.Error), "lost") && !strings.Contains(strings.ToLower(ae.Error), "connection") {
		t.Errorf("trReq abort error = %q, want lost-connection message", ae.Error)
	}

	// Transfer 1 (already receiving over DCC) must still complete.
	var recvTerminal TransferEvent
	recvTimeout := time.After(10 * time.Second)
	for recvTerminal == nil {
		select {
		case ev := <-trRecv.PollEvents():
			switch ev.(type) {
			case *TransferAbortedEvent, *TransferCompletedEvent, *TransferInterruptedEvent:
				recvTerminal = ev
			}
		case <-recvTimeout:
			t.Fatal("trRecv did not complete after DropAll")
		}
	}
	if _, ok := recvTerminal.(*TransferCompletedEvent); !ok {
		t.Fatalf("trRecv terminal event = %#v, want *TransferCompletedEvent", recvTerminal)
	}
}

func TestPoolResumeAcrossBotsOnSharedSession(t *testing.T) {
	data := payload(128 * 1024)
	srv := newFakeServer(t, &fakeBot{Name: "FastBot", Data: data})
	p := NewPool(fastPoolConfig())
	defer p.Close()

	sc := serverFromFake(srv)
	p.Ensure(sc)
	waitSessionState(t, p, sc.Host, "connected", 5*time.Second)

	dir := t.TempDir()
	writePartial(t, dir, data[:32*1024], int64(len(data)))

	ev := run(t, Config{
		File:         srv.url("FastBot"),
		OutPath:      dir,
		ExpectedName: testName,
		Part:         lockedPart(t, dir, testName),
		Session:      p.Session(sc.Host),
	})
	ce, ok := ev.(*TransferCompletedEvent)
	if !ok {
		t.Fatalf("got %#v, want *TransferCompletedEvent", ev)
	}
	if ce.Session == nil || ce.Session.Offset != 32*1024 {
		t.Errorf("resumed Offset = %+v, want 32768", ce.Session)
	}
	if srv.resumeCount() != 1 {
		t.Errorf("resumeCount = %d, want 1", srv.resumeCount())
	}
}

func TestPoolMessagesNoPasswordAndRingBufferCap(t *testing.T) {
	srv := newFakeServer(t)
	srv.Accounts = map[string]string{"alice": "super-secret-pw"}
	srv.MOTDLines = make([]string, 520)
	for i := range srv.MOTDLines {
		srv.MOTDLines[i] = fmt.Sprintf("motd line %d", i)
	}

	p := NewPool(fastPoolConfig())
	defer p.Close()

	sc := serverFromFake(srv)
	sc.Nick = "alice"
	sc.Password = "super-secret-pw"
	p.Ensure(sc)
	waitSessionState(t, p, sc.Host, "identified", 5*time.Second)

	msgs := p.Messages()
	if len(msgs) == 0 {
		t.Fatal("expected non-empty Messages()")
	}
	if len(msgs) > 500 {
		t.Errorf("len(Messages()) = %d, want <= 500 (ring buffer cap)", len(msgs))
	}
	for _, m := range msgs {
		if m.Host != sc.Host {
			t.Errorf("msg.Host = %q, want %q", m.Host, sc.Host)
		}
		if strings.Contains(m.Text, "super-secret-pw") {
			t.Fatalf("password leaked into Messages(): %q", m.Text)
		}
	}
}

func TestPoolEventsAndClose(t *testing.T) {
	srv := newFakeServer(t)
	p := NewPool(fastPoolConfig())

	sc := serverFromFake(srv)
	gotEvent := make(chan PoolEvent, 1)
	eventsClosed := make(chan struct{})
	go func() {
		defer close(eventsClosed)
		for ev := range p.Events() {
			if strings.EqualFold(ev.Host, sc.Host) {
				select {
				case gotEvent <- ev:
				default:
				}
			}
		}
	}()

	p.Ensure(sc)
	select {
	case <-gotEvent:
	case <-time.After(5 * time.Second):
		t.Fatal("did not receive PoolEvent on state change")
	}

	waitSessionState(t, p, sc.Host, "connected", 5*time.Second)
	p.Close()

	select {
	case <-eventsClosed:
	case <-time.After(5 * time.Second):
		t.Fatal("Events() channel was not closed by Close()")
	}
	waitUntil(t, "QUIT sent on Close", 3*time.Second, func() bool {
		return srv.quitCount() >= 1
	})
}
