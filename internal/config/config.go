package config

import (
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Server  ServerConfig  `yaml:"server"`
	Agent   AgentConfig   `yaml:"agent"`
	K8s     K8sConfig     `yaml:"k8s"`
	Storage StorageConfig `yaml:"storage"`
}

type ServerConfig struct {
	GRPCAddr   string `yaml:"grpc_addr"`    // gRPC listen address, e.g., ":50051"
	GitHTTPAddr string `yaml:"git_http_addr"` // Git HTTP server, e.g., ":3000"
	GitSSHAddr  string `yaml:"git_ssh_addr"`  // Git SSH server, e.g., ":2222"
	WebUIAddr   string `yaml:"web_ui_addr"`   // Web UI, e.g., ":8080"
	ReposDir    string `yaml:"repos_dir"`     // Directory for bare repos
}

type AgentConfig struct {
	ServerAddr    string            `yaml:"server_addr"`    // gRPC server address
	RunnerID      string            `yaml:"runner_id"`      // unique ID for this agent
	Labels        []string          `yaml:"labels"`         // runner labels
	MaxConcurrent int               `yaml:"max_concurrent"` // max concurrent jobs
	Platforms     map[string]string `yaml:"platforms"`      // platform -> docker image mapping
	WorkDir       string            `yaml:"work_dir"`       // agent working directory
}

type K8sConfig struct {
	Namespace          string `yaml:"namespace"`
	AgentImage         string `yaml:"agent_image"`
	ServiceAddr        string `yaml:"service_addr"` // gRPC addr for agents
	TTLAfterFinished   int32  `yaml:"ttl_after_finished"`
	ResourceRequestCPU string `yaml:"resource_request_cpu"`
	ResourceRequestMem string `yaml:"resource_request_mem"`
}

type StorageConfig struct {
	DBPath string `yaml:"db_path"` // bbolt database path
}

func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}

	cfg := &Config{
		Server: ServerConfig{
			GRPCAddr:    ":50051",
			GitHTTPAddr: ":3000",
			GitSSHAddr:  ":2222",
			WebUIAddr:   ":8080",
			ReposDir:    "/data/repos",
		},
		Agent: AgentConfig{
			MaxConcurrent: 1,
			WorkDir:       "/tmp/github-at-home-agent",
		},
		K8s: K8sConfig{
			Namespace:        "github-at-home",
			AgentImage:       "github-at-home-agent:latest",
			TTLAfterFinished: 300,
		},
		Storage: StorageConfig{
			DBPath: "github-at-home.db",
		},
	}

	if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}

	return cfg, nil
}
