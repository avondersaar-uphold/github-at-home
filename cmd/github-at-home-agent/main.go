package main

import (
	"context"
	"flag"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/google/uuid"
	"github.com/nektos/github-at-home/internal/agent"
	"github.com/nektos/github-at-home/internal/config"
	log "github.com/sirupsen/logrus"
)

func main() {
	configPath := flag.String("config", "github-at-home-agent.yml", "path to config file")
	serverAddr := flag.String("server", "", "gRPC server address (overrides config)")
	runnerID := flag.String("id", "", "runner ID (overrides config)")
	labels := flag.String("labels", "", "comma-separated labels (overrides config)")
	verbose := flag.Bool("verbose", false, "enable debug logging")
	mode := flag.String("mode", "", "agent mode: 'ephemeral' for single-job, default for long-running")
	jobID := flag.String("job-id", "", "job ID for ephemeral mode")
	flag.Parse()

	if *verbose {
		log.SetLevel(log.DebugLevel)
	}

	// Check env vars for ephemeral mode (K8s Job pods)
	if envMode := os.Getenv("GAH_MODE"); envMode != "" && *mode == "" {
		*mode = envMode
	}
	if envJobID := os.Getenv("GAH_JOB_ID"); envJobID != "" && *jobID == "" {
		*jobID = envJobID
	}
	if envServer := os.Getenv("GAH_SERVER_ADDR"); envServer != "" && *serverAddr == "" {
		*serverAddr = envServer
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		log.WithError(err).Warn("failed to load config, using defaults/flags")
		cfg = &config.Config{}
	}

	// Apply flag overrides
	agentCfg := cfg.Agent
	if *serverAddr != "" {
		agentCfg.ServerAddr = *serverAddr
	}
	if *runnerID != "" {
		agentCfg.RunnerID = *runnerID
	}
	if *labels != "" {
		agentCfg.Labels = strings.Split(*labels, ",")
	}

	// Defaults
	if agentCfg.ServerAddr == "" {
		agentCfg.ServerAddr = "localhost:50051"
	}
	if agentCfg.RunnerID == "" {
		agentCfg.RunnerID = "agent-" + uuid.New().String()[:8]
	}
	if len(agentCfg.Labels) == 0 {
		agentCfg.Labels = []string{"self-hosted", "ubuntu-latest"}
	}
	if agentCfg.MaxConcurrent <= 0 {
		agentCfg.MaxConcurrent = 1
	}
	if agentCfg.WorkDir == "" {
		agentCfg.WorkDir = "/tmp/github-at-home-agent"
	}

	// Ensure work directory exists
	if err := os.MkdirAll(agentCfg.WorkDir, 0o755); err != nil {
		log.WithError(err).Fatal("failed to create work directory")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go func() {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		sig := <-sigCh
		log.WithField("signal", sig).Info("shutting down agent")
		cancel()
	}()

	// Ephemeral mode: run a single job and exit
	if *mode == "ephemeral" {
		if *jobID == "" {
			log.Fatal("--job-id or GAH_JOB_ID required for ephemeral mode")
		}

		log.WithFields(log.Fields{
			"server": agentCfg.ServerAddr,
			"job_id": *jobID,
			"mode":   "ephemeral",
		}).Info("starting ephemeral agent")

		if err := agent.RunEphemeral(ctx, agentCfg.ServerAddr, *jobID, agentCfg.WorkDir); err != nil {
			log.WithError(err).Fatal("ephemeral agent error")
		}
		return
	}

	// Long-running mode: register and heartbeat loop
	a := agent.New(
		agentCfg.ServerAddr,
		agentCfg.RunnerID,
		agentCfg.Labels,
		agentCfg.MaxConcurrent,
		agentCfg.WorkDir,
		agentCfg.Platforms,
	)

	log.WithFields(log.Fields{
		"server":    agentCfg.ServerAddr,
		"runner_id": agentCfg.RunnerID,
		"labels":    agentCfg.Labels,
		"mode":      "longrunning",
	}).Info("starting github-at-home agent")

	if err := a.Run(ctx); err != nil {
		log.WithError(err).Fatal("agent error")
	}
}
