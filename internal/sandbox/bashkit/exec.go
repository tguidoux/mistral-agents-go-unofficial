package bashkit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/interp"
)

// command is one run of a built-in command: the interpreter, the command's name and its streams.
type command struct {
	i      *Interpreter
	ctx    context.Context
	name   string
	stdin  io.Reader
	out    io.Writer
	errOut io.Writer
}

// builtinFunc runs a built-in command on its operands.
type builtinFunc func(c *command, operands []string) error

// builtins are the commands the virtual bash implements itself. The sandbox has no binaries, so the commands the
// tools and the SDK's helpers need are built in.
var builtins = map[string]builtinFunc{
	// exec_fs.go
	"cat": runCat, "ls": runLs, "mkdir": runMkdir, "touch": runTouch, "rm": runRm, "cp": runCp, "mv": runMv,
	"basename": runBasename, "dirname": runDirname,
	// exec_text.go
	"head": runHead, "tail": runTail, "wc": runWc, "sha256sum": runSha256sum, "shasum": runShasum,
	"base64": runBase64, "seq": runSeq, "tr": runTr, "sort": runSort, "cut": runCut,
	"grep": func(c *command, operands []string) error { return builtinGrep(operands, c.i, c.out, c.errOut) },
	"sed":  func(c *command, operands []string) error { return builtinSed(operands, c.i, c.out, c.errOut) },
}

// execHandler runs the commands of the virtual bash; any command outside builtins fails as "not found", as it
// would on a host without it.
func (i *Interpreter) execHandler(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return nil
	}
	hc := interp.HandlerCtx(ctx)
	c := &command{i: i, ctx: ctx, name: strings.TrimPrefix(args[0], builtinPrefix), stdin: hc.Stdin, out: hc.Stdout,
		errOut: hc.Stderr}
	run, ok := builtins[c.name]
	if !ok {
		fmt.Fprintf(c.errOut, "bashkit: %s: command not found\n", c.name)
		return interp.NewExitStatus(127)
	}
	return run(c, args[1:])
}

// isBuiltinCommand reports whether name is a command the virtual bash implements itself, which the interpreter
// must not answer with its own builtin.
func isBuiltinCommand(name string) bool {
	_, ok := builtins[name]
	return ok
}

func (c *command) abs(name string) string { return c.i.abs(name) }

// fail reports err on standard error and exits with status 1.
func (c *command) fail(err error) error {
	fmt.Fprintln(c.errOut, "bashkit: "+c.name+": "+err.Error())
	return interp.NewExitStatus(1)
}

// readInput reads the named file, or the shell's standard input for "-" or "".
func (c *command) readInput(operand string) ([]byte, error) { return c.i.readInput(c.ctx, operand) }

// readInput reads a command's input: the named file, or the shell's standard input (a pipe) for "-" or "".
func (i *Interpreter) readInput(ctx context.Context, operand string) ([]byte, error) {
	if operand != "" && operand != "-" {
		return i.fs.ReadFile(i.abs(operand))
	}
	return io.ReadAll(interp.HandlerCtx(ctx).Stdin)
}

// countLines counts the lines of content, as wc(1) does: one per newline.
func countLines(content []byte) int {
	return strings.Count(string(content), "\n")
}

// translate maps the characters of set to those of replacement, as tr(1) does for the sets the helpers use.
func translate(content, from, to string) string {
	from = unescapeTr(from)
	to = unescapeTr(to)
	var b strings.Builder
	for _, r := range content {
		index := strings.IndexRune(from, r)
		if index >= 0 && index < len([]rune(to)) {
			b.WriteRune([]rune(to)[index])
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// unescapeTr turns the escapes tr(1) accepts into characters.
func unescapeTr(set string) string {
	return strings.NewReplacer(`\n`, "\n", `\t`, "\t", `\r`, "\r", `\\`, `\`).Replace(set)
}

func hashHex(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

func headLines(content []byte, lines int) []byte {
	if lines <= 0 {
		return nil
	}
	parts := strings.SplitAfter(string(content), "\n")
	if len(parts) > lines {
		parts = parts[:lines]
	}
	return []byte(strings.Join(parts, ""))
}

func tailLines(content []byte, lines int) []byte {
	if lines <= 0 {
		return nil
	}
	parts := strings.SplitAfter(string(content), "\n")
	if len(parts) > lines {
		parts = parts[len(parts)-lines:]
	}
	return []byte(strings.Join(parts, ""))
}

func builtinGrep(args []string, i *Interpreter, out, errOut io.Writer) error {
	pattern := ""
	files := []string{}
	invert, quiet := false, false
	for n := 0; n < len(args); n++ {
		arg := args[n]
		switch {
		case arg == "--":
			files = args[n+1:]
			n = len(args)
		case arg == "-v":
			invert = true
		case arg == "-q" || arg == "--quiet":
			quiet = true
		case strings.HasPrefix(arg, "-") && len(arg) > 1 && !strings.HasPrefix(arg, "--"):
			// Flags the helpers do not use are accepted and ignored.
		case pattern == "":
			pattern = arg
		default:
			files = append(files, arg)
		}
	}
	if pattern == "" {
		return interp.NewExitStatus(2)
	}
	expression, err := regexp.Compile(strings.ReplaceAll(pattern, "\\", "\\\\"))
	if err != nil {
		fmt.Fprintln(errOut, "grep: invalid pattern: "+err.Error())
		return interp.NewExitStatus(2)
	}
	matched := false
	read := func(name string) ([]byte, error) {
		if name == "-" {
			return io.ReadAll(interp.HandlerCtx(context.Background()).Stdin)
		}
		return i.fs.ReadFile(i.abs(name))
	}
	for _, file := range files {
		content, err := read(file)
		if err != nil {
			fmt.Fprintln(errOut, "grep: "+file+": "+err.Error())
			return interp.NewExitStatus(2)
		}
		for _, line := range strings.Split(strings.TrimSuffix(string(content), "\n"), "\n") {
			hit := expression.MatchString(line) != invert
			if hit {
				matched = true
				if quiet {
					continue
				}
				if len(files) > 1 {
					fmt.Fprintf(out, "%s:", file)
				}
				fmt.Fprintln(out, line)
			}
		}
	}
	if !matched {
		return interp.NewExitStatus(1)
	}
	return nil
}

func builtinSed(args []string, i *Interpreter, out, errOut io.Writer) error {
	if len(args) == 0 {
		return interp.NewExitStatus(1)
	}
	script := args[0]
	files := args[1:]
	// The SDK's helpers use "sed -n 'N,Mp' FILE" and "s/old/new/[g]".
	if script == "-n" && len(files) > 0 {
		if err := sedPrintRange(files[0], files[1:], i, out, errOut); err != nil {
			return err
		}
		return nil
	}
	if strings.HasPrefix(script, "s/") {
		parts := strings.Split(script, "/")
		if len(parts) >= 3 {
			flags := ""
			if len(parts) > 3 {
				flags = parts[3]
			}
			return sedSubstitute(parts[1], parts[2], flags, files, i, out, errOut)
		}
	}
	fmt.Fprintln(errOut, "sed: unsupported script: "+script)
	return interp.NewExitStatus(1)
}

func sedPrintRange(rangeExpr string, files []string, i *Interpreter, out, errOut io.Writer) error {
	bounds := strings.Split(strings.TrimSuffix(rangeExpr, "p"), ",")
	from, to := 1, 1
	if len(bounds) == 2 {
		from, _ = strconv.Atoi(bounds[0])
		to, _ = strconv.Atoi(bounds[1])
	} else if len(bounds) == 1 {
		from, _ = strconv.Atoi(bounds[0])
		to = from
	}
	for _, file := range files {
		content, err := i.fs.ReadFile(i.abs(file))
		if err != nil {
			fmt.Fprintln(errOut, "sed: "+file+": "+err.Error())
			return interp.NewExitStatus(2)
		}
		for n, line := range strings.SplitAfter(string(content), "\n") {
			number := n + 1
			if number >= from && (to == 0 || number <= to) {
				_, _ = out.Write([]byte(line))
			}
		}
	}
	return nil
}

func sedSubstitute(old, replacement, flags string, files []string, i *Interpreter, out, errOut io.Writer) error {
	global := strings.Contains(flags, "g")
	for _, file := range files {
		content, err := i.fs.ReadFile(i.abs(file))
		if err != nil {
			fmt.Fprintln(errOut, "sed: "+file+": "+err.Error())
			return interp.NewExitStatus(2)
		}
		text := string(content)
		if global {
			text = strings.ReplaceAll(text, old, replacement)
		} else {
			text = strings.Replace(text, old, replacement, 1)
		}
		_, _ = out.Write([]byte(text))
	}
	return nil
}

func builtinTest(args []string, i *Interpreter) bool {
	if len(args) == 0 {
		return false
	}
	if len(args) == 1 {
		return args[0] != ""
	}
	if len(args) == 2 {
		switch args[0] {
		case "-e":
			return i.fs.Exists(i.abs(args[1]))
		case "-f":
			entry, err := i.fs.Stat(i.abs(args[1]))
			return err == nil && !entry.isDir
		case "-d":
			entry, err := i.fs.Stat(i.abs(args[1]))
			return err == nil && entry.isDir
		case "-s":
			entry, err := i.fs.Stat(i.abs(args[1]))
			return err == nil && len(entry.content) > 0
		case "-r", "-w", "-x":
			return i.fs.Exists(i.abs(args[1]))
		case "-z":
			return args[1] == ""
		case "-n":
			return args[1] != ""
		case "!":
			return !builtinTest(args[1:], i)
		}
		return false
	}
	if len(args) == 3 {
		left, operator, right := args[0], args[1], args[2]
		switch operator {
		case "=":
			return left == right
		case "!=":
			return left != right
		case "-eq":
			a, _ := strconv.Atoi(left)
			b, _ := strconv.Atoi(right)
			return a == b
		case "-ne":
			a, _ := strconv.Atoi(left)
			b, _ := strconv.Atoi(right)
			return a != b
		case "-lt":
			a, _ := strconv.Atoi(left)
			b, _ := strconv.Atoi(right)
			return a < b
		case "-le":
			a, _ := strconv.Atoi(left)
			b, _ := strconv.Atoi(right)
			return a <= b
		case "-gt":
			a, _ := strconv.Atoi(left)
			b, _ := strconv.Atoi(right)
			return a > b
		case "-ge":
			a, _ := strconv.Atoi(left)
			b, _ := strconv.Atoi(right)
			return a >= b
		}
	}
	if args[0] == "!" {
		return !builtinTest(args[1:], i)
	}
	return false
}
