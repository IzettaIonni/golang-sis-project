# Golang SIS project - Text Analyzer

**Try it:** http://golang-sis-project.izettaioni.fvds.ru

A small Go web app that analyzes text. It counts words, unique words, characters and sentences and finds the most common word.
Every text becomes a task, and the tasks are processed in the background by a pool of worker goroutines.

KBTU, Golang Application Development, Fall 2026. Checkpoints 1, 2 and 3.

## How to use

**In the browser.** Open the link above, type or paste a text and press **Analyze** (or Ctrl/⌘ + Enter).
**Send examples** sends six texts at once, so you can see different workers take them.

**With curl.**

```
curl -X POST http://golang-sis-project.izettaioni.fvds.ru/tasks -d '{"text": "The cat sat. The cat ran!"}'
curl http://golang-sis-project.izettaioni.fvds.ru/tasks/1
```

**On your computer.** You need Go 1.27.

```
go run .
```

Then open http://localhost:8080.

## HTTP API

| method | path | what it does | success |
|--------|------|--------------|---------|
| `POST` | `/tasks` | creates a task from `{"text": "..."}` and puts it into the queue, does not wait for the result | `202 Accepted` |
| `GET` | `/tasks/{id}` | returns the task with its status and result | `200 OK` |
| `GET` | `/` | the web page | `200 OK` |

`POST /tasks` answers right away:

```json
{"id": 1, "text": "The cat sat. The cat ran!", "status": "queued"}
```

`GET /tasks/1` a moment later:

```json
{
  "id": 1,
  "text": "The cat sat. The cat ran!",
  "status": "completed",
  "result": {
    "words": 6,
    "unique_words": 4,
    "characters": 25,
    "sentences": 2,
    "most_common_word": "cat"
  },
  "worker_id": 2
}
```

A task goes `pending -> queued -> processing -> completed` or `failed`.
`result` is there only when the task is `completed`. A `failed` task has `error` instead:

```json
{"id": 2, "text": "?!...", "status": "failed", "error": "text contains no words", "worker_id": 1}
```

## Errors

Every error is JSON: `{"error": "..."}`.

| situation | status code | error |
|-----------|-------------|-------|
| broken JSON | `400 Bad Request` | `invalid JSON: unexpected EOF` |
| empty text or no `text` field | `400 Bad Request` | `text is empty` |
| body bigger than 1 MB | `400 Bad Request` | `invalid JSON: http: request body too large` |
| id is not a number | `400 Bad Request` | `task id must be a number` |
| task does not exist | `404 Not Found` | `task not found: id 42` |
| wrong method, like `DELETE /tasks/1` | `405 Method Not Allowed` | |
| queue is full | `503 Service Unavailable` | `queue is full` |
| server is shutting down | `503 Service Unavailable` | `pool is stopped` |

A text without words (like `?!...`) is accepted, but the task becomes `failed`.
A task that takes longer than the time limit becomes `failed` with `context deadline exceeded`.

## How it works

### Structure

```
main.go      - flags, HTTP server, graceful shutdown
api/         - HTTP handlers
worker/      - worker pool
task/        - Task struct and Store (in-memory storage)
analyzer/    - text validation and analysis
web/         - web page (one HTML file)
```

### Run and flags

```
go build -o sis .
./sis -addr :8080 -workers 3 -queue 10 -task-timeout 5s -shutdown-timeout 10s
```

All flags are optional, the values above are the defaults. `-web` sets the folder with the page (default `web`).

### HTTP API and the worker pool

`POST /tasks` does `store.Create(text)` (checks the text, status `pending`), then `pool.Submit(id)` (status `queued`, id goes into a buffered channel) and answers `202`.
It never analyzes the text itself. One of the workers takes the id from the channel, marks the task `processing`, analyzes it and saves the result.
If `Submit` fails (queue is full or the server is stopping), the handler deletes the task and answers `503`.

`GET /tasks/{id}` only reads from the store. The store has a `sync.RWMutex` and the pool has a `sync.Mutex`, so concurrent requests are safe.

### Cancellation and timeouts

The pool has its own context. For every task the worker makes `context.WithTimeout(poolCtx, taskTimeout)` and passes it to the analyzer, which checks `ctx.Err()` for every word.
If the time is over or the pool context is canceled, the task becomes `failed`, never `completed`.

The task does not use the request context, because `net/http` cancels it as soon as the handler returns.

### Graceful shutdown

On `Ctrl+C` or SIGTERM the server makes one context with `-shutdown-timeout` and:

1. `server.Shutdown(ctx)` stops taking new connections and waits for running requests
2. `pool.Shutdown(ctx)` closes the queue (new tasks get `503`), lets the workers finish what is already in the queue and waits for them

If the time runs out, the pool context is canceled, unfinished tasks become `failed`, and the timeout is written to the log.

### Tests

```
gofmt -l .
go vet ./...
go test ./...
go test -race ./...
```

The tests cover the analyzer, the store, the pool (timeouts, shutdown, full queue, concurrent submits) and the HTTP API (all status codes, concurrent requests, timeout, shutdown).
Concurrent tests wait on channels and `ctx.Done()` instead of `time.Sleep`.

### Deploy

Every push to `main` starts GitHub Actions: tests, Docker image build, copy to the VPS over SSH, `docker compose up -d`.
`docker compose` stops the old container with SIGTERM, so the graceful shutdown runs on every deploy.

Run the image locally:

```
docker build -t golang-sis-project .
docker run --rm -p 8080:8080 golang-sis-project
```
