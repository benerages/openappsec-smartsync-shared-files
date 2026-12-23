// Part of the fork of benerages, under the Apache License, Version 2.0, see LICENSE

package filesystem

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func write(t *testing.T, path string, modified time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, modified, modified); err != nil {
		t.Fatal(err)
	}
}

func waitUntil(t *testing.T, what string, check func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !check(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal(what)
		}
	}
}

func gone(path string) func() bool {
	return func() bool { _, err := os.Stat(path); return os.IsNotExist(err) }
}

func TestReadersGetWholeFiles(t *testing.T) {
	a, _ := adapter(t, time.Hour)
	ctx := context.Background()
	const path = "T/A/remote/confidence.data"
	content := bytes.Repeat([]byte("x"), 1<<20)
	if err := a.PutFile(ctx, path, content, false); err != nil {
		t.Fatal(err)
	}
	done := make(chan error)
	go func() {
		var err error
		for i := 0; i < 200 && err == nil; i++ {
			err = a.PutFile(ctx, path, content, false)
		}
		done <- err
	}()
	for incomplete := 0; ; {
		select {
		case err := <-done:
			if err != nil || incomplete > 0 {
				t.Errorf("%v incomplete files, error %v", incomplete, err)
			}
			return
		default:
			if got, err := a.GetFile(ctx, path); err != nil || len(got) != len(content) {
				incomplete++
			}
		}
	}
}

func TestFileFromTheFutureExpires(t *testing.T) { // the clock was ahead when it was written
	a, root := adapter(t, 100*time.Millisecond)
	path := root + "T/A/Type/window_1_1/agent/data.data"
	write(t, path, time.Now().Add(1000*time.Hour))
	a.lock.Lock()
	a.expireLater(path)
	a.lock.Unlock()
	waitUntil(t, "the file stays", gone(path))
}

func TestEmptyDirectoriesAreRemoved(t *testing.T) {
	a, root := adapter(t, 100*time.Millisecond)
	ctx := context.Background()
	if err := a.PutFile(ctx, "T/A/tuning/decisions.data", []byte("x"), false); err != nil {
		t.Fatal(err)
	}
	if err := a.PutFile(ctx, "T/A/Type/window_1_1/agent/data.data", []byte("x"), true); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the directory stays", gone(root+"T/A/Type"))
	if _, err := a.GetFile(ctx, "T/A/tuning/decisions.data"); err != nil {
		t.Error(err)
	}
}

func TestUnreadableDirectoryIsNoEmptyList(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root may read everything")
	}
	a, root := adapter(t, time.Hour)
	write(t, root+"T/A/Type/window_1_1/data", time.Now())
	if err := os.Chmod(root+"T/A/Type/window_1_1", 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(root+"T/A/Type/window_1_1", 0o755)
	if files, err := a.GetFilesList(context.Background(), "T/A/Type/window_1_1/"); err == nil {
		t.Errorf("no error, but the list %v", files)
	}
	for _, prefix := range []string{"T/none/", "T/A/Type/none/x"} {
		if files, err := a.GetFilesList(context.Background(), prefix); err != nil || len(files) != 0 {
			t.Errorf("%v: %v, %v", prefix, files, err)
		}
	}
}

func TestStartInAnyDirectory(t *testing.T) { // the name of the root says nothing about its files
	root := filepath.Join(t.TempDir(), "remote", "tuning", "db")
	temporary, kept := root+"/T/A/Type/window_1_1/agent/data.data", root+"/T/A/Type/remote/state.data"
	write(t, temporary, time.Now())
	write(t, kept, time.Now())
	if _, err := NewAdapter(config{root}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "a temporary file stays", gone(temporary))
	if gone(kept)() {
		t.Error("the state is gone")
	}
}
