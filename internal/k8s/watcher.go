package k8s

import (
	"context"
	"time"

	log "github.com/sirupsen/logrus"
	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
)

// JobCompleteFunc is called when a K8s Job completes.
type JobCompleteFunc func(jobID string, succeeded bool)

// WatchJobs watches for K8s Job completions and calls the callback.
func (c *Client) WatchJobs(ctx context.Context, onComplete JobCompleteFunc) {
	for {
		if err := c.watchJobsOnce(ctx, onComplete); err != nil {
			if ctx.Err() != nil {
				return
			}
			log.WithError(err).Warn("k8s job watch error, retrying in 5s")
			time.Sleep(5 * time.Second)
		}
	}
}

func (c *Client) watchJobsOnce(ctx context.Context, onComplete JobCompleteFunc) error {
	watcher, err := c.clientset.BatchV1().Jobs(c.config.Namespace).Watch(ctx, metav1.ListOptions{
		LabelSelector: "app=github-at-home",
	})
	if err != nil {
		return err
	}
	defer watcher.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case event, ok := <-watcher.ResultChan():
			if !ok {
				return nil // watcher closed, will retry
			}
			if event.Type != watch.Modified {
				continue
			}
			job, ok := event.Object.(*batchv1.Job)
			if !ok {
				continue
			}
			c.handleJobEvent(job, onComplete)
		}
	}
}

func (c *Client) handleJobEvent(job *batchv1.Job, onComplete JobCompleteFunc) {
	jobID := job.Labels["gah-job-id"]
	if jobID == "" {
		return
	}

	// Check completion conditions
	for _, cond := range job.Status.Conditions {
		switch cond.Type {
		case batchv1.JobComplete:
			if cond.Status == "True" {
				log.WithFields(log.Fields{
					"k8s_job": job.Name,
					"gah_job": jobID,
				}).Info("K8s Job completed successfully")
				onComplete(jobID, true)
				return
			}
		case batchv1.JobFailed:
			if cond.Status == "True" {
				log.WithFields(log.Fields{
					"k8s_job": job.Name,
					"gah_job": jobID,
					"reason":  cond.Reason,
				}).Warn("K8s Job failed")
				onComplete(jobID, false)
				return
			}
		}
	}
}
