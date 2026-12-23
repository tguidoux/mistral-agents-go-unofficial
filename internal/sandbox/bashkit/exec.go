package bashkit

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/interp"
)

// execHandler runs the commands of the virtual bash. The sandbox has no binaries, so the commands the tools and
// the SDK's helpers need are built in; any other command fails as "not found", as it would on a host without it.
func (i *Interpreter) execHandler(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return nil
	}
	hc := interp.HandlerCtx(ctx)
	name := strings.TrimPrefix(args[0], builtinPrefix)
	operands := args[1:]
	out, errOut := hc.Stdout, hc.Stderr
	abs := func(name string) string { return i.abs(name) }
	fail := func(err error) error {
		fmt.Fprintln(errOut, "bashkit: "+name+": "+err.Error())
		return interp.NewExitStatus(1)
	}
	notFound := func() error {
		fmt.Fprintf(errOut, "bashkit: %s: command not found\n", name)
		return interp.NewExitStatus(127)
	}
	switch name {
	case "cat":
		for _, operand := range operands {
			content, err := i.fs.ReadFile(abs(operand))
			if err != nil {
				return fail(err)
			}
			_, _ = out.Write(content)
		}
	case "ls":
		if len(operands) == 0 {
			operands = []string{"."}
		}
		status := uint8(0)
		for _, operand := range operands {
			names, err := i.fs.List(abs(operand))
			if err != nil {
				fmt.Fprintln(errOut, "ls: "+operand+": "+err.Error())
				status = 2
				continue
			}
			if len(operands) > 1 {
				fmt.Fprintln(out, operand+":")
			}
			for _, name := range names {
				fmt.Fprintln(out, name)
			}
		}
		if status != 0 {
			return interp.NewExitStatus(status)
		}
	case "mkdir":
		parents := false
		if len(operands) > 0 && operands[0] == "-p" {
			parents = true
			operands = operands[1:]
		}
		for _, operand := range operands {
			if parents {
				if err := i.fs.MkdirAll(abs(operand)); err != nil {
					return fail(err)
				}
				continue
			}
			if i.fs.Exists(abs(operand)) {
				return fail(fmt.Errorf("file exists"))
			}
			if err := i.fs.MkdirAll(abs(operand)); err != nil {
				return fail(err)
			}
		}
	case "touch":
		for _, operand := range operands {
			if !i.fs.Exists(abs(operand)) {
				if err := i.fs.WriteFile(abs(operand), nil, 0o644); err != nil {
					return fail(err)
				}
			}
		}
	case "rm":
		recursive := false
		for len(operands) > 0 && strings.HasPrefix(operands[0], "-") {
			if strings.Contains(operands[0], "r") || strings.Contains(operands[0], "R") {
				recursive = true
			}
			operands = operands[1:]
		}
		for _, operand := range operands {
			var err error
			if recursive {
				err = i.fs.RemoveAll(abs(operand))
			} else {
				err = i.fs.Remove(abs(operand))
			}
			if err != nil {
				return fail(err)
			}
		}
	case "cp":
		if len(operands) < 2 {
			return fail(fmt.Errorf("missing operand"))
		}
		content, err := i.fs.ReadFile(abs(operands[0]))
		if err != nil {
			return fail(err)
		}
		target := abs(operands[len(operands)-1])
		if entry, err := i.fs.Stat(target); err == nil && entry.isDir {
			target = path.Join(target, path.Base(operands[0]))
		}
		if err := i.fs.WriteFile(target, content, 0o644); err != nil {
			return fail(err)
		}
	case "mv":
		if len(operands) != 2 {
			return fail(fmt.Errorf("missing operand"))
		}
		content, err := i.fs.ReadFile(abs(operands[0]))
		if err != nil {
			return fail(err)
		}
		target := abs(operands[1])
		if entry, err := i.fs.Stat(target); err == nil && entry.isDir {
			target = path.Join(target, path.Base(operands[0]))
		}
		if err := i.fs.WriteFile(target, content, 0o644); err != nil {
			return fail(err)
		}
		return i.fs.Remove(abs(operands[0]))
	case "head":
		lines, bytes_ := 10, 0
		for len(operands) > 0 && strings.HasPrefix(operands[0], "-") {
			flag := operands[0]
			operands = operands[1:]
			switch {
			case flag == "-n" || flag == "-c":
				// "-n 5" and "-c 2" arrive as two words.
				if len(operands) > 0 {
					value, _ := strconv.Atoi(operands[0])
					operands = operands[1:]
					if flag == "-n" {
						lines = value
					} else {
						bytes_ = value
					}
				}
			case strings.HasPrefix(flag, "-n"):
				lines, _ = strconv.Atoi(strings.TrimPrefix(flag, "-n"))
			case strings.HasPrefix(flag, "-c"):
				bytes_, _ = strconv.Atoi(strings.TrimPrefix(flag, "-c"))
			}
		}
		if len(operands) == 0 {
			operands = []string{"-"}
		}
		for _, operand := range operands {
			content, err := i.readInput(ctx, operand)
			if err != nil {
				return fail(err)
			}
			if bytes_ > 0 {
				_, _ = out.Write(content[:min(bytes_, len(content))])
			} else {
				_, _ = out.Write(headLines(content, lines))
			}
		}
	case "tail":
		lines, fromByte := 10, 0
		for len(operands) > 0 && strings.HasPrefix(operands[0], "-") {
			flag := operands[0]
			operands = operands[1:]
			switch {
			case flag == "-n" || flag == "-c":
				if len(operands) > 0 {
					value, _ := strconv.Atoi(operands[0])
					operands = operands[1:]
					if flag == "-n" {
						lines = value
					} else {
						fromByte = value
					}
				}
			case strings.HasPrefix(flag, "-n"):
				lines, _ = strconv.Atoi(strings.TrimPrefix(flag, "-n"))
			case strings.HasPrefix(flag, "-c"):
				fromByte, _ = strconv.Atoi(strings.TrimPrefix(flag, "-c"))
			}
		}
		if len(operands) == 0 {
			operands = []string{"-"}
		}
		for _, operand := range operands {
			content, err := i.readInput(ctx, operand)
			if err != nil {
				return fail(err)
			}
			if fromByte > 0 {
				_, _ = out.Write(content[min(fromByte-1, len(content)):])
			} else {
				_, _ = out.Write(tailLines(content, lines))
			}
		}
	case "wc":
		for len(operands) > 0 && strings.HasPrefix(operands[0], "-") {
			operands = operands[1:]
		}
		if len(operands) == 0 {
			operands = []string{"-"}
		}
		for _, operand := range operands {
			content, err := i.readInput(ctx, operand)
			if err != nil {
				return fail(err)
			}
			label := operand
			if operand == "-" {
				label = ""
			}
			fmt.Fprintf(out, "%d %d %d %s\n", countLines(content),
				len(strings.Fields(string(content))), len(content), label)
		}
	case "sha256sum":
		if len(operands) == 0 {
			operands = []string{"-"}
		}
		for _, operand := range operands {
			content, err := i.readInput(ctx, operand)
			if err != nil {
				return fail(err)
			}
			fmt.Fprintf(out, "%s  %s\n", hashHex(content), operand)
		}
	case "shasum":
		if len(operands) > 0 && operands[0] == "-a" {
			operands = operands[2:]
		}
		if len(operands) == 0 {
			operands = []string{"-"}
		}
		for _, operand := range operands {
			content, err := i.readInput(ctx, operand)
			if err != nil {
				return fail(err)
			}
			fmt.Fprintf(out, "%s  %s\n", hashHex(content), operand)
		}
	case "base64":
		decode := false
		for len(operands) > 0 && strings.HasPrefix(operands[0], "-") {
			if operands[0] == "-d" || operands[0] == "--decode" {
				decode = true
			}
			operands = operands[1:]
		}
		content, err := i.readInput(ctx, strings.Join(operands, " "))
		if err != nil {
			return fail(err)
		}
		if decode {
			decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(content)))
			if err != nil {
				return fail(err)
			}
			_, _ = out.Write(decoded)
		} else {
			fmt.Fprintln(out, base64.StdEncoding.EncodeToString(content))
		}
	case "grep":
		if err := builtinGrep(operands, i, out, errOut); err != nil {
			return err
		}
	case "sed":
		if err := builtinSed(operands, i, out, errOut); err != nil {
			return err
		}
	case "seq":
		start, end, step := 1, 1, 1
		switch len(operands) {
		case 1:
			end, _ = strconv.Atoi(operands[0])
		case 2:
			start, _ = strconv.Atoi(operands[0])
			end, _ = strconv.Atoi(operands[1])
		case 3:
			start, _ = strconv.Atoi(operands[0])
			step, _ = strconv.Atoi(operands[1])
			end, _ = strconv.Atoi(operands[2])
		}
		if step == 0 {
			step = 1
		}
		for n := start; (step > 0 && n <= end) || (step < 0 && n >= end); n += step {
			fmt.Fprintln(out, n)
		}
	case "tr":
		if len(operands) < 2 {
			return fail(fmt.Errorf("missing operand"))
		}
		content, _ := io.ReadAll(hc.Stdin)
		fmt.Fprint(out, translate(string(content), operands[0], operands[1]))
	case "sort":
		content, _ := io.ReadAll(hc.Stdin)
		lines := strings.Split(strings.TrimSuffix(string(content), "\n"), "\n")
		sort.Strings(lines)
		for _, line := range lines {
			fmt.Fprintln(out, line)
		}
	case "cut":
		content, _ := io.ReadAll(hc.Stdin)
		field, delimiter := 1, "\t"
		for n := 0; n < len(operands); n++ {
			switch {
			case strings.HasPrefix(operands[n], "-d"):
				delimiter = strings.TrimPrefix(operands[n], "-d")
			case strings.HasPrefix(operands[n], "-f"):
				field, _ = strconv.Atoi(strings.TrimPrefix(operands[n], "-f"))
			}
		}
		for _, line := range strings.Split(strings.TrimSuffix(string(content), "\n"), "\n") {
			parts := strings.Split(line, delimiter)
			if field >= 1 && field <= len(parts) {
				fmt.Fprintln(out, parts[field-1])
			}
		}
	case "basename":
		for _, operand := range operands {
			fmt.Fprintln(out, path.Base(operand))
		}
	case "dirname":
		for _, operand := range operands {
			fmt.Fprintln(out, path.Dir(operand))
		}
	case "command_not_found_handle":
		return notFound()
	default:
		return notFound()
	}
	return nil
}

// isBuiltinCommand reports whether name is a command the virtual bash implements itself, which the interpreter
// must not answer with its own builtin.
func isBuiltinCommand(name string) bool {
	switch name {
	case "cat", "ls", "mkdir", "touch", "rm", "cp", "mv", "head", "tail", "wc", "sha256sum", "shasum", "base64",
		"grep", "sed", "seq", "tr", "sort", "cut", "basename", "dirname":
		return true
	}
	return false
}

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
