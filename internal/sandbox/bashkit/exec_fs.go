package bashkit

import (
	"fmt"
	"path"
	"strings"

	"mvdan.cc/sh/v3/interp"
)

// The file commands of the virtual bash.

func runCat(c *command, operands []string) error {
	for _, operand := range operands {
		content, err := c.i.fs.ReadFile(c.abs(operand))
		if err != nil {
			return c.fail(err)
		}
		_, _ = c.out.Write(content)
	}
	return nil
}

func runLs(c *command, operands []string) error {
	if len(operands) == 0 {
		operands = []string{"."}
	}
	status := uint8(0)
	for _, operand := range operands {
		names, err := c.i.fs.List(c.abs(operand))
		if err != nil {
			fmt.Fprintln(c.errOut, "ls: "+operand+": "+err.Error())
			status = 2
			continue
		}
		if len(operands) > 1 {
			fmt.Fprintln(c.out, operand+":")
		}
		for _, name := range names {
			fmt.Fprintln(c.out, name)
		}
	}
	if status != 0 {
		return interp.NewExitStatus(status)
	}
	return nil
}

func runMkdir(c *command, operands []string) error {
	parents := false
	if len(operands) > 0 && operands[0] == "-p" {
		parents = true
		operands = operands[1:]
	}
	for _, operand := range operands {
		if parents {
			if err := c.i.fs.MkdirAll(c.abs(operand)); err != nil {
				return c.fail(err)
			}
			continue
		}
		if c.i.fs.Exists(c.abs(operand)) {
			return c.fail(fmt.Errorf("file exists"))
		}
		if err := c.i.fs.MkdirAll(c.abs(operand)); err != nil {
			return c.fail(err)
		}
	}
	return nil
}

func runTouch(c *command, operands []string) error {
	for _, operand := range operands {
		if !c.i.fs.Exists(c.abs(operand)) {
			if err := c.i.fs.WriteFile(c.abs(operand), nil, 0o644); err != nil {
				return c.fail(err)
			}
		}
	}
	return nil
}

func runRm(c *command, operands []string) error {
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
			err = c.i.fs.RemoveAll(c.abs(operand))
		} else {
			err = c.i.fs.Remove(c.abs(operand))
		}
		if err != nil {
			return c.fail(err)
		}
	}
	return nil
}

func runCp(c *command, operands []string) error {
	if len(operands) < 2 {
		return c.fail(fmt.Errorf("missing operand"))
	}
	content, err := c.i.fs.ReadFile(c.abs(operands[0]))
	if err != nil {
		return c.fail(err)
	}
	target := c.abs(operands[len(operands)-1])
	if entry, err := c.i.fs.Stat(target); err == nil && entry.isDir {
		target = path.Join(target, path.Base(operands[0]))
	}
	if err := c.i.fs.WriteFile(target, content, 0o644); err != nil {
		return c.fail(err)
	}
	return nil
}

func runMv(c *command, operands []string) error {
	if len(operands) != 2 {
		return c.fail(fmt.Errorf("missing operand"))
	}
	content, err := c.i.fs.ReadFile(c.abs(operands[0]))
	if err != nil {
		return c.fail(err)
	}
	target := c.abs(operands[1])
	if entry, err := c.i.fs.Stat(target); err == nil && entry.isDir {
		target = path.Join(target, path.Base(operands[0]))
	}
	if err := c.i.fs.WriteFile(target, content, 0o644); err != nil {
		return c.fail(err)
	}
	return c.i.fs.Remove(c.abs(operands[0]))
}

func runBasename(c *command, operands []string) error {
	for _, operand := range operands {
		fmt.Fprintln(c.out, path.Base(operand))
	}
	return nil
}

func runDirname(c *command, operands []string) error {
	for _, operand := range operands {
		fmt.Fprintln(c.out, path.Dir(operand))
	}
	return nil
}
