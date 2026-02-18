package k8s

import (
	"fmt"
	"os"
	"path/filepath"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// K8sConfig holds configuration for the K8s client.
type K8sConfig struct {
	Namespace          string `yaml:"namespace"`
	AgentImage         string `yaml:"agent_image"`
	ServiceAddr        string `yaml:"service_addr"` // gRPC address for agents to connect back
	TTLAfterFinished   int32  `yaml:"ttl_after_finished"`
	ResourceRequestCPU string `yaml:"resource_request_cpu"`
	ResourceRequestMem string `yaml:"resource_request_mem"`
}

// Client wraps the Kubernetes client.
type Client struct {
	clientset kubernetes.Interface
	config    K8sConfig
}

// NewClient creates a new K8s client. Tries in-cluster config first, then kubeconfig.
func NewClient(cfg K8sConfig) (*Client, error) {
	if cfg.Namespace == "" {
		cfg.Namespace = "github-at-home"
	}
	if cfg.AgentImage == "" {
		cfg.AgentImage = "github-at-home-agent:latest"
	}
	if cfg.TTLAfterFinished == 0 {
		cfg.TTLAfterFinished = 300 // 5 minutes
	}

	config, err := rest.InClusterConfig()
	if err != nil {
		// Fall back to kubeconfig
		kubeconfigPath := os.Getenv("KUBECONFIG")
		if kubeconfigPath == "" {
			home, _ := os.UserHomeDir()
			kubeconfigPath = filepath.Join(home, ".kube", "config")
		}
		config, err = clientcmd.BuildConfigFromFlags("", kubeconfigPath)
		if err != nil {
			return nil, fmt.Errorf("create k8s config: %w", err)
		}
	}

	clientset, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("create k8s clientset: %w", err)
	}

	return &Client{
		clientset: clientset,
		config:    cfg,
	}, nil
}

// Clientset returns the underlying Kubernetes clientset.
func (c *Client) Clientset() kubernetes.Interface {
	return c.clientset
}

// Config returns the K8s configuration.
func (c *Client) Config() K8sConfig {
	return c.config
}
