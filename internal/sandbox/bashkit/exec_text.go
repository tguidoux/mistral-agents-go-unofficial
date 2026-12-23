package bashkit

import (
	"encoding/base64"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
)

// The text commands of the virtual bash.

func runHead(c *command, operands []string) error {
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
		content, err := c.readInput(operand)
		if err != nil {
			return c.fail(err)
		}
		if bytes_ > 0 {
			_, _ = c.out.Write(content[:min(bytes_, len(content))])
		} else {
			_, _ = c.out.Write(headLines(content, lines))
		}
	}
	return nil
}

func runTail(c *command, operands []string) error {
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
		content, err := c.readInput(operand)
		if err != nil {
			return c.fail(err)
		}
		if fromByte > 0 {
			_, _ = c.out.Write(content[min(fromByte-1, len(content)):])
		} else {
			_, _ = c.out.Write(tailLines(content, lines))
		}
	}
	return nil
}

func runWc(c *command, operands []string) error {
	for len(operands) > 0 && strings.HasPrefix(operands[0], "-") {
		operands = operands[1:]
	}
	if len(operands) == 0 {
		operands = []string{"-"}
	}
	for _, operand := range operands {
		content, err := c.readInput(operand)
		if err != nil {
			return c.fail(err)
		}
		label := operand
		if operand == "-" {
			label = ""
		}
		fmt.Fprintf(c.out, "%d %d %d %s\n", countLines(content),
			len(strings.Fields(string(content))), len(content), label)
	}
	return nil
}

func runSha256sum(c *command, operands []string) error {
	if len(operands) == 0 {
		operands = []string{"-"}
	}
	for _, operand := range operands {
		content, err := c.readInput(operand)
		if err != nil {
			return c.fail(err)
		}
		fmt.Fprintf(c.out, "%s  %s\n", hashHex(content), operand)
	}
	return nil
}

func runShasum(c *command, operands []string) error {
	if len(operands) > 0 && operands[0] == "-a" {
		operands = operands[2:]
	}
	if len(operands) == 0 {
		operands = []string{"-"}
	}
	for _, operand := range operands {
		content, err := c.readInput(operand)
		if err != nil {
			return c.fail(err)
		}
		fmt.Fprintf(c.out, "%s  %s\n", hashHex(content), operand)
	}
	return nil
}

func runBase64(c *command, operands []string) error {
	decode := false
	for len(operands) > 0 && strings.HasPrefix(operands[0], "-") {
		if operands[0] == "-d" || operands[0] == "--decode" {
			decode = true
		}
		operands = operands[1:]
	}
	content, err := c.readInput(strings.Join(operands, " "))
	if err != nil {
		return c.fail(err)
	}
	if decode {
		decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(content)))
		if err != nil {
			return c.fail(err)
		}
		_, _ = c.out.Write(decoded)
	} else {
		fmt.Fprintln(c.out, base64.StdEncoding.EncodeToString(content))
	}
	return nil
}

func runSeq(c *command, operands []string) error {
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
		fmt.Fprintln(c.out, n)
	}
	return nil
}

func runTr(c *command, operands []string) error {
	if len(operands) < 2 {
		return c.fail(fmt.Errorf("missing operand"))
	}
	content, _ := io.ReadAll(c.stdin)
	fmt.Fprint(c.out, translate(string(content), operands[0], operands[1]))
	return nil
}

func runSort(c *command, operands []string) error {
	content, _ := io.ReadAll(c.stdin)
	lines := strings.Split(strings.TrimSuffix(string(content), "\n"), "\n")
	sort.Strings(lines)
	for _, line := range lines {
		fmt.Fprintln(c.out, line)
	}
	return nil
}

func runCut(c *command, operands []string) error {
	content, _ := io.ReadAll(c.stdin)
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
			fmt.Fprintln(c.out, parts[field-1])
		}
	}
	return nil
}
