//go:build linux

package managed

import (
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

// hideTerminalEcho disables echo on stdin using the kernel terminal interface.
// It is used only for the private credential prompt; the value is read from
// stdin and never echoed or placed in argv.
func hideTerminalEcho() (func(), func(), error) {
	fd := int(os.Stdin.Fd())
	var original syscall.Termios
	if _, _, errno := syscall.Syscall6(syscall.SYS_IOCTL, uintptr(fd), uintptr(syscall.TCGETS), uintptr(unsafe.Pointer(&original)), 0, 0, 0); errno != 0 {
		return nil, nil, fmt.Errorf("stdin is not a terminal (errno %d)", errno)
	}
	hide := func() {
		hidden := original
		hidden.Lflag &^= syscall.ECHO
		_, _, _ = syscall.Syscall6(syscall.SYS_IOCTL, uintptr(fd), uintptr(syscall.TCSETS), uintptr(unsafe.Pointer(&hidden)), 0, 0, 0)
	}
	restore := func() {
		_, _, _ = syscall.Syscall6(syscall.SYS_IOCTL, uintptr(fd), uintptr(syscall.TCSETS), uintptr(unsafe.Pointer(&original)), 0, 0, 0)
	}
	return hide, restore, nil
}

// TTYPrompt reads a value from the operator terminal.
func TTYPrompt(prompt string, secret bool) (string, error) {
	return readPromptLine(os.Stdin, prompt, secret)
}
