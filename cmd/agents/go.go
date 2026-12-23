package main

import (
	"os/exec"
	"strings"
)

// runGo runs a go command in dir and returns its combined output as an error.
func runGo(dir string, args ...string) error {
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	if err != nil {
		text := strings.TrimSpace(string(output))
		if text == "" {
			return &goError{message: "go " + strings.Join(args, " ") + " failed: " + err.Error()}
		}
		return &goError{message: text}
	}
	return nil
}

type goError struct{ message string }

func (e *goError) Error() string { return e.message }
