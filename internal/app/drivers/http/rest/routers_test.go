// Part of the fork of benerages, under the Apache License, Version 2.0, see LICENSE

package rest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	stdlog "log"
	"maps"
	"net/http"
	"net/http/httptest"
	"runtime/pprof"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"openappsec.io/errors/errorloader"
	"openappsec.io/health"
	"openappsec.io/log"
	"openappsec.io/smartsync-shared-files/internal/app/sharedfiles"
	"openappsec.io/smartsync-shared-files/internal/pkg/filesdb/filesystem"
)

const timeoutBody = `{"messageId":"1111-002","message":"Service unavailable - request timeout","referenceId":"","severity":"High"}`

type testConf struct {
	Configuration
	root    string
	timeout time.Duration
}

func (c testConf) GetInt(string) (int, error) { return 0, nil }

func (c testConf) GetDuration(key string) (time.Duration, error) {
	if key == serverTimeoutConfKey {
		return c.timeout, nil
	}
	return time.Hour, nil
}

func (c testConf) GetString(key string) (string, error) {
	return map[string]string{
		"filesystem_db.root": c.root,
		errorsFilePathKey:    "../../../../../configs/error-responses.json",
		errorsCodeKey:        "1111",
	}[key], nil
}

type testHealth struct {
	HealthService
	ready func()
}

func (h testHealth) Ready(context.Context) health.ReadinessResponse {
	h.ready()
	return health.ReadinessResponse{Ready: true}
}

// storage is the real one, and also counts what it was asked for
type storage struct {
	SharedFilesService
	before func(path string) // runs before a file is read

	lock     sync.Mutex
	got, put map[string]int
}

func (s *storage) GetFile(ctx context.Context, path string) ([]byte, error) {
	if s.before != nil {
		s.before(path)
	}
	content, err := s.SharedFilesService.GetFile(ctx, path)
	s.lock.Lock()
	defer s.lock.Unlock()
	s.got[path]++
	return content, err
}

func (s *storage) PutFile(ctx context.Context, path string, content []byte) error {
	err := s.SharedFilesService.PutFile(ctx, path, content)
	s.lock.Lock()
	defer s.lock.Unlock()
	s.put[path]++
	return err
}

func (s *storage) calls() (got, put map[string]int) {
	s.lock.Lock()
	defer s.lock.Unlock()
	return maps.Clone(s.got), maps.Clone(s.put)
}

// service returns the storage and the handler of the server, with all of its middleware
func service(t *testing.T, timeout time.Duration, hs HealthService) (*storage, http.Handler, *Adapter) {
	t.Helper()
	log.SetOutput(io.Discard)
	conf := testConf{root: t.TempDir(), timeout: timeout}
	path, _ := conf.GetString(errorsFilePathKey)
	if err := errorloader.Configure(path, "1111"); err != nil { // main does this first, too
		t.Fatal(err)
	}
	fs, err := filesystem.NewAdapter(conf)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := sharedfiles.NewSharedFilesService(fs)
	if err != nil {
		t.Fatal(err)
	}
	s := &storage{SharedFilesService: svc, got: map[string]int{}, put: map[string]int{}}
	a, err := NewHTTPAdapter(context.Background(), conf, hs, s)
	if err != nil {
		t.Fatal(err)
	}
	return s, a.server.(*http.Server).Handler, a
}

func request(ctx context.Context, method, url string, body io.Reader) *http.Request {
	r, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		panic(err)
	}
	r.Header.Set("X-Tenant-Id", "T")
	return r
}

func content(path string) string { return "content of " + path }

func fill(t *testing.T, s *storage, paths []string) {
	t.Helper()
	for _, path := range paths {
		if err := s.SharedFilesService.PutFile(context.Background(), path, []byte(content(path))); err != nil {
			t.Fatal(err)
		}
	}
}

func check(t *testing.T, s *storage, paths []string) {
	t.Helper()
	for _, path := range paths {
		if got, err := s.SharedFilesService.GetFile(context.Background(), path); err != nil || string(got) != content(path) {
			t.Errorf("%v has the content %q, error %v", path, got, err)
		}
	}
}

func waitUntil(t *testing.T, what string, check func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !check(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal(what)
		}
	}
}

func names(kind string, count int) []string {
	paths := make([]string, count)
	for i := range paths {
		paths[i] = fmt.Sprintf("T/A/%v/remote/%v.data", kind, i)
	}
	return paths
}

// blocked is a body that ends when the channel is closed
type blocked chan struct{}

func (b blocked) Read([]byte) (int, error) { <-b; return 0, io.EOF }

// A request that runs longer than the timeout must still reach its own handler, whatever comes after it.
func TestRoutingStaysUntilTheHandlerHasEnded(t *testing.T) {
	s, handler, _ := service(t, 20*time.Millisecond, nil)
	_ = log.SetLevel("debug") // so that the middleware reads the body, which is where these requests wait
	defer func() { _ = log.SetLevel("info") }()
	const rounds, each = 8, 8
	read, written := names("read", rounds*each), names("written", rounds*each)
	fill(t, s, read)

	all := func(method string, paths []string, body func(path string) io.Reader) {
		var wg sync.WaitGroup
		for _, path := range paths {
			wg.Go(func() {
				handler.ServeHTTP(httptest.NewRecorder(), request(context.Background(), method, "/api/"+path, body(path)))
			})
		}
		wg.Wait()
	}
	for round := range rounds {
		from, to := round*each, (round+1)*each
		goOn := make(blocked)
		all(http.MethodGet, read[from:to], func(string) io.Reader { return goOn }) // until the timeout
		all(http.MethodPut, written[from:to], func(path string) io.Reader { return strings.NewReader(content(path)) })
		close(goOn)
	}

	waitUntil(t, "a request has not reached the storage", func() bool {
		got, put := s.calls()
		return len(got)+len(put) >= len(read)+len(written)
	})
	got, put := s.calls()
	for _, path := range read {
		if got[path] != 1 || put[path] != 0 {
			t.Errorf("GET %v: read %v times, written %v times", path, got[path], put[path])
		}
	}
	check(t, s, slices.Concat(read, written))
}

// The same with clients that go away, over connections, at the log level of the service.
// The number of requests is fixed, so that the race detector needs little memory.
func TestRequestsOfClientsThatHaveGoneDoNotDisturbOthers(t *testing.T) {
	s, handler, _ := service(t, 10*time.Second, nil)
	server := httptest.NewServer(handler)
	defer server.Close()

	const readers, reads, writers, writes = 24, 40, 8, 50
	read, written := names("read", readers), names("written", writers*writes)
	fill(t, s, read)
	send := func(ctx context.Context, client *http.Client, method, path string, body io.Reader) (int, error) {
		answer, err := client.Do(request(ctx, method, server.URL+"/api/"+path, body))
		if err != nil {
			return 0, err
		}
		_, _ = io.Copy(io.Discard, answer.Body)
		return answer.StatusCode, answer.Body.Close()
	}
	// Connections of their own: a request also fails if it waits for a connection that a request which has gone asked for.
	reading := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: readers}}
	writing := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: writers}}
	defer reading.CloseIdleConnections()
	defer writing.CloseIdleConnections()
	var clients sync.WaitGroup
	for i, path := range read {
		clients.Go(func() {
			for n := range reads {
				ctx, cancel := context.WithTimeout(context.Background(), time.Duration((i+7*n)%40)*50*time.Microsecond)
				_, _ = send(ctx, reading, http.MethodGet, path, nil)
				cancel()
			}
		})
	}
	for i := range writers {
		clients.Go(func() {
			for _, path := range written[i*writes : (i+1)*writes] {
				status, err := send(context.Background(), writing, http.MethodPut, path, strings.NewReader(content(path)))
				if status != http.StatusOK || err != nil {
					t.Errorf("PUT %v: status %v, error %v", path, status, err)
				}
			}
		})
	}
	clients.Wait()
	waitUntil(t, "a request does not end", func() bool {
		var goroutines strings.Builder
		_ = pprof.Lookup("goroutine").WriteTo(&goroutines, 1)
		return !strings.Contains(goroutines.String(), "timeoutHandler")
	})

	_, put := s.calls()
	for _, path := range read {
		if put[path] != 0 {
			t.Errorf("GET %v: written %v times", path, put[path])
		}
	}
	check(t, s, slices.Concat(read, written))
}

func TestPutFileWritesOnlyForPut(t *testing.T) {
	s, _, a := service(t, time.Second, nil)
	paths := names("read", 1)
	fill(t, s, paths)
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodDelete} {
		answer := httptest.NewRecorder()
		a.PutFile(answer, request(context.Background(), method, "/api/"+paths[0], http.NoBody))
		if answer.Code != http.StatusMethodNotAllowed {
			t.Errorf("%v: status %v", method, answer.Code)
		}
	}
	check(t, s, paths)
}

func TestEmptyPut(t *testing.T) {
	s, handler, _ := service(t, time.Second, nil)
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, request(context.Background(), http.MethodPut, "/api/T/A/empty.data", http.NoBody))
	got, err := s.SharedFilesService.GetFile(context.Background(), "T/A/empty.data")
	if answer.Code != http.StatusOK || err != nil || len(got) != 0 {
		t.Errorf("status %v, content %q, error %v", answer.Code, got, err)
	}
}

// messages collects the texts of the log
type messages struct {
	lock  sync.Mutex
	lines []string
}

func (m *messages) Write(line []byte) (int, error) {
	var entry struct {
		EventLogLevel string
		EventSource   struct{ TenantID string }
		EventData     struct{ EventMessage string }
	}
	err := json.Unmarshal(line, &entry)
	text := entry.EventData.EventMessage
	if strings.HasPrefix(text, "Request duration:") {
		text = "Request duration"
	}
	// from the start of a storage, also of an earlier test, whose directory is gone
	if text == "clean up root directory" || strings.HasPrefix(text, "cleanup skips ") {
		return len(line), err
	}
	m.lock.Lock()
	defer m.lock.Unlock()
	m.lines = append(m.lines, strings.TrimSpace(entry.EventLogLevel+" "+entry.EventSource.TenantID+" "+text))
	return len(line), err
}

func (m *messages) all() []string {
	m.lock.Lock()
	defer m.lock.Unlock()
	return slices.Clone(m.lines)
}

func TestAnswerAndLogAtTheTimeout(t *testing.T) {
	for path, want := range map[string][]string{
		"/health/ready": {"warning  finished handling request - context reached timeout"},
		"/api/T/A/x": {
			"info  new incoming request",
			"info T get file: T/A/x",
			"info T got file ok, file length: 16",
			"warning T finished handling request - context reached timeout",
			"info  Request duration",
		},
	} {
		t.Run(path, func(t *testing.T) {
			goOn := make(chan struct{})
			s, handler, _ := service(t, 20*time.Millisecond, testHealth{ready: func() { <-goOn }})
			fill(t, s, []string{"T/A/x"})
			s.before = func(string) { <-goOn }
			lines := &messages{}
			log.SetOutput(lines)
			defer log.SetOutput(io.Discard)
			server := httptest.NewServer(handler)
			defer server.Close()

			answer, err := server.Client().Do(request(context.Background(), http.MethodGet, server.URL+path, nil))
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(answer.Body)
			_ = answer.Body.Close()
			close(goOn)
			if err != nil || answer.StatusCode != http.StatusServiceUnavailable || string(body) != timeoutBody {
				t.Errorf("status %v, body %s, error %v", answer.StatusCode, body, err)
			}
			answer.Header.Del("Date")
			if header := fmt.Sprint(answer.Header); header != "map[Content-Length:[109] Content-Type:[text/plain; charset=utf-8]]" {
				t.Error(header)
			}
			waitUntil(t, "lines are missing in the log", func() bool { return len(lines.all()) >= len(want) })
			if got := lines.all(); !slices.Equal(got, want) {
				t.Errorf("log:\n%v", strings.Join(got, "\n"))
			}
		})
	}
}

// Only the connection of a request ends when its handler panics, before the timeout or after it.
func TestPanicEndsOnlyTheConnection(t *testing.T) {
	s, handler, _ := service(t, 50*time.Millisecond, nil)
	fill(t, s, []string{"T/A/x", "T/A/now", "T/A/late"})
	goOn := make(chan struct{})
	s.before = func(path string) {
		switch path {
		case "T/A/late":
			<-goOn
			fallthrough
		case "T/A/now":
			panic("test")
		}
	}
	server := httptest.NewUnstartedServer(handler)
	var written bytes.Buffer
	server.Config.ErrorLog = stdlog.New(&written, "", 0)
	server.Start()
	get := func(path string) (int, error) {
		answer, err := server.Client().Do(request(context.Background(), http.MethodGet, server.URL+"/api/"+path, nil))
		if err != nil {
			return 0, err
		}
		return answer.StatusCode, answer.Body.Close()
	}
	if status, err := get("T/A/now"); err == nil {
		t.Errorf("status %v instead of a closed connection", status)
	}
	if status, err := get("T/A/late"); status != http.StatusServiceUnavailable {
		t.Errorf("status %v, error %v", status, err)
	}
	close(goOn)
	if status, err := get("T/A/x"); status != http.StatusOK {
		t.Errorf("status %v, error %v", status, err)
	}
	server.Close()
	if text := written.String(); strings.Count(text, "panic serving") != 1 || !strings.Contains(text, ": test\n") {
		t.Errorf("log of the server: %v", text)
	}
}
