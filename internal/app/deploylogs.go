package app

import (
	"context"
	"strings"
	"time"
)

// What a managed worker printed before it failed, read back so `agents deploy` can show why (Python
// deploy_logs.py). The deployment status only carries the platform's verdict; the reason a worker did not start
// only exists in its stdout and stderr.

// One read covers several crash cycles of a worker that dies at startup; only the last one is shown.
const (
	logEntriesRead      = MaxLogPage
	readDeadlineSeconds = 15.0
	maxLinesShown       = 30
	maxLineLength       = 500
)

// workerStreams are the streams the worker's own output arrives on.
var workerStreams = map[string]bool{"stdout": true, "stderr": true}

// restartMarkers are what the platform logs on the "koyeb" stream each time it (re)starts an instance.
var restartMarkers = []string{"Instance is starting", "Instance created"}

// FetchWorkerOutput returns the latest start attempt's output, oldest line first, or nil if the logs could not
// be read. It never fails: it runs after a deploy has already failed, and must not replace that error.
func FetchWorkerOutput(ctx context.Context, deploymentName, apiKey, deploymentsURL string) []string {
	ctx, cancel := context.WithTimeout(ctx, readDeadlineDuration())
	defer cancel()
	client, err := NewLogsClient(deploymentsURL, apiKey, nil, readDeadlineSeconds)
	if err != nil {
		return nil
	}
	defer client.Close()
	page, err := client.ReadLogPage(ctx, deploymentName, "desc", logEntriesRead, nil, "", 0)
	if err != nil {
		return nil
	}
	return LatestAttemptOutput(page.Results)
}

func readDeadlineDuration() time.Duration {
	return time.Duration(readDeadlineSeconds * float64(time.Second))
}

// LatestAttemptOutput is the worker's output of its latest start attempt, oldest line first.
func LatestAttemptOutput(newestFirst []LogEntry) []string {
	var lines []string
	for _, entry := range newestFirst {
		if !isWorkerOutput(entry) {
			// A restart after the crash is logged before we read; only a restart preceding output ends it.
			if len(lines) > 0 && hasPrefix(entry.Body, restartMarkers) {
				break
			}
			continue
		}
		line := strings.TrimRight(TerminalSafe(entry.Body), "\n\r ")
		if strings.TrimSpace(line) != "" {
			if len(line) > maxLineLength {
				line = line[:maxLineLength-1] + "…"
			}
			lines = append(lines, line)
		}
	}
	for i, j := 0, len(lines)-1; i < j; i, j = i+1, j-1 {
		lines[i], lines[j] = lines[j], lines[i]
	}
	if len(lines) > maxLinesShown {
		lines = lines[len(lines)-maxLinesShown:]
	}
	return lines
}

// isWorkerOutput says whether an entry is the worker's own output. Some installs label no stream: there, every
// line but the platform's restart notices is the worker's.
func isWorkerOutput(entry LogEntry) bool {
	stream := entry.Stream()
	if stream == "" {
		return !hasPrefix(entry.Body, restartMarkers)
	}
	return workerStreams[stream]
}

func hasPrefix(s string, prefixes []string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}
