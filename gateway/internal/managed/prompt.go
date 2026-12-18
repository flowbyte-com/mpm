package managed

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"
)

// PromptFunc obtains an operator-supplied value. secret=true requires that the
// value is not echoed and never enters argv, config output, logs or audit.
// It is injected in tests so guided setup is testable non-interactively.
type PromptFunc func(prompt string, secret bool) (string, error)

func readPromptLine(r io.Reader, prompt string, secret bool) (string, error) {
	if secret {
		hide, restore, err := hideTerminalEcho()
		if err != nil {
			return "", fmt.Errorf("private prompt unavailable: %w (use --credential-ref or an environment variable instead)", err)
		}
		hide()
		defer restore()
	}
	fmt.Fprint(os.Stderr, prompt)
	line, err := bufio.NewReader(r).ReadString('\n')
	fmt.Fprintln(os.Stderr)
	if err != nil && err != io.EOF {
		return "", err
	}
	value := strings.TrimRight(line, "\r\n")
	if strings.TrimSpace(value) == "" {
		return "", fmt.Errorf("empty input")
	}
	return value, nil
}
