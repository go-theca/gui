// SPDX-License-Identifier: BSD-3-Clause

package viewmodel

import (
	"context"

	"github.com/go-desktop/sessionwatch"
)

// This file is the only one that names the session-event library. The module
// is expected to move to another organisation: switching the import path here
// is the whole change.

// sessionEvent is one thing the session did (lock, sleep, shutdown, ...).
type sessionEvent = sessionwatch.Event

const (
	eventLock     = sessionwatch.Lock
	eventUnlock   = sessionwatch.Unlock
	eventSleep    = sessionwatch.Sleep
	eventResume   = sessionwatch.Resume
	eventShutdown = sessionwatch.Shutdown
)

// watchSession reports the session's events until its context ends; replaceable
// by tests.
var watchSession = sessionwatch.Watch

// quietWatch is a source that never reports anything and closes with its
// context.
func quietWatch(ctx context.Context) (<-chan sessionEvent, error) {
	ch := make(chan sessionEvent)
	go func() { <-ctx.Done(); close(ch) }()
	return ch, nil
}

// UseQuietSession is for the tests of the packages above this one, which must
// not watch the real session (a CI runner has none, and the share fails closed):
// it installs a source that never reports, and returns what puts the real one back.
func UseQuietSession() (restore func()) {
	saved := watchSession
	watchSession = quietWatch
	return func() { watchSession = saved }
}

// errNoSessionSource is what the library answers when this platform has no
// way to tell.
var errNoSessionSource = sessionwatch.ErrUnsupported
