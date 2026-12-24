package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// maxFieldLength is how long a field of a log line may be: one structured record must stay one readable line.
const maxFieldLength = 120

func newLogsCommand() *cobra.Command {
	var follow bool
	var lines int
	var timestamps, asJSON bool
	var level string
	cmd := &cobra.Command{
		Use:   "logs NAME",
		Short: "Print a deployed agent's logs.",
		Long: "Print a deployed agent's logs.\n\n" +
			"A served agent's logs are in the terminal that runs `agents serve`.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			var minimum *app.Level
			if level != "" {
				parsed, ok := app.ParseLevel(level)
				if !ok {
					return fail(fmt.Sprintf("Unknown level %s: use debug, info, warning or error.", pyfmt.Repr(level)))
				}
				minimum = &parsed
			}
			source, err := app.ResolveLogSource(cmd.Context(), nil, name)
			if err != nil {
				return fail(err.Error())
			}
			printer := &logPrinter{timestamps: timestamps, asJSON: asJSON, out: cmd.OutOrStdout()}
			// False: a continuation the read starts on, cut from its first line, has no kept line to follow.
			previousShown := false
			show := func(line app.LogLine) {
				if minimum == nil {
					printer.print(line)
					return
				}
				// An indented line, such as a traceback frame, follows the line it belongs to; any other line
				// without a level is noise once the user asked for a level.
				shown := previousShown
				if !line.IsContinuation() {
					shown = line.Level != nil && *line.Level >= *minimum
				}
				previousShown = shown
				if shown {
					printer.print(line)
				}
			}
			if !follow {
				read, err := app.ReadLogs(cmd.Context(), source, lines, nil)
				if err != nil {
					return fail(err.Error())
				}
				if len(read) == 0 {
					cmd.PrintErrf("%s has not logged anything yet.\n", name)
				}
				for _, line := range read {
					show(line)
				}
				return nil
			}
			err = app.FollowLogs(cmd.Context(), source, lines, nil, func(line app.LogLine) bool {
				show(line)
				return true
			})
			if err != nil {
				var retention *app.LogRetentionError
				if ok := asRetention(err, &retention); ok {
					// The equivalent request is refused the same way, so it is not offered.
					return fail(err.Error())
				}
				return fail(err.Error(), "Read them with:", "  "+app.LogsCommandOf(source))
			}
			return nil
		},
	}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "Keep printing new lines as they are written.")
	cmd.Flags().IntVarP(&lines, "lines", "n", 100, "How many of the latest lines to print first.")
	cmd.Flags().BoolVarP(&timestamps, "timestamps", "t", false, "Prefix each line with its time.")
	cmd.Flags().StringVarP(&level, "level", "l", "", "Only lines at this level or above: debug, info, warning, error.")
	cmd.Flags().BoolVar(&asJSON, "json", false, "One JSON object per line, with time, stream, level, logger, message and fields.")
	return cmd
}

func asRetention(err error, target **app.LogRetentionError) bool {
	retention, ok := err.(*app.LogRetentionError)
	if ok {
		*target = retention
		return true
	}
	return false
}

// logPrinter prints each parsed log line in the console format `agents serve` prints, or as JSON.
type logPrinter struct {
	timestamps bool
	asJSON     bool
	out        io.Writer
}

func (p *logPrinter) print(line app.LogLine) {
	if p.asJSON {
		encoded, _ := json.Marshal(line.ToRecord())
		fmt.Fprintln(p.out, string(encoded))
		return
	}
	event := map[string]any{"event": line.Message}
	for key, value := range line.Fields {
		event[key] = shortField(value)
	}
	if p.timestamps && line.CreatedAt != nil {
		event["timestamp"] = line.CreatedAt.Format("2006-01-02T15:04:05")
	}
	if line.IsPlatform() {
		event["logger"] = "platform"
	} else if line.Logger != nil {
		event["logger"] = *line.Logger
	}
	level := ""
	if line.Level != nil {
		level = line.Level.String()
		event["level"] = level
	}
	var parts []string
	parts = append(parts, line.Message)
	if level != "" {
		parts = append(parts, "["+level+"]")
	}
	if logger, ok := event["logger"].(string); ok {
		parts = append(parts, logger+":")
	}
	if timestamp, ok := event["timestamp"].(string); ok {
		parts = append([]string{timestamp}, parts...)
	}
	for key, value := range line.Fields {
		parts = append(parts, fmt.Sprintf("%s=%v", key, shortField(value)))
	}
	text := strings.Join(parts, " ")
	if line.Detail != nil {
		text += "\n" + *line.Detail
	}
	fmt.Fprintln(p.out, text)
}

// shortField cuts a field longer than one readable line.
func shortField(value any) any {
	text, ok := value.(string)
	if !ok {
		encoded, _ := json.Marshal(value)
		text = string(encoded)
	}
	if len([]rune(text)) <= maxFieldLength {
		return value
	}
	runes := []rune(text)
	return string(runes[:maxFieldLength-1]) + "…"
}
