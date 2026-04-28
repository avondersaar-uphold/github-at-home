package k8s

import (
	"context"
	"fmt"
	"strings"

	"github.com/nektos/github-at-home/internal/store"
	log "github.com/sirupsen/logrus"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Dispatcher creates K8s Jobs for workflow jobs.
type Dispatcher struct {
	client *Client
	store  store.Backend
}

// NewDispatcher creates a new K8s job dispatcher.
func NewDispatcher(client *Client, st store.Backend) *Dispatcher {
	return &Dispatcher{
		client: client,
		store:  st,
	}
}

// Dispatch creates a K8s Job for the given workflow job.
// Returns the K8s Job name.
func (d *Dispatcher) Dispatch(job *store.Job) (string, error) {
	cfg := d.client.config

	k8sName := sanitizeK8sName(fmt.Sprintf("gah-%s-%s", job.WorkflowFile, job.JobName))
	if len(k8sName) > 63 {
		k8sName = k8sName[:55] + "-" + job.ID[:7]
	}

	backoffLimit := int32(0)
	ttl := cfg.TTLAfterFinished

	// Resource requests
	cpuReq := resource.MustParse("100m")
	memReq := resource.MustParse("128Mi")
	if cfg.ResourceRequestCPU != "" {
		cpuReq = resource.MustParse(cfg.ResourceRequestCPU)
	}
	if cfg.ResourceRequestMem != "" {
		memReq = resource.MustParse(cfg.ResourceRequestMem)
	}

	k8sJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      k8sName,
			Namespace: cfg.Namespace,
			Labels: map[string]string{
				"app":          "github-at-home",
				"gah-job-id":   job.ID,
				"gah-workflow": sanitizeLabel(job.WorkflowFile),
				"gah-run-id":   sanitizeLabel(job.RunID),
			},
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:            &backoffLimit,
			TTLSecondsAfterFinished: &ttl,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						"app":        "github-at-home",
						"gah-job-id": job.ID,
					},
				},
				Spec: corev1.PodSpec{
					RestartPolicy: corev1.RestartPolicyNever,
					Containers: []corev1.Container{
						{
							Name:  "agent",
							Image: cfg.AgentImage,
							Env: []corev1.EnvVar{
								{Name: "GAH_JOB_ID", Value: job.ID},
								{Name: "GAH_SERVER_ADDR", Value: cfg.ServiceAddr},
								{Name: "GAH_MODE", Value: "ephemeral"},
								{Name: "DOCKER_HOST", Value: "tcp://localhost:2375"},
							},
							Resources: corev1.ResourceRequirements{
								Requests: corev1.ResourceList{
									corev1.ResourceCPU:    cpuReq,
									corev1.ResourceMemory: memReq,
								},
							},
						},
						{
							Name:  "dind",
							Image: "docker:dind",
							SecurityContext: &corev1.SecurityContext{
								Privileged: boolPtr(true),
							},
							Env: []corev1.EnvVar{
								{Name: "DOCKER_TLS_CERTDIR", Value: ""},
							},
						},
					},
				},
			},
		},
	}

	created, err := d.client.clientset.BatchV1().Jobs(cfg.Namespace).Create(
		context.Background(), k8sJob, metav1.CreateOptions{},
	)
	if err != nil {
		return "", fmt.Errorf("create k8s job: %w", err)
	}

	log.WithFields(log.Fields{
		"k8s_job":   created.Name,
		"namespace": cfg.Namespace,
		"gah_job":   job.ID,
	}).Info("created K8s Job")

	// Save K8s job record
	if d.store != nil {
		_ = d.store.SaveK8sJob(&store.K8sJobRecord{
			JobID:     job.ID,
			K8sName:   created.Name,
			Namespace: cfg.Namespace,
			Phase:     "Pending",
		})
	}

	return created.Name, nil
}

// sanitizeK8sName makes a string safe for K8s resource names.
func sanitizeK8sName(s string) string {
	s = strings.ToLower(s)
	s = strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			return r
		}
		return '-'
	}, s)
	// Remove leading/trailing dashes
	s = strings.Trim(s, "-")
	return s
}

// sanitizeLabel makes a string safe for K8s label values (max 63 chars).
func sanitizeLabel(s string) string {
	s = sanitizeK8sName(s)
	if len(s) > 63 {
		s = s[:63]
	}
	return s
}

func boolPtr(b bool) *bool {
	return &b
}
