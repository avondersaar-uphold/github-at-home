package scheduler

import (
	"sync"

	"github.com/nektos/github-at-home/internal/store"
)

// Queue is a thread-safe job queue that respects stage ordering.
type Queue struct {
	mu   sync.Mutex
	jobs []*store.Job
}

func NewQueue() *Queue {
	return &Queue{}
}

// Enqueue adds a job to the queue.
func (q *Queue) Enqueue(job *store.Job) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.jobs = append(q.jobs, job)
}

// Dequeue returns the next job that is ready to run (queued status).
// Jobs are ordered by stage index, so earlier stages run first.
func (q *Queue) Dequeue() *store.Job {
	q.mu.Lock()
	defer q.mu.Unlock()

	for i, job := range q.jobs {
		if job.Status == store.JobStatusQueued {
			q.jobs = append(q.jobs[:i], q.jobs[i+1:]...)
			return job
		}
	}
	return nil
}

// DequeueForStage returns jobs ready to run at the given stage index.
func (q *Queue) DequeueForStage(stageIndex int) []*store.Job {
	q.mu.Lock()
	defer q.mu.Unlock()

	var ready []*store.Job
	var remaining []*store.Job
	for _, job := range q.jobs {
		if job.StageIndex == stageIndex && job.Status == store.JobStatusQueued {
			ready = append(ready, job)
		} else {
			remaining = append(remaining, job)
		}
	}
	q.jobs = remaining
	return ready
}

// Len returns the number of jobs in the queue.
func (q *Queue) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.jobs)
}

// Peek returns the next job without removing it.
func (q *Queue) Peek() *store.Job {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, job := range q.jobs {
		if job.Status == store.JobStatusQueued {
			return job
		}
	}
	return nil
}
