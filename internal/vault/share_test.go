// SPDX-License-Identifier: BSD-3-Clause

package vault

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-fileshare/localshare"
	exfat "github.com/go-filesystems/exfat"
	"github.com/go-theca/theca"
)

// openForShare opens a fresh container, formatted with exFAT when asked, with
// the mount turned off: a test never mounts anything in the file manager.
func openForShare(t *testing.T, withFS bool) *Session {
	t.Helper()
	// 4 MiB is about the least exFAT takes.
	path := filepath.Join(t.TempDir(), "c.theca")
	fs := FSRaw
	if withFS {
		fs = FSExFAT // made by Create itself, as the GUI does
	}
	if _, err := (&Service{Hint: 1}).Create(CreateRequest{Path: path, Size: "4M", FS: fs, Password: []byte("pw")}); err != nil {
		t.Fatal(err)
	}
	sess, err := (&Service{Hint: 1}).Open(context.Background(), UnlockRequest{Path: path, Password: []byte("pw")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sess.Close() })
	sess.shareOpts.Mount = false
	return sess
}

func TestShareDefaultsAreLoopbackAndMounted(t *testing.T) {
	want := func(o localshare.Options) bool {
		return o.Addr == "127.0.0.1:0" && o.Name == "" && o.ServerName == "THECA" && o.UserPrefix == "theca-" &&
			o.Every == 5*time.Second && o.Mount && !o.Network && !o.ReadOnly && o.Commit == nil && o.Credential == nil
	}
	if !want(shareOptions) {
		t.Fatalf("shareOptions %+v", shareOptions)
	}
	path, _ := newContainer(t, PolicyAny)
	sess, err := (&Service{Hint: 1}).Open(context.Background(), UnlockRequest{Path: path, Password: []byte("pw")})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	if !want(sess.shareOpts) {
		t.Fatalf("a session shares with %+v", sess.shareOpts)
	}
}

func TestShareStartsAndStops(t *testing.T) {
	sess := openForShare(t, true)
	sh, err := sess.Share(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sh.URL(), "smb://127.0.0.1:") || !strings.HasSuffix(sh.URL(), "/c") || sh.MountPath() != "" {
		t.Fatalf("URL %q, mount %q", sh.URL(), sh.MountPath())
	}
	select {
	case <-sh.Done():
		t.Fatal("ended at once")
	default:
	}
	if err := sh.Stop(); err != nil {
		t.Fatal(err)
	}
	<-sh.Done()
	if sh.Err() != nil {
		t.Fatal(sh.Err())
	}
	// The session still owns the container: it can be used and closed.
	if _, err := sess.Verify(); err != nil {
		t.Fatalf("verify after the share: %v", err)
	}
}

// A network share listens on every interface and says so; its password is a
// secret that exists but is not in the URL or the address.
func TestNetworkShare(t *testing.T) {
	sess := openForShare(t, true)
	sh, err := sess.Share(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer sh.Stop()
	if !strings.HasPrefix(sh.Addr(), "0.0.0.0:") && !strings.HasPrefix(sh.Addr(), "[::]:") {
		t.Errorf("Addr %q", sh.Addr())
	}
	if !strings.HasPrefix(sh.URL(), "smb://127.0.0.1:") {
		t.Errorf("URL %q", sh.URL())
	}
	var pw string
	sh.RevealPassword(func(b []byte) { pw = string(b) })
	if len(pw) < 30 || strings.Contains(sh.URL()+sh.Addr(), pw) {
		t.Errorf("password %d chars, in the URL or address: %v", len(pw), strings.Contains(sh.URL()+sh.Addr(), pw))
	}
	// What the library was asked for: the network option, nothing looser.
	var got localshare.Options
	saved := startShare
	t.Cleanup(func() { startShare = saved })
	startShare = func(_ context.Context, _ *theca.Container, o localshare.Options) (*localshare.Share, error) {
		got = o
		return nil, errors.New("stop")
	}
	sess.Share(context.Background(), true)
	if !got.Network || got.Addr != networkAddr {
		t.Errorf("network options %+v", got)
	}
	sess.Share(context.Background(), false)
	if got.Network || got.Addr != "127.0.0.1:0" {
		t.Errorf("loopback options %+v", got)
	}
}

func TestCreateExFAT(t *testing.T) {
	// The volume holds exFAT, laid through the container.
	sess := openForShare(t, true)
	fsys, err := exfat.OpenReader(sess.c, sess.c.Size())
	if err != nil {
		t.Fatalf("no exFAT inside: %v", err)
	}
	fsys.Close()
	// A raw volume holds none.
	raw := openForShare(t, false)
	if fsys, err := exfat.OpenReader(raw.c, raw.c.Size()); err == nil {
		fsys.Close()
		t.Fatal("a raw volume holds exFAT")
	}
}

func TestCreateExFATRefusesATooSmallVolume(t *testing.T) {
	path := filepath.Join(t.TempDir(), "small.theca")
	code, err := (&Service{Hint: 1}).Create(CreateRequest{Path: path, Size: "4K", FS: FSExFAT, Password: []byte("pw")})
	if err == nil || code != "" || !strings.Contains(err.Error(), "formatting exFAT") {
		t.Fatalf("code %q, err %v", code, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the half-made container was left: %v", err)
	}
}

func TestShareRefusals(t *testing.T) {
	// A container with no exFAT inside: a plain refusal, no share left behind.
	sess := openForShare(t, false)
	sh, err := sess.Share(context.Background(), false)
	if sh != nil || err == nil || !strings.Contains(err.Error(), "nothing to share") || !strings.Contains(err.Error(), localshare.ErrNoFilesystem.Error()) {
		t.Fatalf("raw container: %v %v", sh, err)
	}
	// A volume that is not a real container cannot be served.
	s := &Session{c: &brokenVolume{}}
	if sh, err := s.Share(context.Background(), false); sh != nil || err == nil {
		t.Fatalf("not a container: %v %v", sh, err)
	}
}

// The share opens itself in the file manager: it is the mounted share's own
// Reveal, and a share that is not mounted (the test turns the mount off) says so.
func TestShareRevealNeedsAMount(t *testing.T) {
	sess := openForShare(t, true)
	sh, err := sess.Share(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if err := sh.Reveal(); !errors.Is(err, localshare.ErrNotMounted) {
		t.Errorf("Reveal of an unmounted share: %v", err)
	}
	if err := sh.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := sh.Reveal(); !errors.Is(err, localshare.ErrNotMounted) {
		t.Errorf("Reveal after Stop: %v", err)
	}
}

func TestShareName(t *testing.T) {
	long := strings.Repeat("é", 60) // 120 bytes
	for _, c := range []struct{ in, want string }{
		{"work", "work"},
		{"My Vault", "My Vault"},
		{"a/b\\c", "a_b_c"},
		{`x:y|z<w>"q"`, "x_y_z_w__q_"},
		{"a[b]c+d=e;f,g*h?i", "a_b_c_d_e_f_g_h_i"},
		{"tab\there\x7f", "tab_here_"},
		{"  .name. ", "name"},
		{"", DefaultShareName},
		{"...", DefaultShareName},
		{"\xff", DefaultShareName[:0] + "_"},
		{long[:80], strings.Repeat("é", 40)},
		{long, strings.Repeat("é", 40)},
		{strings.Repeat("a", 79) + "é", strings.Repeat("a", 79)},
	} {
		got := ShareName(c.in)
		if got != c.want || len(got) > 80 {
			t.Errorf("ShareName(%q) = %q (%d bytes), want %q", c.in, got, len(got), c.want)
		}
	}
}

func TestContainerName(t *testing.T) {
	for in, want := range map[string]string{
		"/home/me/work.theca": "work",
		"work":                "work",
		"/a/b/archive.tar.th": "archive.tar",
		"/a/.hidden":          "",
	} {
		if got := containerName(in); got != want {
			t.Errorf("containerName(%q) = %q, want %q", in, got, want)
		}
	}
}

// The volume carries the container's name, made safe for an SMB share name.
func TestShareIsNamedAfterTheContainer(t *testing.T) {
	sess := openForShare(t, true)
	sess.name = "My: vault"
	sh, err := sess.Share(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer sh.Stop()
	if !strings.HasSuffix(sh.URL(), "/My_%20vault") && !strings.HasSuffix(sh.URL(), "/My_ vault") {
		t.Errorf("URL %q", sh.URL())
	}
}

// The password is handed out to a callback only, as a copy wiped when the
// callback returns, and never after the share stops.
func TestSharePasswordIsWipedAfterTheCallback(t *testing.T) {
	sess := openForShare(t, true)
	sh, err := sess.Share(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	var held []byte
	var seen int
	sh.RevealPassword(func(b []byte) { held, seen = b, len(b) })
	if seen < 30 {
		t.Fatalf("no password: %d bytes", seen)
	}
	for _, b := range held {
		if b != 0 {
			t.Fatal("the password copy was not wiped when the callback returned")
		}
	}
	if err := sh.Stop(); err != nil {
		t.Fatal(err)
	}
	called := false
	sh.RevealPassword(func([]byte) { called = true })
	if called {
		t.Error("the callback ran after Stop")
	}
}

// A start that fails returns the error and no share.
func TestShareFailedStart(t *testing.T) {
	sess := openForShare(t, true)
	saved := startShare
	t.Cleanup(func() { startShare = saved })
	startShare = func(context.Context, *theca.Container, localshare.Options) (*localshare.Share, error) {
		return nil, errors.New("listen failed")
	}
	if sh, err := sess.Share(context.Background(), false); sh != nil || err == nil || err.Error() != "listen failed" {
		t.Fatalf("%v %v", sh, err)
	}
}
