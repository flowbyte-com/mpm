// mpm-cohort-0031 is a versioned, one-off administrative utility for the
// approved MH-001B historical synthetic cohort. It is not an installed runtime
// binary and is not registered as an agent tool.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/flowbyte-com/mpm/internal/buildinfo"
	"github.com/flowbyte-com/mpm/internal/cohort0031"
)

func fail(err error) {
	fmt.Fprintln(os.Stderr, "❌ "+err.Error())
	os.Exit(1)
}

func flagValue(args []string, name string) (string, error) {
	for i := 0; i < len(args); i++ {
		if args[i] == name {
			if i+1 >= len(args) {
				return "", fmt.Errorf("missing value for %s", name)
			}
			return args[i+1], nil
		}
		if strings.HasPrefix(args[i], name+"=") {
			return strings.TrimPrefix(args[i], name+"="), nil
		}
	}
	return "", nil
}

func main() {
	if len(os.Args) < 2 {
		fail(fmt.Errorf("usage: mpm-cohort-0031 identity|prepare|approve|execute|status|retire"))
	}
	cmd := os.Args[1]
	args := os.Args[2:]
	ws := cohort0031.Workspace()
	build := buildinfo.Commit
	if build == "" || build == "unknown" {
		fail(fmt.Errorf("cohort0031: authoritative utility build identity unavailable"))
	}
	switch cmd {
	case "identity":
		if len(args) != 0 {
			fail(fmt.Errorf("identity accepts no arguments"))
		}
		id, err := cohort0031.IdentityReport(ws, build)
		if err != nil {
			fail(err)
		}
		b, _ := json.MarshalIndent(id, "", " ")
		fmt.Println(string(b))
	case "prepare":
		resume, err := flagValue(args, "--resume")
		if err != nil {
			fail(err)
		}
		if resume == "" && len(args) != 0 {
			fail(fmt.Errorf("prepare accepts no arguments"))
		}
		if resume != "" && len(args) != 2 {
			fail(fmt.Errorf("prepare expects exactly --resume <prior-digest>"))
		}
		m, err := cohort0031.Prepare(ws, build, resume)
		if err != nil {
			fail(err)
		}
		b, _ := json.MarshalIndent(m, "", " ")
		fmt.Println(string(b))
	case "approve":
		mp, err := flagValue(args, "--manifest")
		if err != nil {
			fail(err)
		}
		op, err := flagValue(args, "--operator")
		if err != nil {
			fail(err)
		}
		if mp == "" || op == "" {
			fail(fmt.Errorf("approve requires --manifest and --operator"))
		}
		operator := op + "@" + os.Getenv("USER")
		a, err := cohort0031.Approve(ws, mp, operator, build)
		if err != nil {
			fail(err)
		}
		b, _ := json.MarshalIndent(a, "", " ")
		fmt.Println(string(b))
	case "execute":
		mp, err := flagValue(args, "--manifest")
		if err != nil || mp == "" {
			fail(fmt.Errorf("execute requires --manifest"))
		}
		r, err := cohort0031.Execute(ws, mp, build)
		if err != nil {
			fail(err)
		}
		b, _ := json.MarshalIndent(r, "", " ")
		fmt.Println(string(b))
	case "status":
		mp, err := flagValue(args, "--manifest")
		if err != nil || mp == "" {
			fail(fmt.Errorf("status requires --manifest"))
		}
		path, err := cohort0031.StatusPath(ws, mp)
		if err != nil {
			fail(err)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			fail(err)
		}
		fmt.Print(string(b))
	case "retire":
		mp, err := flagValue(args, "--manifest")
		if err != nil || mp == "" {
			fail(fmt.Errorf("retire requires --manifest"))
		}
		if _, err := cohort0031.StatusPath(ws, mp); err != nil {
			fail(err)
		}
		if err := cohort0031.Retire(ws); err != nil {
			fail(err)
		}
		fmt.Println("retired")
	default:
		fail(fmt.Errorf("unknown command %q", cmd))
	}
}
