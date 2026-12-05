package worker

import (
	"context"
	"errors"
	"sync"
	"time"

	"sis/analyzer"
	"sis/task"
)

var (
	ErrQueueFull   = errors.New("queue is full")
	ErrPoolStopped = errors.New("pool is stopped")
	ErrBadConfig   = errors.New("workers, queue size and task timeout must be greater than zero")
)

type Processor interface {
	Process(ctx context.Context, text string) (analyzer.Result, error)
}

type Pool struct {
	store       *task.Store
	processor   Processor
	queue       chan int
	taskTimeout time.Duration
	wg          sync.WaitGroup

	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	stopped bool
}

func NewPool(store *task.Store, processor Processor, workers, queueSize int, taskTimeout time.Duration) (*Pool, error) {
	if workers <= 0 || queueSize <= 0 || taskTimeout <= 0 {
		return nil, ErrBadConfig
	}

	ctx, cancel := context.WithCancel(context.Background())
	p := &Pool{
		store:       store,
		processor:   processor,
		queue:       make(chan int, queueSize),
		taskTimeout: taskTimeout,
		ctx:         ctx,
		cancel:      cancel,
	}

	for i := 1; i <= workers; i++ {
		p.wg.Add(1)
		go p.worker(i)
	}
	return p, nil
}

func (p *Pool) Submit(id int) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.stopped {
		return ErrPoolStopped
	}

	if err := p.store.MarkQueued(id); err != nil {
		return err
	}

	select {
	case p.queue <- id:
		return nil
	default:
		p.store.MarkPending(id)
		return ErrQueueFull
	}
}

func (p *Pool) Shutdown(ctx context.Context) error {
	p.mu.Lock()
	if !p.stopped {
		p.stopped = true
		close(p.queue)
	}
	p.mu.Unlock()

	done := make(chan struct{})
	go func() {
		p.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		p.cancel()
		return nil
	case <-ctx.Done():
		p.cancel()
		<-done
		return ctx.Err()
	}
}

func (p *Pool) Stop() {
	p.Shutdown(context.Background())
}

func (p *Pool) worker(id int) {
	defer p.wg.Done()

	for taskID := range p.queue {
		p.process(id, taskID)
	}
}

func (p *Pool) process(workerID, taskID int) {
	text, err := p.store.MarkProcessing(taskID, workerID)
	if err != nil {
		return
	}

	ctx, cancel := context.WithTimeout(p.ctx, p.taskTimeout)
	defer cancel()

	result, err := p.processor.Process(ctx, text)
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		p.store.MarkFailed(taskID, err)
		return
	}
	p.store.MarkCompleted(taskID, result)
}
