package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app"
)

func newChatCommand() *cobra.Command {
	var path, message string
	cmd := &cobra.Command{
		Use:   "chat [NAME]",
		Short: "Talk to an agent: the project's agent in this process, or a served agent or a deployed agent by name.",
		Long: "Talk to an agent: the project's agent in this process, or a served agent or a deployed agent by name.\n\n" +
			"Ctrl+C interrupts the agent's turn. At the prompt, Ctrl+C, Ctrl+D, `/exit` or `/quit` ends the chat.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var name string
			if len(args) > 0 {
				name = args[0]
			}
			if name != "" && path != "" {
				return fail("'--path' only applies without NAME.")
			}
			if cmd.Flags().Changed("message") && strings.TrimSpace(message) == "" {
				return fail("the message is empty.")
			}
			return runChat(cmd, name, path, message)
		},
	}
	cmd.Flags().StringVar(&path, "path", "", "Project root, without NAME (default: current directory).")
	cmd.Flags().StringVarP(&message, "message", "m", "", "Send this one message, print the reply and exit.")
	return cmd
}

// runChat opens the session, then runs one message or a terminal chat.
func runChat(cmd *cobra.Command, name, path, message string) error {
	if path == "" {
		path = "."
	}
	target := name
	if target == "" {
		target = "the agent"
	}
	session, _, err := app.OpenSession(cmd.Context(), name, path, nil, newLoader())
	if err != nil {
		return fail(firstNonEmpty(err.Error(), "Cannot start a session with "+target+"."))
	}
	// The turn is cancelled, then the project's app server, which only this chat runs, is stopped.
	defer session.Close()
	defer session.Cancel(cmd.Context())
	output := newTerminalChat(cmd.OutOrStdout(), name == "")
	// turn runs one turn: true when it completed, false when it failed or was interrupted.
	turn := func(text string) bool {
		completed, err := app.RunTurn(cmd.Context(), session, text, output)
		if err != nil {
			var unreachable *app.AgentUnreachableError
			if name != "" && errors.As(err, &unreachable) {
				cmd.PrintErrf("The turn failed: %s\n", app.TerminalSafe(err.Error()))
				return false
			}
			cmd.PrintErrf("The turn failed: %s\n", app.TerminalSafe(err.Error()))
			return false
		}
		return completed
	}
	app.ReportStartupNotices(cmd.Context(), session, output)
	if cmd.Flags().Changed("message") {
		if !turn(message) {
			// The failure is already printed; a script needs the exit code to tell it from a reply.
			return exit(1, nil)
		}
		return nil
	}
	where := name
	if where == "" {
		where = target + " in this process"
	}
	cmd.Printf("Talking to %s (session %s). Ctrl+D or /exit to quit.\n", where, session.ID())
	reader := bufio.NewReader(os.Stdin)
	for {
		text, err := readMessage(reader, cmd.OutOrStdout())
		if err != nil {
			cmd.Println()
			return nil
		}
		trimmed := strings.TrimSpace(text)
		if trimmed == "/exit" || trimmed == "/quit" {
			return nil
		}
		if trimmed == "" {
			continue
		}
		if !turn(text) {
			continue
		}
	}
}

// readMessage reads one message at the chat prompt: the line Enter sends.
func readMessage(reader *bufio.Reader, out io.Writer) (string, error) {
	fmt.Fprint(out, "> ")
	line, err := reader.ReadString('\n')
	if err != nil {
		return "", err
	}
	return strings.TrimRight(line, "\n"), nil
}

// terminalChat renders a turn in the terminal: the reply as it streams, tool calls dimmed, approvals as a prompt.
type terminalChat struct {
	out            io.Writer
	toolsWriteHere bool
	reader         *bufio.Reader
}

func newTerminalChat(out io.Writer, toolsWriteHere bool) *terminalChat {
	return &terminalChat{out: out, toolsWriteHere: toolsWriteHere, reader: bufio.NewReader(os.Stdin)}
}

func (t *terminalChat) Reply(text string) { fmt.Fprint(t.out, text) }
func (t *terminalChat) ReplyDone()        { fmt.Fprintln(t.out) }
func (t *terminalChat) ToolPartialResult(name, text string) {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	shown := strings.TrimSpace(lines[len(lines)-1])
	if len([]rune(shown)) > 200 {
		shown = string([]rune(shown)[:199]) + "…"
	}
	fmt.Fprintf(t.out, "⋯ %s: %s\n", name, shown)
}

func (t *terminalChat) ToolCall(name string, arguments json.RawMessage) {
	rendered := ""
	if len(arguments) > 0 && string(arguments) != "{}" {
		rendered = string(arguments)
	}
	if len([]rune(rendered)) > 200 {
		rendered = string([]rune(rendered)[:199]) + "…"
	}
	if rendered != "" {
		fmt.Fprintf(t.out, "→ %s %s\n", name, rendered)
		return
	}
	fmt.Fprintf(t.out, "→ %s\n", name)
}

func (t *terminalChat) ToolResult(name, errText string) {
	if errText == "" {
		fmt.Fprintf(t.out, "← %s done\n", name)
		return
	}
	fmt.Fprintf(t.out, "← %s failed: %s\n", name, errText)
}

func (t *terminalChat) AskApproval(callback agents.OpenApproval) app.ApprovalAnswer {
	tool := callback.Request.Tool.Name
	if tool == "" {
		tool = callback.Request.Tool.ID
	}
	if tool != "" {
		fmt.Fprintf(t.out, "? Allow %s?\n", tool)
	} else {
		fmt.Fprintf(t.out, "? %s\n", callback.Request.Title)
	}
	if len(callback.Request.Input) > 0 && string(callback.Request.Input) != "{}" {
		fmt.Fprintf(t.out, "  %s\n", string(callback.Request.Input))
	}
	if !canPrompt() {
		fmt.Fprintln(t.out, "  No terminal to ask in: denied.")
		return app.ApprovalDeny
	}
	// A hook's approval keeps no grant for the session, so the Session refuses a session-wide allow.
	offersSession := callback.Request.Hook == nil
	options := "[y]es once / [n]o"
	if offersSession {
		options = "[y]es once / [a]lways with these arguments / [n]o"
	}
	choice := strings.ToLower(prompt("  "+options, "n"))
	switch {
	case choice == "y" || choice == "yes":
		return app.ApprovalOnce
	case offersSession && (choice == "a" || choice == "always"):
		return app.ApprovalSession
	}
	return app.ApprovalDeny
}

func (t *terminalChat) Notice(message string) { fmt.Fprintf(t.out, "%s\n", message) }
func (t *terminalChat) TurnFailed(message string) {
	fmt.Fprintf(t.out, "The turn failed: %s\n", message)
}
func (t *terminalChat) TurnCancelled(reason string) {
	if reason != "" {
		fmt.Fprintf(t.out, "Interrupted: %s\n", reason)
		return
	}
	fmt.Fprintln(t.out, "Interrupted.")
}
