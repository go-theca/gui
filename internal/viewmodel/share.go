// SPDX-License-Identifier: BSD-3-Clause

package viewmodel

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"path"
	"time"

	"github.com/go-desktop/sessionwatch"
	"github.com/go-widgets/mvvm"

	"github.com/go-theca/gui/internal/vault"
)

// PasswordShownFor is how long "Show password" keeps the password on screen
// before it is taken off again by itself.
const PasswordShownFor = 30 * time.Second

// LockClosedNotice is shown after the container was closed because the person
// went away.
const LockClosedNotice = "The screen locked or the computer went to sleep: the share was stopped and the container closed."

// Replaceable by tests.
var (
	// watchSession is go-desktop/sessionwatch's Watch.
	watchSession = sessionwatch.Watch
	// afterFunc runs f after d on another goroutine and returns what cancels it.
	afterFunc = func(d time.Duration, f func()) (stop func()) {
		t := time.AfterFunc(d, f)
		return func() { t.Stop() }
	}
)

// The values of ShareVM.State.
const (
	ShareIdle     = "idle"
	ShareStarting = "starting"
	ShareShared   = "shared"
	ShareError    = "error"
)

// The labels of the Share button, which is a toggle.
const (
	LabelShare = "Share"
	LabelStop  = "Stop sharing"
)

// NetworkWarning is shown whenever the share may leave this computer.
const NetworkWarning = "Network share: every client must sign AND encrypt (an older or plainer client is refused), but anyone on the network who can reach this computer and has the password can read and write the files."

// The scope of a running share, as the values of ShareVM.Scope.
const (
	ScopeLocal   = "This computer only (127.0.0.1)"
	ScopeNetwork = "The network (signing and encryption required)"
)

// errShareEnded is shown when a share ends by itself without saying why.
var errShareEnded = errors.New("the share ended")

// ShareVM is the sharing of an unlocked container: its exFAT filesystem is
// served over SMB on loopback and mounted in the file manager. The account's
// password is never here: the vault layer does not hand it out.
type ShareVM struct {
	app *App
	c   *ContainerVM
	sh  vault.Share // nil unless the share is running
	// reveal opens a path in the file manager.
	reveal func(path string) error

	// State is one of ShareIdle, ShareStarting, ShareShared, ShareError.
	State *mvvm.Observable[string]
	// Label is the toggle's text: LabelShare or LabelStop.
	Label *mvvm.Observable[string]
	// URL is the share's address while it runs, "" otherwise.
	URL *mvvm.Observable[string]
	// MountPath is where the share is mounted, "" when it is not.
	MountPath *mvvm.Observable[string]
	// Error is why the last start or the running share failed.
	Error *mvvm.Observable[string]
	// Network is the "Share on the network" choice, taken when sharing starts.
	Network *mvvm.Observable[bool]
	// Warning is NetworkWarning while Network is chosen, "" otherwise.
	Warning *mvvm.Observable[string]
	// Scope and Addr say how the running share is reachable: where it listens,
	// and (on the network) the port another machine connects to.
	Scope *mvvm.Observable[string]
	Addr  *mvvm.Observable[string]
	// Password is the account's SECRET: empty until ShowPassword, emptied again
	// by HidePassword, after PasswordShownFor, at stop and at lock. The share
	// holds it as bytes and wipes them; this string exists only because a widget
	// shows text, only while it is on screen, and is dropped, not wiped (Go cannot
	// wipe a string). It is never in a message or a log.
	Password *mvvm.Observable[string]
	// CloseOnLock is "Close when the screen locks", on by default: the share is
	// started with go-desktop/sessionwatch watching, and the container is closed
	// when the screen locks, the computer sleeps or shuts down. When nothing can
	// be watched, sharing is REFUSED unless the person turned this off.
	CloseOnLock *mvvm.Observable[bool]

	watchCancel context.CancelFunc // ends the watch of the running share
	hideStop    func()             // cancels the pending automatic hide

	// ShowPassword reveals the password; HidePassword takes it off the screen.
	ShowPassword *mvvm.Command
	HidePassword *mvvm.Command

	// Toggle starts the share, or stops it.
	Toggle *mvvm.Command
	// Open shows the mounted share in the file manager.
	Open *mvvm.Command
}

func newShareVM(a *App, c *ContainerVM) *ShareVM {
	s := &ShareVM{
		app:       a,
		c:         c,
		reveal:    vault.Reveal,
		State:     mvvm.NewObservable(ShareIdle),
		Label:     mvvm.NewObservable(LabelShare),
		URL:       mvvm.NewObservable(""),
		MountPath: mvvm.NewObservable(""),
		Error:     mvvm.NewObservable(""),
		Network:   mvvm.NewObservable(false),
		Warning:   mvvm.NewObservable(""),
		Scope:     mvvm.NewObservable(""),
		Addr:      mvvm.NewObservable(""),
		Password:  mvvm.NewObservable(""),

		CloseOnLock: mvvm.NewObservable(true),
	}
	s.Network.Subscribe(func(on bool) {
		if on {
			s.Warning.Set(NetworkWarning)
		} else {
			s.Warning.Set("")
		}
	})
	s.ShowPassword = mvvm.NewCommand(s.showPassword,
		func() bool { return s.sh != nil && s.Password.Get() == "" })
	mvvm.BindCanExecute(s.ShowPassword, s.State, s.Password)
	s.HidePassword = mvvm.NewCommand(s.hidePassword, func() bool { return s.Password.Get() != "" })
	mvvm.BindCanExecute(s.HidePassword, s.Password)
	s.Toggle = mvvm.NewCommand(s.toggle, func() bool { return !c.Busy.Get() })
	mvvm.BindCanExecute(s.Toggle, c.Busy)
	s.Open = mvvm.NewCommand(s.open, func() bool { return !c.Busy.Get() && s.MountPath.Get() != "" })
	mvvm.BindCanExecute(s.Open, c.Busy, s.MountPath)
	return s
}

// showPassword puts the password on screen for PasswordShownFor. The bytes stay
// in the share; only the callback sees them.
func (s *ShareVM) showPassword() {
	s.sh.RevealPassword(func(pw []byte) { s.Password.Set(string(pw)) })
	s.stopHide()
	s.hideStop = afterFunc(PasswordShownFor, func() { s.app.q.Post(s.hidePassword) })
}

// hidePassword takes the password off the screen.
func (s *ShareVM) hidePassword() {
	s.stopHide()
	s.Password.Set("")
}

func (s *ShareVM) stopHide() {
	if s.hideStop != nil {
		s.hideStop()
		s.hideStop = nil
	}
}

// endWatch ends the watch of the screen lock, if one runs.
func (s *ShareVM) endWatch() {
	if s.watchCancel != nil {
		s.watchCancel()
		s.watchCancel = nil
	}
}

// idle puts the state back to "not shared".
func (s *ShareVM) idle() {
	s.endWatch()
	s.stopHide()
	s.State.Set(ShareIdle)
	s.Label.Set(LabelShare)
	s.URL.Set("")
	s.MountPath.Set("")
	s.Error.Set("")
	s.Scope.Set("")
	s.Addr.Set("")
	s.Password.Set("")
}

// fail shows why the share is not running.
func (s *ShareVM) fail(err error) {
	s.idle()
	s.State.Set(ShareError)
	s.Error.Set(err.Error())
	s.app.Fail(err)
}

func (s *ShareVM) toggle() {
	if s.sh != nil {
		s.stop(false, nil)
		return
	}
	s.start()
}

func (s *ShareVM) start() {
	s.idle()
	s.State.Set(ShareStarting)
	s.app.Say("starting the share and mounting it...")
	var sh vault.Share
	var err error
	network := s.Network.Get()
	watch := s.CloseOnLock.Get()
	var events <-chan sessionwatch.Event
	wctx, cancel := context.WithCancel(context.Background())
	s.app.async(s.c.Busy, func() {
		if watch {
			// Fail closed: nothing to tell when the person has gone, nothing shared.
			if events, err = watchSession(wctx); err != nil {
				err = fmt.Errorf("not sharing: nothing can tell when the screen locks (%w); turn off \"Close when the screen locks\" to share anyway", err)
				return
			}
		}
		sh, err = s.c.sess.Share(context.Background(), network)
	}, func() {
		if err != nil {
			cancel()
			s.fail(err)
			return
		}
		if watch {
			s.watchCancel = cancel
			go s.watchDepartures(wctx, sh, events)
		} else {
			cancel()
		}
		s.sh = sh
		s.State.Set(ShareShared)
		s.Label.Set(LabelStop)
		s.URL.Set(sh.URL())
		s.MountPath.Set(sh.MountPath())
		if network {
			s.Scope.Set(ScopeNetwork)
			s.Addr.Set("listening on " + sh.Addr() + "; from another machine: smb://<this computer's address>:" + portOf(sh.Addr()) + "/" + nameOf(sh.URL()))
		} else {
			s.Scope.Set(ScopeLocal)
			s.Addr.Set("listening on " + sh.Addr())
		}
		s.c.notice()
		// A failed commit or server ends the share by itself. Not spawn: this
		// waits, and the tests run spawn at once.
		go func() {
			<-sh.Done()
			s.app.q.Post(func() {
				if s.sh == sh { // not already stopped by the user
					s.stop(true, nil)
				}
			})
		}()
	})
}

// stop unmounts and stops the share, on another goroutine. ended says the
// share ended by itself, so that is what is shown whatever Stop returns. When
// after is given it is told Stop's error and nothing is shown here; else the
// error, if any, is shown.
func (s *ShareVM) stop(ended bool, after func(error)) {
	sh := s.sh
	s.sh = nil // the watcher must not see it as a share that ended by itself
	var err error
	s.app.async(s.c.Busy, func() { err = sh.Stop() }, func() {
		if ended && err == nil {
			err = errShareEnded
		}
		s.idle()
		switch {
		case after != nil:
			after(err)
		case err != nil:
			s.fail(err)
		default:
			s.c.notice()
		}
	})
}

// halt stops the share at once, on the calling goroutine: the window is
// closing, and the container is closed right after.
func (s *ShareVM) halt() error {
	sh := s.sh
	if sh == nil {
		return nil
	}
	s.sh = nil
	return sh.Stop()
}

// watchDepartures reads the session events of a running share on its own
// goroutine, and hands a departure (Lock, Sleep, Shutdown) to the UI goroutine.
// The channel closing while the watch is still wanted is a departure too: macOS
// delivers one and closes, and a source that went away leaves nothing watching,
// so the container closes rather than stays open unprotected.
func (s *ShareVM) watchDepartures(ctx context.Context, sh vault.Share, events <-chan sessionwatch.Event) {
	for ev := range events {
		if ev.Gone() {
			break
		}
	}
	if ctx.Err() != nil { // the share ended or stopped: nobody is waiting for this
		return
	}
	s.app.q.Post(func() {
		if s.sh == sh {
			s.c.closeOnLock()
		}
	})
}

// nameOf is the share name in a share URL, smb://host:port/<name>.
func nameOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Path == "" {
		return vault.DefaultShareName
	}
	return path.Base(u.Path)
}

// portOf is the port of a host:port address.
func portOf(addr string) string {
	if _, port, err := net.SplitHostPort(addr); err == nil {
		return port
	}
	return addr
}

func (s *ShareVM) open() {
	if err := s.reveal(s.MountPath.Get()); err != nil {
		s.app.Fail(err)
	}
}
