package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"sis/analyzer"
	"sis/task"
	"sis/worker"
)

type blockingProcessor struct {
	started chan string
	release chan struct{}
}

func newBlockingProcessor() *blockingProcessor {
	return &blockingProcessor{
		started: make(chan string, 100),
		release: make(chan struct{}),
	}
}

func (b *blockingProcessor) Process(ctx context.Context, text string) (analyzer.Result, error) {
	b.started <- text
	select {
	case <-b.release:
	case <-ctx.Done():
		return analyzer.Result{}, ctx.Err()
	}
	return analyzer.TextAnalyzer{}.Process(ctx, text)
}

func waitStarted(t *testing.T, b *blockingProcessor) {
	t.Helper()
	select {
	case <-b.started:
	case <-time.After(2 * time.Second):
		t.Fatal("task did not start")
	}
}

type testApp struct {
	url   string
	store *task.Store
	pool  *worker.Pool
	mux   *http.ServeMux
}

func newTestApp(t *testing.T, processor worker.Processor, workers, queueSize int, taskTimeout time.Duration) *testApp {
	t.Helper()
	store := task.NewStore()
	pool, err := worker.NewPool(store, processor, workers, queueSize, taskTimeout)
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	mux := NewHandler(store, pool)
	server := httptest.NewServer(mux)

	t.Cleanup(func() {
		server.Close()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		pool.Shutdown(ctx)
	})
	return &testApp{url: server.URL, store: store, pool: pool, mux: mux}
}

func (a *testApp) stopPool(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := a.pool.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}

func send(t *testing.T, method, url, body string) (int, task.Task) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()

	var got task.Task
	if resp.Header.Get("Content-Type") == "application/json" {
		if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
			t.Fatalf("decode response: %v", err)
		}
	}
	return resp.StatusCode, got
}

func TestCreateTask(t *testing.T) {
	b := newBlockingProcessor()
	app := newTestApp(t, b, 1, 5, time.Minute)

	code, first := send(t, "POST", app.url+"/tasks", `{"text": "first task"}`)
	if code != http.StatusAccepted {
		t.Fatalf("status code = %d, want %d", code, http.StatusAccepted)
	}
	waitStarted(t, b)

	code, second := send(t, "POST", app.url+"/tasks", `{"text": "The cat sat. The cat ran!"}`)
	if code != http.StatusAccepted {
		t.Fatalf("status code = %d, want %d", code, http.StatusAccepted)
	}
	if second.ID == first.ID {
		t.Errorf("ids must be unique, both are %d", first.ID)
	}
	if second.Status != task.StatusQueued {
		t.Errorf("status = %s, want %s", second.Status, task.StatusQueued)
	}
	if second.Text != "The cat sat. The cat ran!" {
		t.Errorf("text = %q", second.Text)
	}

	close(b.release)
	app.stopPool(t)
}

func TestCreateTaskResponseIsJSON(t *testing.T) {
	app := newTestApp(t, analyzer.TextAnalyzer{}, 1, 5, time.Minute)

	resp, err := http.Post(app.url+"/tasks", "application/json", strings.NewReader(`{"text": "Hello"}`))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()

	if got := resp.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want %q", got, "application/json")
	}
}

func TestCreateTaskBadRequest(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{"malformed JSON", `{"text": "Hello`},
		{"not JSON", `Hello world`},
		{"empty body", ``},
		{"text is a number", `{"text": 5}`},
		{"no text field", `{}`},
		{"empty text", `{"text": ""}`},
		{"only spaces", `{"text": "   "}`},
		{"body too large", `{"text": "` + strings.Repeat("a", maxBodySize) + `"}`},
	}

	app := newTestApp(t, analyzer.TextAnalyzer{}, 1, 5, time.Minute)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, got := send(t, "POST", app.url+"/tasks", tt.body)
			if code != http.StatusBadRequest {
				t.Errorf("status code = %d, want %d", code, http.StatusBadRequest)
			}
			if got.Error == "" {
				t.Error("want an error message in the response")
			}
		})
	}

	if n := len(app.store.List()); n != 0 {
		t.Errorf("store has %d tasks, want 0", n)
	}
}

func TestGetTask(t *testing.T) {
	b := newBlockingProcessor()
	app := newTestApp(t, b, 1, 5, time.Minute)

	_, created := send(t, "POST", app.url+"/tasks", `{"text": "The cat sat. The cat ran!"}`)
	waitStarted(t, b)

	code, got := send(t, "GET", fmt.Sprintf("%s/tasks/%d", app.url, created.ID), "")
	if code != http.StatusOK {
		t.Fatalf("status code = %d, want %d", code, http.StatusOK)
	}
	if got.Status != task.StatusProcessing {
		t.Errorf("status = %s, want %s", got.Status, task.StatusProcessing)
	}
	if got.WorkerID != 1 {
		t.Errorf("worker id = %d, want 1", got.WorkerID)
	}

	close(b.release)
	app.stopPool(t)

	code, got = send(t, "GET", fmt.Sprintf("%s/tasks/%d", app.url, created.ID), "")
	if code != http.StatusOK {
		t.Fatalf("status code = %d, want %d", code, http.StatusOK)
	}
	if got.Status != task.StatusCompleted {
		t.Errorf("status = %s, want %s", got.Status, task.StatusCompleted)
	}
	want := analyzer.Result{Words: 6, UniqueWords: 4, Characters: 25, Sentences: 2, MostCommonWord: "cat"}
	if got.Result != want {
		t.Errorf("result = %+v, want %+v", got.Result, want)
	}
}

func TestGetFailedTask(t *testing.T) {
	app := newTestApp(t, analyzer.TextAnalyzer{}, 1, 5, time.Minute)

	_, created := send(t, "POST", app.url+"/tasks", `{"text": "?!..."}`)
	app.stopPool(t)

	_, got := send(t, "GET", fmt.Sprintf("%s/tasks/%d", app.url, created.ID), "")
	if got.Status != task.StatusFailed {
		t.Errorf("status = %s, want %s", got.Status, task.StatusFailed)
	}
	if got.Error != analyzer.ErrNoWords.Error() {
		t.Errorf("error = %q, want %q", got.Error, analyzer.ErrNoWords.Error())
	}
}

func TestGetTaskErrors(t *testing.T) {
	tests := []struct {
		name     string
		method   string
		path     string
		wantCode int
	}{
		{"task does not exist", "GET", "/tasks/999", http.StatusNotFound},
		{"id is not a number", "GET", "/tasks/abc", http.StatusBadRequest},
		{"wrong method", "DELETE", "/tasks/1", http.StatusMethodNotAllowed},
		{"unknown path", "GET", "/users", http.StatusNotFound},
	}

	app := newTestApp(t, analyzer.TextAnalyzer{}, 1, 5, time.Minute)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, _ := send(t, tt.method, app.url+tt.path, "")
			if code != tt.wantCode {
				t.Errorf("status code = %d, want %d", code, tt.wantCode)
			}
		})
	}
}

func TestQueueFull(t *testing.T) {
	b := newBlockingProcessor()
	app := newTestApp(t, b, 1, 1, time.Minute)

	_, first := send(t, "POST", app.url+"/tasks", `{"text": "first"}`)
	waitStarted(t, b)
	_, second := send(t, "POST", app.url+"/tasks", `{"text": "second"}`)

	code, got := send(t, "POST", app.url+"/tasks", `{"text": "third"}`)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("status code = %d, want %d", code, http.StatusServiceUnavailable)
	}
	if got.Error != worker.ErrQueueFull.Error() {
		t.Errorf("error = %q, want %q", got.Error, worker.ErrQueueFull.Error())
	}
	if n := len(app.store.List()); n != 2 {
		t.Errorf("store has %d tasks, want 2", n)
	}

	close(b.release)
	app.stopPool(t)

	for _, id := range []int{first.ID, second.ID} {
		_, got := send(t, "GET", fmt.Sprintf("%s/tasks/%d", app.url, id), "")
		if got.Status != task.StatusCompleted {
			t.Errorf("task %d status = %s, want %s", id, got.Status, task.StatusCompleted)
		}
	}
}

func TestConcurrentRequests(t *testing.T) {
	app := newTestApp(t, analyzer.TextAnalyzer{}, 4, 100, time.Minute)

	const n = 50
	ids := make([]int, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			body := fmt.Sprintf(`{"text": "task%d %s"}`, i, strings.Repeat("go ", i+1))
			resp, err := http.Post(app.url+"/tasks", "application/json", strings.NewReader(body))
			if err != nil {
				t.Errorf("POST: %v", err)
				return
			}
			defer resp.Body.Close()

			if resp.StatusCode != http.StatusAccepted {
				t.Errorf("status code = %d, want %d", resp.StatusCode, http.StatusAccepted)
				return
			}
			var created task.Task
			if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
				t.Errorf("decode: %v", err)
				return
			}
			ids[i] = created.ID

			get, err := http.Get(fmt.Sprintf("%s/tasks/%d", app.url, created.ID))
			if err != nil {
				t.Errorf("GET: %v", err)
				return
			}
			get.Body.Close()
			if get.StatusCode != http.StatusOK {
				t.Errorf("GET status code = %d, want %d", get.StatusCode, http.StatusOK)
			}
		}()
	}
	wg.Wait()
	app.stopPool(t)

	seen := make(map[int]bool)
	for i, id := range ids {
		if seen[id] {
			t.Errorf("id %d was given twice", id)
		}
		seen[id] = true

		got, err := app.store.Get(id)
		if err != nil {
			t.Errorf("Get(%d): %v", id, err)
			continue
		}
		if got.Status != task.StatusCompleted {
			t.Errorf("task %d status = %s, want %s", id, got.Status, task.StatusCompleted)
		}
		if got.Result.Words != i+2 {
			t.Errorf("task %d words = %d, want %d", id, got.Result.Words, i+2)
		}
	}
}

func TestRequestContextDoesNotCancelTask(t *testing.T) {
	b := newBlockingProcessor()
	app := newTestApp(t, b, 1, 5, time.Minute)

	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequestWithContext(ctx, "POST", "/tasks", strings.NewReader(`{"text": "Hello world"}`))
	rec := httptest.NewRecorder()
	app.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status code = %d, want %d", rec.Code, http.StatusAccepted)
	}

	waitStarted(t, b)
	cancel()
	close(b.release)
	app.stopPool(t)

	tasks := app.store.List()
	if len(tasks) != 1 || tasks[0].Status != task.StatusCompleted {
		t.Errorf("want one completed task, got %+v", tasks)
	}
}

func TestTaskTimeout(t *testing.T) {
	b := newBlockingProcessor()
	app := newTestApp(t, b, 1, 5, 10*time.Millisecond)

	_, created := send(t, "POST", app.url+"/tasks", `{"text": "Hello world"}`)
	app.stopPool(t)

	_, got := send(t, "GET", fmt.Sprintf("%s/tasks/%d", app.url, created.ID), "")
	if got.Status != task.StatusFailed {
		t.Errorf("status = %s, want %s", got.Status, task.StatusFailed)
	}
	if got.Error != context.DeadlineExceeded.Error() {
		t.Errorf("error = %q, want %q", got.Error, context.DeadlineExceeded.Error())
	}
}

func TestCreateTaskAfterShutdown(t *testing.T) {
	app := newTestApp(t, analyzer.TextAnalyzer{}, 1, 5, time.Minute)
	app.stopPool(t)

	code, got := send(t, "POST", app.url+"/tasks", `{"text": "Hello world"}`)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("status code = %d, want %d", code, http.StatusServiceUnavailable)
	}
	if got.Error != worker.ErrPoolStopped.Error() {
		t.Errorf("error = %q, want %q", got.Error, worker.ErrPoolStopped.Error())
	}
	if n := len(app.store.List()); n != 0 {
		t.Errorf("store has %d tasks, want 0", n)
	}
}
