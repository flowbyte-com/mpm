//go:build !linux

package managed

import "fmt"

// hideTerminalEcho is unavailable off Linux; callers fall back to an explicit
// secure credential reference or environment variable instead of an unsafe
// echoed prompt.
func hideTerminalEcho() (func(), func(), error) {
	return nil, nil, fmt.Errorf("private terminal prompt unsupported on this platform")
}

// TTYPrompt is unavailable off Linux; use --credential-ref or an environment
// variable to provide the protected credential reference.
func TTYPrompt(prompt string, secret bool) (string, error) {
	return "", fmt.Errorf("interactive prompt unsupported on this platform; use --credential-ref or an environment variable")
}
