// Part of the fork of benerages, under the Apache License, Version 2.0, see LICENSE

package filesystem

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"openappsec.io/errors"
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

func TestExpiry(t *testing.T) {
	const ttl = 400 * time.Millisecond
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
