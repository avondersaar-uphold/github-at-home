package agent

import (
	"context"
	"sync/atomic"
	"time"

	pb "github.com/nektos/github-at-home/api/gen"
	"github.com/sirupsen/logrus"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// LogReporter streams log entries to the service via gRPC.
type LogReporter struct {
	client pb.RunnerServiceClient
	jobID  string
	lineNo atomic.Int64
}

func NewLogReporter(client pb.RunnerServiceClient, jobID string) *LogReporter {
	return &LogReporter{
		client: client,
		jobID:  jobID,
	}
}

// LogHook implements logrus.Hook to capture log output and stream it.
type LogHook struct {
	reporter *LogReporter
	stream   pb.RunnerService_StreamLogsClient
}

func NewLogHook(ctx context.Context, reporter *LogReporter) (*LogHook, error) {
	stream, err := reporter.client.StreamLogs(ctx)
	if err != nil {
		return nil, err
	}
	return &LogHook{
		reporter: reporter,
		stream:   stream,
	}, nil
}

func (h *LogHook) Levels() []logrus.Level {
	return logrus.AllLevels
}

func (h *LogHook) Fire(entry *logrus.Entry) error {
	lineNo := h.reporter.lineNo.Add(1)

	level := pb.LogLevel_LOG_LEVEL_INFO
	switch entry.Level {
	case logrus.DebugLevel, logrus.TraceLevel:
		level = pb.LogLevel_LOG_LEVEL_DEBUG
	case logrus.WarnLevel:
		level = pb.LogLevel_LOG_LEVEL_WARN
	case logrus.ErrorLevel, logrus.FatalLevel, logrus.PanicLevel:
		level = pb.LogLevel_LOG_LEVEL_ERROR
	}

	// Extract step ID from logrus fields if present
	stepID := ""
	if v, ok := entry.Data["step"]; ok {
		stepID, _ = v.(string)
	}

	return h.stream.Send(&pb.LogEntry{
		JobId:      h.reporter.jobID,
		StepId:     stepID,
		LineNumber: lineNo,
		Timestamp:  timestamppb.New(time.Now()),
		Message:    entry.Message,
		Level:      level,
	})
}

// Close closes the log stream and returns the response.
func (h *LogHook) Close() error {
	_, err := h.stream.CloseAndRecv()
	return err
}
