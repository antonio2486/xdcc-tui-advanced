package xdcc

import (
	"context"
	"testing"
	"time"
)

func collectTransferEvents(t *testing.T, cfg Config) []TransferEvent {
	t.Helper()
	if cfg.Ctx == nil {
		cfg.Ctx = context.Background()
	}
	if cfg.WaitForSend == 0 {
		cfg.WaitForSend = 10 * time.Second
	}
	tr := NewTransfer(cfg)
	if err := tr.Start(); err != nil {
		if cfg.Part != nil {
			cfg.Part.Release()
		}
		t.Fatalf("Start: %v", err)
	}

	var events []TransferEvent
	timeout := time.After(30 * time.Second)
	for {
		select {
		case e := <-tr.PollEvents():
			events = append(events, e)
			switch e.(type) {
			case *TransferCompletedEvent, *TransferAbortedEvent, *TransferInterruptedEvent:
				return events
			}
		case <-timeout:
			t.Fatal("transfer did not finish within timeout")
		}
	}
}

func TestTransferStateEventWaitingBeforeStarted(t *testing.T) {
	data := payload(64 * 1024)
	srv := newFakeServer(t, &fakeBot{Name: "BotA", Data: data})
	dir := t.TempDir()

	events := collectTransferEvents(t, Config{
		File:         srv.url("BotA"),
		OutPath:      dir,
		ExpectedName: testName,
		Part:         lockedPart(t, dir, testName),
	})

	waitingIdx := -1
	startedIdx := -1
	completed := false
	for i, ev := range events {
		switch e := ev.(type) {
		case *TransferStateEvent:
			if e.State == "waiting" && waitingIdx < 0 {
				waitingIdx = i
			}
		case *TransferStartedEvent:
			if startedIdx < 0 {
				startedIdx = i
			}
		case *TransferCompletedEvent:
			completed = true
		}
	}

	if !completed {
		t.Fatalf("expected TransferCompletedEvent, got events: %#v", events)
	}
	if waitingIdx < 0 {
		t.Fatalf("expected TransferStateEvent{State: \"waiting\"}, got events: %#v", events)
	}
	if startedIdx < 0 {
		t.Fatalf("expected TransferStartedEvent, got events: %#v", events)
	}
	if waitingIdx >= startedIdx {
		t.Errorf("expected waiting (%d) before started (%d)", waitingIdx, startedIdx)
	}
}

func TestTransferStateEventResumingOnPart(t *testing.T) {
	data := payload(128 * 1024)
	srv := newFakeServer(t, &fakeBot{Name: "BotA", Data: data})
	dir := t.TempDir()
	writePartial(t, dir, data[:32*1024], int64(len(data)))

	events := collectTransferEvents(t, Config{
		File:         srv.url("BotA"),
		OutPath:      dir,
		ExpectedName: testName,
		Part:         lockedPart(t, dir, testName),
	})

	waitingIdx := -1
	resumingIdx := -1
	startedIdx := -1
	completed := false
	for i, ev := range events {
		switch e := ev.(type) {
		case *TransferStateEvent:
			if e.State == "waiting" && waitingIdx < 0 {
				waitingIdx = i
			}
			if e.State == "resuming" && resumingIdx < 0 {
				resumingIdx = i
			}
		case *TransferStartedEvent:
			if startedIdx < 0 {
				startedIdx = i
			}
		case *TransferCompletedEvent:
			completed = true
		}
	}

	if !completed {
		t.Fatalf("expected TransferCompletedEvent, got events: %#v", events)
	}
	if waitingIdx < 0 {
		t.Errorf("expected TransferStateEvent{State: \"waiting\"}, got events: %#v", events)
	}
	if resumingIdx < 0 {
		t.Errorf("expected TransferStateEvent{State: \"resuming\"}, got events: %#v", events)
	}
	if startedIdx < 0 {
		t.Fatalf("expected TransferStartedEvent, got events: %#v", events)
	}
	if resumingIdx >= startedIdx {
		t.Errorf("expected resuming (%d) before started (%d)", resumingIdx, startedIdx)
	}
}
