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
	for _, prefix := range []string{"T/A/Type/window_1_1/", "T/A/Type/window_1_1"} {
		if files, err := a.GetFilesList(context.Background(), prefix); err == nil {
			t.Errorf("%v: no error, but the list %v", prefix, files)
		}
	}
	if files, err := a.GetFilesList(context.Background(), "T/A/Type/"); err != nil || len(files) != 0 {
		t.Errorf("not left out: %v, %v", files, err)
	}
	if err := os.Chmod(root+"T/A/Type/window_1_1", 0o444); err != nil { // the names can be read, the files not
		t.Fatal(err)
	}
	if files, err := a.GetFilesList(context.Background(), "T/A/Type/window_1_1/"); err == nil {
		t.Errorf("only names: no error, but the list %v", files)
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

func TestDirectoriesOfTheRootStay(t *testing.T) {
	root := t.TempDir() + "/"
	left := root + unfinishedDir + "/left" // by a crash
	write(t, left, time.Now().Add(-time.Hour))
	if err := os.MkdirAll(root+"lost+found", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(root+"T/empty", 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := NewAdapter(config{root}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the unfinished file stays", gone(left))
	waitUntil(t, "the empty directory stays", gone(root+"T"))
	time.Sleep(50 * time.Millisecond)
	// writing does not hold the lock, so nobody may take its directory away
	for _, dir := range []string{unfinishedDir, "lost+found"} {
		if gone(root + dir)() {
			t.Errorf("%v is gone", dir)
		}
	}
}

func TestUnfinishedFilesAreNeverListed(t *testing.T) {
	a, root := adapter(t, time.Hour)
	write(t, root+unfinishedDir+"/1", time.Now())
	write(t, root+"T/file", time.Now())
	for _, prefix := range []string{"", "./", ".", "T/../", "T/..", "./T/", "T/./f", "./.unf", "T//f"} {
		files, err := a.GetFilesList(context.Background(), prefix)
		want := 1
		if prefix == "./.unf" {
			want = 0
		}
		if err != nil || len(files) != want || want == 1 && files[0].Path != "T/file" {
			t.Errorf("%q: %v, %v", prefix, files, err)
		}
	}
}

func TestRootIsWrittenInAnyWay(t *testing.T) {
	t.Chdir(t.TempDir())
	const temporary, kept = "T/A/Type/window_1_1/agent/data.data", "T/A/Type/remote/state.data"
	for _, root := range []string{"./one/db", "two//db/", "three/../four"} {
		write(t, filepath.Join(root, temporary), time.Now())
		write(t, filepath.Join(root, kept), time.Now())
		a, err := NewAdapter(config{root})
		if err != nil {
			t.Fatal(err)
		}
		waitUntil(t, root+": a temporary file stays", gone(filepath.Join(root, temporary)))
		if files, err := a.GetFilesList(context.Background(), "T/"); err != nil || len(files) != 1 || files[0].Path != kept {
			t.Errorf("%v: %v, %v", root, files, err)
		}
	}
}

func TestTimeOfAFileFromTheFutureIsNotChanged(t *testing.T) { // that only works for the owner of the file
	a, root := adapter(t, time.Hour)
	path := root + "T/A/Type/window_1_1/agent/data.data"
	future := time.Now().AddDate(200, 0, 0).Truncate(time.Second)
	write(t, path, future)
	a.expiring = map[string]time.Time{path: {}}
	if wait := a.removeExpired(path); wait != time.Hour {
		t.Errorf("waits for %v", wait)
	}
	if info, err := os.Stat(path); err != nil || !info.ModTime().Equal(future) {
		t.Errorf("changed: %v, %v", info, err)
	}
	if wait := a.removeExpired(path); wait != 0 || !gone(path)() {
		t.Errorf("not removed, waits for %v", wait)
	}
}
