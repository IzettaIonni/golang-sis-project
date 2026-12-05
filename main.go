package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"sis/analyzer"
	"sis/api"
	"sis/task"
	"sis/worker"
)

func main() {
	addr := flag.String("addr", ":8080", "address to listen on")
	workers := flag.Int("workers", 3, "number of workers")
	queueSize := flag.Int("queue", 10, "size of the task queue")
	taskTimeout := flag.Duration("task-timeout", 5*time.Second, "time limit for one task")
	shutdownTimeout := flag.Duration("shutdown-timeout", 10*time.Second, "time limit for shutdown")
	webDir := flag.String("web", "web", "folder with the web page")
	flag.Parse()

	store := task.NewStore()
	pool, err := worker.NewPool(store, analyzer.TextAnalyzer{}, *workers, *queueSize, *taskTimeout)
	if err != nil {
		log.Fatal(err)
	}

	mux := api.NewHandler(store, pool)
	mux.Handle("GET /", http.FileServer(http.Dir(*webDir)))

	server := &http.Server{
		Addr:              *addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		log.Printf("listening on %s, %d workers, queue size %d", *addr, *workers, *queueSize)
		err := server.ListenAndServe()
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()

	<-ctx.Done()
	stop()
	log.Println("shutting down")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), *shutdownTimeout)
	defer cancel()

	if err := server.Shutdown(shutdownCtx); err != nil {
		log.Printf("http server shutdown: %v", err)
	}
	if err := pool.Shutdown(shutdownCtx); err != nil {
		log.Printf("worker pool shutdown: %v, unfinished tasks were canceled", err)
	}
	log.Println("stopped")
}
