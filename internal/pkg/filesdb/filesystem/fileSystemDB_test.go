// Part of the fork of benerages, under the Apache License, Version 2.0, see LICENSE

package filesystem

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"openappsec.io/errors"
	"openappsec.io/smartsync-shared-files/internal/models"
)

func adapter(t *testing.T, ttl time.Duration) (*Adapter, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "db") + "/"
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "../outside"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &Adapter{root: root, ttl: ttl}, root
}

func TestPaths(t *testing.T) {
	a, root := adapter(t, time.Hour)
	ctx := context.Background()
	for _, path := range []string{"T/A/remote/x", "/T/A/remote/y", "T//A/remote/z..data"} {
		if err := a.PutFile(ctx, path, []byte("content"), false); err != nil {
			t.Errorf("put %q: %v", path, err)
		}
		if got, err := a.GetFile(ctx, path); err != nil || string(got) != "content" {
			t.Errorf("get %q: %q, %v", path, got, err)
		}
	}
	for _, prefix := range []string{"T/A/", "/T/A/", "T", ""} {
		if files, err := a.GetFilesList(ctx, prefix); err != nil || len(files) != 3 || files[0].Path[0] != 'T' {
			t.Errorf("list %q: %v, %v", prefix, files, err)
		}
	}
	for _, path := range []string{"../outside", "/../outside", "T/../../outside", "..", "//../outside"} {
		if got, err := a.GetFile(ctx, path); !errors.IsClass(err, errors.ClassNotFound) {
			t.Errorf("get %q: %q, %v", path, got, err)
		}
		if err := a.PutFile(ctx, path, []byte("changed"), false); err == nil {
			t.Errorf("put %q works", path)
		}
		if files, err := a.GetFilesList(ctx, path); err == nil {
			t.Errorf("list %q: %v", path, files)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(root, "../outside")); string(got) != "secret" {
		t.Error("a file outside of the root was changed")
	}
}

func TestListNames(t *testing.T) {
	a, root := adapter(t, time.Hour)
	ctx := context.Background()
	for _, path := range []string{"T/[::1]/x", `T/a\b/x`, "T/*/x", "T/c/x"} {
		if err := a.PutFile(ctx, path, []byte("content"), false); err != nil {
			t.Fatal(err)
		}
		if files, err := a.GetFilesList(ctx, path[:len(path)-1]); err != nil || len(files) != 1 || files[0].Path != path {
			t.Errorf("list for %q: %v, %v", path, files, err)
		}
	}
	if os.Getuid() == 0 {
		return // root may read everything
	}
	if err := os.Mkdir(root+"lost+found", 0); err != nil {
		t.Fatal(err)
	}
	if files, err := a.GetFilesList(ctx, ""); err != nil || len(files) != 4 {
		t.Errorf("list with an unreadable directory: %v, %v", files, err)
	}
}

func TestCarryOnIsKeptLonger(t *testing.T) {
	const ttl = 100 * time.Millisecond
	a, root := adapter(t, ttl)
	const carryOn, other = "T/A/Type/Confidence/window_1_1/msrv/carry-on.data", "T/A/Type/Confidence/window_1_1/agent/data.data"
	for _, path := range []string{carryOn, other} {
		if err := a.PutFile(context.Background(), path, []byte("x"), false); err != nil {
			t.Fatal(err)
		}
	}
	if !models.IsTempFile(carryOn) {
		t.Error("carried on data is kept for ever")
	}
	if got := (&Adapter{ttl: 48 * time.Hour}).timeToLive(root + carryOn); got != 48*time.Hour {
		t.Errorf("a longer time to live becomes %v", got)
	}
	for age, want := range map[time.Duration]string{time.Hour: "carry-on", 27 * time.Hour: "carry-on", 29 * time.Hour: ""} {
		written := time.Now().Add(-age)
		write(t, root+carryOn, written) // also creates the directory, which goes with its last file
		for _, path := range []string{carryOn, other} {
			_ = os.Chtimes(root+path, written, written) // the other one is gone after the first time
			a.removeExpired(root + path)
		}
		_, carryOnErr := os.Stat(root + carryOn)
		if _, err := os.Stat(root + other); err == nil {
			t.Errorf("%v: another temporary file is kept as well", age)
		}
		if got := carryOnErr == nil; got != (want != "") {
			t.Errorf("%v: carried on data is kept: %v", age, got)
		}
	}
}

type config struct{ root string }

func (c config) GetString(string) (string, error)          { return c.root, nil }
func (c config) GetDuration(string) (time.Duration, error) { return 500 * time.Millisecond, nil }

func TestStart(t *testing.T) {
	root := filepath.Join(t.TempDir(), "db")
	old := root + "/T/A/Type/Confidence/window_1_1/agent/data.data"
	if err := os.MkdirAll(filepath.Dir(old), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(old, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := NewAdapter(config{root}) // without a slash at the end
	if err != nil {
		t.Fatal(err)
	}
	if got, err := a.GetFile(context.Background(), "T/A/Type/Confidence/window_1_1/agent/data.data"); err != nil || string(got) != "old" {
		t.Errorf("get: %q, %v", got, err)
	}
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if _, err := os.Stat(old); os.IsNotExist(err) {
			return
		}
		if time.Now().After(end) {
			t.Fatal("a temporary file of the previous run stays")
		}
	}
}

func TestExpiry(t *testing.T) {
	t.Parallel()
	const ttl = 4 * time.Second
	a, root := adapter(t, ttl)
	ctx := context.Background()
	exists := func(name string) bool { _, err := os.Stat(root + name); return err == nil }
	put := func(name string, temp bool) {
		if err := a.PutFile(ctx, name, []byte("x"), temp); err != nil {
			t.Fatal(err)
		}
	}
	put("once", true)
	put("twice", true)
	put("kept", false)
	time.Sleep(ttl / 2)
	put("twice", true)
	time.Sleep(ttl * 3 / 4)
	if exists("once") || !exists("twice") || !exists("kept") {
		t.Errorf("after the first time: once %v, twice %v, kept %v", exists("once"), exists("twice"), exists("kept"))
	}
	time.Sleep(ttl / 2)
	if exists("twice") || !exists("kept") {
		t.Errorf("after the second time: twice %v, kept %v", exists("twice"), exists("kept"))
	}
}
