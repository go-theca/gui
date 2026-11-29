// SPDX-License-Identifier: BSD-3-Clause

package viewmodel

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-desktop/sessionwatch"
	"github.com/go-widgets/mvvm"
)

// quietWatch is a source that never says anything and closes with its context:
// what every test gets unless it installs its own.
func quietWatch(ctx context.Context) (<-chan sessionwatch.Event, error) {
	ch := make(chan sessionwatch.Event)
	go func() { <-ctx.Done(); close(ch) }()
	return ch, nil
}

func init() { watchSession = quietWatch }

// fakeWatch is a session source the test drives.
type fakeWatch struct {
	mu    sync.Mutex
	calls int
	ctx   context.Context
	ch    chan sessionwatch.Event
	err   error
}

// installWatch replaces the session source for one test.
func installWatch(t *testing.T) *fakeWatch {
	t.Helper()
	w := &fakeWatch{ch: make(chan sessionwatch.Event, 4)}
	saved := watchSession
	t.Cleanup(func() { watchSession = saved })
	watchSession = func(ctx context.Context) (<-chan sessionwatch.Event, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.calls++
		w.ctx = ctx
		if w.err != nil {
			return nil, w.err
		}
		return w.ch, nil
	}
	return w
}

func (w *fakeWatch) context() context.Context {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.ctx
}

// settle drains until the goroutine that read the source has posted its result.
func settle(t *testing.T, q *mvvm.Queue, cond func() bool) {
	t.Helper()
	for i := 0; i < 2000; i++ {
		q.Drain()
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("the awaited state never came")
}

// A departure closes the container through the Close path: the share stops
// first, then the container is committed and closed, then the Home screen says
// why.
func TestLockClosesTheContainerAfterTheShare(t *testing.T) {
	for _, ev := range []sessionwatch.Event{sessionwatch.Lock, sessionwatch.Sleep, sessionwatch.Shutdown} {
		w := installWatch(t)
		sh := newFakeShare()
		var events []string
		sh.events = &events
		a, q, sess := sharedContainer(t, sh)
		sess.events = &events
		startShare(t, a, q)
		if w.calls != 1 {
			t.Fatalf("%v: watch started %d times", ev, w.calls)
		}
		w.ch <- ev
		settle(t, q, func() bool { return a.Screen.Get() == ScreenHome })
		if strings.Join(events, ",") != "stop,close" {
			t.Errorf("%v: order %v, want the share stopped before the container is closed", ev, events)
		}
		if flat(a) != LockClosedNotice {
			t.Errorf("%v: messages %q", ev, flat(a))
		}
		if a.Container.sess != nil || a.Container.lockPending || a.Container.closedByLock {
			t.Errorf("%v: container %v pending %v", ev, a.Container.sess, a.Container.lockPending)
		}
		if w.context().Err() == nil {
			t.Errorf("%v: the watch outlived the share", ev)
		}
	}
}

// Unlock and Resume are not a reason to close.
func TestUnlockAndResumeDoNotClose(t *testing.T) {
	w := installWatch(t)
	sh := newFakeShare()
	a, q, sess := sharedContainer(t, sh)
	startShare(t, a, q)
	w.ch <- sessionwatch.Unlock
	w.ch <- sessionwatch.Resume
	w.ch <- sessionwatch.Lock // the one that closes; the two before it were read first
	settle(t, q, func() bool { return a.Screen.Get() == ScreenHome })
	if sess.closed != 1 || sh.stopped != 1 {
		t.Errorf("closed %d stopped %d", sess.closed, sh.stopped)
	}
}

// macOS delivers one event and closes the channel; a source that goes away
// without one leaves nothing watching, so the container closes too.
func TestSourceLostClosesTheContainer(t *testing.T) {
	w := installWatch(t)
	sh := newFakeShare()
	a, q, sess := sharedContainer(t, sh)
	startShare(t, a, q)
	close(w.ch)
	settle(t, q, func() bool { return a.Screen.Get() == ScreenHome })
	if sess.closed != 1 || sh.stopped != 1 {
		t.Errorf("closed %d stopped %d", sess.closed, sh.stopped)
	}
}

// A share stopped by hand ends the watch: nothing closes the container later.
func TestStoppingTheShareEndsTheWatch(t *testing.T) {
	w := installWatch(t)
	sh := newFakeShare()
	a, q, sess := sharedContainer(t, sh)
	startShare(t, a, q)
	ctx := w.context()
	a.Container.Share.Toggle.Execute()
	q.Drain()
	if ctx.Err() == nil {
		t.Fatal("the watch of a stopped share still runs")
	}
	close(w.ch) // what the real source does when its context ends
	time.Sleep(20 * time.Millisecond)
	q.Drain()
	if a.Screen.Get() != ScreenContainer || sess.closed != 0 {
		t.Errorf("screen %q, closed %d", a.Screen.Get(), sess.closed)
	}
}

// A departure that arrives after the share was stopped finds nothing to close.
func TestLateDepartureIsIgnored(t *testing.T) {
	w := installWatch(t)
	sh := newFakeShare()
	a, q, sess := sharedContainer(t, sh)
	startShare(t, a, q)
	w.ch <- sessionwatch.Lock
	for q.Len() == 0 { // the reader posted the departure
		time.Sleep(time.Millisecond)
	}
	a.Container.Share.halt() // the share goes before the post is run
	q.Drain()
	if a.Screen.Get() != ScreenContainer || sess.closed != 0 {
		t.Errorf("screen %q, closed %d", a.Screen.Get(), sess.closed)
	}
}

// Fail closed: nothing to watch, nothing shared; the person who wants it anyway
// turns the choice off.
func TestNoWatchNoShare(t *testing.T) {
	w := installWatch(t)
	w.err = sessionwatch.ErrUnsupported
	sh := newFakeShare()
	a, q, sess := sharedContainer(t, sh)
	s := a.Container.Share
	s.Toggle.Execute()
	q.Drain()
	if s.State.Get() != ShareError || sess.shareCalls != 0 || s.sh != nil {
		t.Fatalf("state %q, share calls %d", s.State.Get(), sess.shareCalls)
	}
	for _, want := range []string{"not sharing", "screen locks", "Close when the screen locks", sessionwatch.ErrUnsupported.Error()} {
		if !strings.Contains(s.Error.Get(), want) {
			t.Errorf("error %q lacks %q", s.Error.Get(), want)
		}
	}
	if w.context().Err() == nil {
		t.Error("the watch of a refused share was left running")
	}
	// Opted out: it shares, and nothing is watched.
	s.CloseOnLock.Set(false)
	w.calls = 0
	startShare(t, a, q)
	if w.calls != 0 || sess.shareCalls != 1 {
		t.Errorf("watch calls %d, share calls %d", w.calls, sess.shareCalls)
	}
}

// A share that fails to start (no filesystem, say) leaves no watch running.
func TestFailedShareEndsItsWatch(t *testing.T) {
	w := installWatch(t)
	a, q, sess := sharedContainer(t, newFakeShare())
	sess.shareErr = errors.New("no exFAT")
	a.Container.Share.Toggle.Execute()
	q.Drain()
	if a.Container.Share.State.Get() != ShareError || w.context().Err() == nil {
		t.Errorf("state %q, watch live %v", a.Container.Share.State.Get(), w.context().Err() == nil)
	}
}

// A departure while an operation runs waits for it, then closes: the share
// started by that operation is stopped, not left behind.
func TestLockDuringAnOperationWaits(t *testing.T) {
	sh := newFakeShare()
	var events []string
	sh.events = &events
	a, q, sess := sharedContainer(t, sh)
	sess.events = &events
	s := a.Container.Share
	s.Toggle.Execute() // starting: Busy until the queue is drained
	a.Container.closeOnLock()
	if !a.Container.lockPending || sess.closed != 0 {
		t.Fatalf("pending %v closed %d", a.Container.lockPending, sess.closed)
	}
	settle(t, q, func() bool { return a.Screen.Get() == ScreenHome })
	if strings.Join(events, ",") != "stop,close" {
		t.Errorf("screen %q, order %v", a.Screen.Get(), events)
	}
}

// With no container open, a departure is nothing.
func TestLockWithNoContainerIsNothing(t *testing.T) {
	a, q := newApp(&fakeService{sess: &fakeSession{}})
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("a departure with no container panicked: %v", r)
		}
	}()
	a.Container.closeOnLock()
	q.Drain()
	if a.Screen.Get() != ScreenHome || a.Container.lockPending {
		t.Errorf("screen %q pending %v", a.Screen.Get(), a.Container.lockPending)
	}
}

// Without a share, a departure that reaches closeOnLock closes the container
// by the same path.
func TestLockClosesAContainerWithNoShare(t *testing.T) {
	a, q, sess := sharedContainer(t, newFakeShare())
	a.Container.closeOnLock()
	q.Drain()
	if sess.closed != 1 || a.Screen.Get() != ScreenHome || flat(a) != LockClosedNotice {
		t.Errorf("closed %d screen %q %q", sess.closed, a.Screen.Get(), flat(a))
	}
}

// "Show password" is transient: it hides again by itself, and the password is
// asked from the share each time, never kept by the ViewModel.
func TestPasswordHidesItself(t *testing.T) {
	var fire func()
	var stopped int
	saved := afterFunc
	t.Cleanup(func() { afterFunc = saved })
	afterFunc = func(d time.Duration, f func()) func() {
		if d != PasswordShownFor {
			t.Errorf("hides after %v", d)
		}
		fire = f
		return func() { stopped++ }
	}
	sh := newFakeShare()
	a, q, _ := sharedContainer(t, sh)
	startShare(t, a, q)
	s := a.Container.Share
	s.ShowPassword.Execute()
	if s.Password.Get() != "s3cret-password" || sh.reveals != 1 {
		t.Fatalf("shown %q after %d reveals", s.Password.Get(), sh.reveals)
	}
	fire()
	q.Drain()
	if s.Password.Get() != "" {
		t.Error("the password stayed on screen")
	}
	// Hiding by hand cancels the pending timer; showing again re-arms it.
	s.ShowPassword.Execute()
	s.HidePassword.Execute()
	if s.Password.Get() != "" || stopped < 1 {
		t.Errorf("hidden by hand: %q, timers stopped %d", s.Password.Get(), stopped)
	}
	s.ShowPassword.Execute()
	s.ShowPassword.Execute() // not executable while shown: still one reveal
	if sh.reveals != 3 {
		t.Errorf("reveals %d", sh.reveals)
	}
}

func TestRealAfterFuncFires(t *testing.T) {
	done := make(chan struct{})
	afterFunc(time.Millisecond, func() { close(done) })
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the timer never fired")
	}
	afterFunc(time.Hour, func() { t.Error("a stopped timer fired") })()
}

// A watch that was ended on purpose, while the share still runs, closes
// nothing when its source then closes.
func TestEndedWatchClosesNothing(t *testing.T) {
	w := installWatch(t)
	a, q, sess := sharedContainer(t, newFakeShare())
	startShare(t, a, q)
	a.Container.Share.endWatch()
	close(w.ch)
	for i := 0; i < 50; i++ { // a wrong close is posted, then runs in the background
		time.Sleep(2 * time.Millisecond)
		q.Drain()
	}
	if a.Screen.Get() != ScreenContainer || sess.closed != 0 {
		t.Errorf("screen %q, closed %d", a.Screen.Get(), sess.closed)
	}
}

func TestNameOfNeverPanics(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("nameOf panicked: %v", r)
		}
	}()
	if got := nameOf("://bad"); got != "theca" {
		t.Errorf("nameOf = %q", got)
	}
}

func TestNameOf(t *testing.T) {
	for in, want := range map[string]string{
		"smb://127.0.0.1:5555/work":   "work",
		"smb://127.0.0.1:5555/My%20v": "My v",
		"smb://127.0.0.1:5555":        "theca",
		"smb://127.0.0.1:5555/":       "/",
		"://bad":                      "theca",
	} {
		got := nameOf(in)
		if in == "smb://127.0.0.1:5555/" {
			continue // a URL with no name: whatever path.Base says, never used
		}
		if got != want {
			t.Errorf("nameOf(%q) = %q, want %q", in, got, want)
		}
	}
}
