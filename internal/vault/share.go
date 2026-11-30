// SPDX-License-Identifier: BSD-3-Clause

package vault

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-fileshare/localshare"
	"github.com/go-theca/theca"
	"github.com/go-theca/theca/share"
)

// Share is a running share of the exFAT filesystem inside an unlocked
// container, as the GUI uses it: a go-fileshare/localshare share over the
// container's own device. Its password is a secret: localshare holds it as bytes,
// wipes it at Stop, and hands out a wiped copy only to RevealPassword's callback.
type Share interface {
	// URL is the share's address as a client on this machine reaches it,
	// smb://127.0.0.1:<port>/<name>.
	URL() string
	// Addr is where it listens, 127.0.0.1:<port> or, on the network, [::]:<port>.
	Addr() string
	// RevealPassword calls f with a copy of the account's password, a SECRET: f
	// must not keep, log or retain the slice, which is wiped when f returns. f is
	// not called after Stop. There is no accessor that returns a string.
	RevealPassword(f func(password []byte))
	// Reveal opens the mounted share in the file manager (it does not wait for
	// it). It returns localshare.ErrNotMounted when the share is not mounted or
	// has stopped.
	Reveal() error
	// MountPath is where the file manager mounted it.
	MountPath() string
	// Done is closed when the share ends by itself (a failed commit or server).
	Done() <-chan struct{}
	// Err is why it ended, once Done is closed.
	Err() error
	// Stop unmounts, closes the server and the filesystem; it never closes the
	// container, and may be called again.
	Stop() error
}

// shareOptions is what the GUI always asks for: loopback only, a free port, a
// commit every five seconds, mounted in the file manager with no dialog. The
// share's Name is the container's, set per session (ShareName).
var shareOptions = localshare.Options{
	Addr: "127.0.0.1:0", ServerName: "THECA", UserPrefix: share.UserPrefix,
	Every: 5 * time.Second, Mount: true,
}

// DefaultShareName is the share name when a container's name leaves nothing.
const DefaultShareName = "theca"

// maxShareName is the longest SMB share name (MS-SMB2 3.3.5.7 / MS-FSCC: 80
// characters).
const maxShareName = 80

// shareNameForbidden are the characters an SMB share name may not hold, besides
// control characters (MS-SRVS 3.1.6.8 NetprPathType: \ / [ ] : | < > + = ; , * ?
// and the quote).
const shareNameForbidden = "\\/[]:|<>+=;,*?\""

// ShareName turns a container's name into the name its volume shows in the file
// manager: every character an SMB share name cannot hold (and every control
// character) becomes '_', spaces and dots are trimmed from the ends (Windows
// drops them), it is cut to 80 bytes on a character boundary, and a name that
// leaves nothing is DefaultShareName.
func ShareName(name string) string {
	var b strings.Builder
	for _, r := range name {
		if r == utf8.RuneError || r < ' ' || r == 0x7f || strings.ContainsRune(shareNameForbidden, r) {
			r = '_'
		}
		b.WriteRune(r)
	}
	out := strings.Trim(b.String(), " .")
	for len(out) > maxShareName {
		_, n := utf8.DecodeLastRuneInString(out)
		out = out[:len(out)-n]
	}
	out = strings.Trim(out, " .")
	if out == "" {
		return DefaultShareName
	}
	return out
}

// startShare is localshare.ServeDevice over the container's device, replaceable
// by tests.
var startShare = func(ctx context.Context, c *theca.Container, o localshare.Options) (*localshare.Share, error) {
	return localshare.ServeDevice(ctx, theca.Device(c), o)
}

// networkAddr is where a network share listens: every interface, a free port.
const networkAddr = "0.0.0.0:0"

// Share serves the exFAT filesystem inside the container over SMB and mounts
// it in the file manager. On loopback by default; with network, on every
// interface, and the server then REQUIRES signing and encryption of every
// client (theca's share.Options.Network). The container stays open and owned
// by the Session: stop the share, then close the session.
func (s *Session) Share(ctx context.Context, network bool) (Share, error) {
	c, ok := s.c.(*theca.Container)
	if !ok {
		return nil, errors.New("this container cannot be shared")
	}
	o := s.shareOpts
	o.Name = ShareName(s.name)
	if network {
		o.Addr, o.Network = networkAddr, true
	}
	ls, err := startShare(ctx, c, o)
	if err != nil {
		if errors.Is(err, localshare.ErrNoFilesystem) {
			return nil, fmt.Errorf("nothing to share, %w", err)
		}
		return nil, err
	}
	return ls, nil
}
