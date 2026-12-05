# Golang SIS project - Text Analyzer

KBTU, Golang Application Development, Fall 2026. Checkpoint 1 + Checkpoint 2 + Checkpoint 3.

The project is hosted on a VPS and you can try it here: http://golang-sis-project.izettaioni.fvds.ru

It is updated automatically after every push to `main` (see [Deploy](#deploy)).

## What it does

The program takes some text and counts:

- words
- unique words
- characters
- sentences
- the most common word

Every text is a task. Tasks are stored in memory and processed by several worker goroutines at the same time.
There is an HTTP API to create tasks and check their results, and a small web page that uses this API.

Example: `"The cat sat. The cat ran!"` gives 6 words, 4 unique, 25 characters, 2 sentences, most common word `cat`.

Empty text (or only spaces) is not accepted. Text without any words, like `"?!..."`, is accepted, but processing fails and the task becomes `failed`.

## How to run

You need Go 1.27 (see `go.mod`).

```
go run .
```

Then open http://localhost:8080 in the browser, or use `curl` (see below).

Build a binary:

```
go build -o sis .
./sis
```

Flags:

| flag | default | meaning |
|------|---------|---------|
| `-addr` | `:8080` | address to listen on |
| `-workers` | `3` | number of workers |
| `-queue` | `10` | size of the task queue |
| `-task-timeout` | `5s` | time limit for one task |
| `-shutdown-timeout` | `10s` | time limit for shutdown |
| `-web` | `web` | folder with the web page |

Example: `go run . -addr :9000 -workers 5 -queue 50`

Stop the server with `Ctrl+C` (or `kill`, which sends SIGTERM).

## Structure

```
main.go      - flags, HTTP server, graceful shutdown
analyzer/    - text validation and analysis
task/        - Task struct and Store (in-memory storage)
worker/      - worker pool
api/         - HTTP handlers
web/         - web page (one HTML file)
```

## HTTP API

### Create a task

```
POST /tasks
Content-Type: application/json

{"text": "The cat sat. The cat ran!"}
```

```
curl -i -X POST localhost:8080/tasks -d '{"text": "The cat sat. The cat ran!"}'
```

Response `202 Accepted`:

```json
{"id": 1, "text": "The cat sat. The cat ran!", "status": "queued"}
```

The server does not wait for the analysis. It only creates the task, puts it into the queue and answers.

### Get a task

```
GET /tasks/{id}
```

```
curl localhost:8080/tasks/1
```

Response `200 OK`:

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

`result` is there only when the task is `completed`. A `failed` task has `error` instead:

```json
{"id": 2, "text": "?!...", "status": "failed", "error": "text contains no words", "worker_id": 1}
```

### Errors

All errors look like `{"error": "..."}`.

| situation | status code | example error |
|-----------|-------------|---------------|
| broken JSON | `400 Bad Request` | `invalid JSON: unexpected EOF` |
| empty text or no `text` field | `400 Bad Request` | `text is empty` |
| body bigger than 1 MB | `400 Bad Request` | `invalid JSON: http: request body too large` |
| id is not a number | `400 Bad Request` | `task id must be a number` |
| task does not exist | `404 Not Found` | `task not found: id 42` |
| queue is full | `503 Service Unavailable` | `queue is full` |
| server is shutting down | `503 Service Unavailable` | `pool is stopped` |
| wrong method, like `DELETE /tasks/1` | `405 Method Not Allowed` | |

### Web page

`GET /` returns `web/index.html`. You can type a text there or press "Send examples" to send six texts at once.
The page sends `POST /tasks` and then asks `GET /tasks/{id}` every 300 ms until the task is `completed` or `failed`.

## How the HTTP API works with the worker pool

`POST /tasks`:

1. decode JSON (the body is limited to 1 MB)
2. `store.Create(text)` checks the text and saves the task as `pending`
3. `pool.Submit(id)` marks it `queued` and puts the id into the queue
4. answer `202` with the task

The handler never analyzes the text itself. The text is analyzed later by a worker:

```
POST /tasks -> Store.Create -> Pool.Submit -> [ queue ] -> worker 1 \
                                                        -> worker 2  -> Store (results)
                                                        -> worker 3 /
GET /tasks/{id} -> Store.Get
```

If `Submit` fails (queue is full or the pool is stopped), the handler deletes the task from the store and answers `503`.
Otherwise the task would stay `pending` forever, because the API has no way to submit it again.

`GET /tasks/{id}` only reads from the store with `RLock`, so it is fast and safe to call many times at once.

`net/http` runs every request in its own goroutine. The store has a mutex and the pool has a mutex, so concurrent requests are safe.

## Statuses

```
pending -> queued -> processing -> completed
                                -> failed

queued -> pending   (only when the queue was full)
```

`completed` and `failed` are final. Submitting a task that is not `pending` returns an error.

## Worker pool

- 3 workers and queue size 10 by default (flags `-workers` and `-queue`)
- the queue is a buffered channel `chan int` with task ids
- workers are started once, each one runs `for id := range queue`, so it keeps taking new tasks
- if the queue is full, `Submit` returns `ErrQueueFull` right away (it doesn't block)

## Synchronization

- The store keeps tasks in a map protected by `sync.RWMutex`. `Get` and `List` use `RLock`, changes use `Lock`.
- Tasks are stored as values, not pointers, so `Get` returns a copy. Nobody can change a task without the lock.
- Each status change checks the old status and sets the new one under the same lock, so the same task can't be queued or processed twice.
- The lock is not held while the text is being analyzed.
- The pool has its own `sync.Mutex` for the `stopped` flag. `Submit` (send to channel) and `Shutdown` (close channel) both take it, so they never run at the same time and there is no send on a closed channel.

## Cancellation and timeouts

The pool has its own context, made with `context.WithCancel` in `NewPool`. It is not connected to any HTTP request.

For every task the worker makes a new context with a time limit:

```go
ctx, cancel := context.WithTimeout(p.ctx, p.taskTimeout)
```

and passes it to `Process(ctx, text)`. The analyzer checks `ctx.Err()` for every word, so it stops when:

- the task takes longer than `-task-timeout` (error `context deadline exceeded`)
- the pool context is canceled during shutdown (error `context canceled`)

In both cases the task becomes `failed` with this error, never `completed`.
Even if a processor returns a result after the time is over, the worker checks `ctx.Err()` once more and marks the task `failed`.

Why the request context is not used for the task: `net/http` cancels `r.Context()` as soon as the handler returns.
The handler returns right after `Submit`, so the task would be canceled almost every time.
That's why the task only depends on the pool context.

No extra goroutine is started for a task, the analysis runs inside the worker goroutine. So a canceled task can't leave a goroutine behind.

## Graceful shutdown

`main` waits for `Ctrl+C` or SIGTERM with `signal.NotifyContext`. Then:

1. creates one context with `-shutdown-timeout` (10 s by default) for the whole shutdown
2. `server.Shutdown(ctx)` stops accepting new connections and waits for running requests to finish
3. `pool.Shutdown(ctx)`:
   - sets `stopped = true` and closes the queue, so `Submit` returns `ErrPoolStopped` (the API answers `503`)
   - workers finish everything that is already in the queue and exit
   - waits for all workers with `sync.WaitGroup`
4. prints `stopped` and exits

If the time is over before the workers are done, `pool.Shutdown`:

1. cancels the pool context, so the running task stops and becomes `failed` with `context canceled`
2. the tasks left in the queue also get the canceled context, so they fail right away
3. waits for the workers to exit and returns `context deadline exceeded`, which is printed to the log

After `stop()` is called a second `Ctrl+C` kills the program immediately.

`pool.Stop()` from checkpoint 2 still works, it is `Shutdown` without a time limit. Calling `Shutdown` or `Stop` twice is fine.

## Tests

```
go test ./...
go test -race ./...
```

Before submitting:

```
gofmt -l .
go vet ./...
go test ./...
go test -race ./...
```

What is tested:

- `analyzer` - results, validation, canceled context, deadline
- `task` - store, statuses, invalid transitions, delete, concurrent access
- `worker` - pool, queue full, duplicate submits, task timeout, task that ignores the timeout, shutdown waits for tasks, shutdown deadline cancels tasks, submit while shutting down and after shutdown
- `api` - create task, broken JSON and invalid input, get task while processing and after, failed task, not found, wrong method, queue full, 50 concurrent requests, request context does not cancel the task, timeout through HTTP, create after shutdown

For concurrency tests I use fake processors that wait on a channel or on `ctx.Done()`.
This way I can check things like "task is processing right now" without `time.Sleep`.

## Deploy

The app runs on a VPS: http://golang-sis-project.izettaioni.fvds.ru

Every push to `main` starts GitHub Actions (`.github/workflows/deploy.yml`):

1. `gofmt`, `go vet`, `go test`, `go test -race`
2. build the Docker image (`Dockerfile`)
3. copy the image and `deploy/docker-compose.yml` to the server over SSH
4. `docker compose up -d` restarts the container

`docker compose` stops the old container with SIGTERM and waits up to 15 seconds,
so the graceful shutdown from above has time to finish (`-shutdown-timeout` is 10 seconds).

On the server a shared Caddy sends requests for this subdomain to the container.

Run the image locally:

```
docker build -t golang-sis-project .
docker run --rm -p 8080:8080 golang-sis-project
```
