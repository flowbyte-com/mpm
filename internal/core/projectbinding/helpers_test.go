package projectbinding

import (
	"os"
	"path/filepath"

	"github.com/flowbyte-com/mpm-core/assignment"
)

func assignmentAuthorityForTest() assignment.OperatorAuthority {
	return assignment.NewLocalOperatorAuthority("operator")
}

func writeFile(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0600)
}

func mkdirAll(path string) error {
	return os.MkdirAll(path, 0700)
}
