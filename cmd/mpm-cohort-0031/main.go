// mpm-cohort-0031 is a versioned, one-off administrative utility for the
// approved MH-001B historical synthetic cohort. It is not an installed runtime
// binary and is not registered as an agent tool.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/flowbyte-com/mpm/internal/cohort0031"
)

func fail(err error) {
	fmt.Fprintln(os.Stderr, "❌ "+err.Error())
	os.Exit(1)
}

func parseFlags(args []string, allowed ...string) (map[string]string, error) {
	ok := map[string]bool{}
	for _, a := range allowed {
		ok[a] = true
	}
	out := map[string]string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		name := strings.TrimLeft(a, "-")
		if eq := strings.Index(name, "="); eq >= 0 {
			value := name[eq+1:]
			name = name[:eq]
			if !ok[name] {
				return nil, fmt.Errorf("unknown argument %q", a)
			}
			out[name] = value
			continue
		}
		if !ok[name] {
			return nil, fmt.Errorf("unknown argument %q", a)
		}
		if i+1 >= len(args) || strings.HasPrefix(args[i+1], "--") {
			return nil, fmt.Errorf("missing value for --%s", name)
		}
		out[name] = args[i+1]
		i++
	}
	return out, nil
}

func require(f map[string]string, names ...string) error {
	for _, n := range names {
		if f[n] == "" {
			return fmt.Errorf("missing required --%s", n)
		}
	}
	return nil
}

func main() {
	if len(os.Args) < 2 {
		fail(fmt.Errorf("usage: mpm-cohort-0031 identity|prepare|approve|execute|status|retire"))
	}
	cmd := os.Args[1]
	args := os.Args[2:]
	ws := cohort0031.Workspace()
	if cohort0031.BuildCommit() == "" || cohort0031.BuildCommit() == "unknown" {
		fail(fmt.Errorf("cohort0031: authoritative utility build identity unavailable"))
	}
	switch cmd {
	case "identity":
		f, err := parseFlags(args)
		if err != nil {
			fail(err)
		}
		if len(f) != 0 {
			fail(fmt.Errorf("identity accepts no arguments"))
		}
		id, err := cohort0031.IdentityReport(ws)
		if err != nil {
			fail(err)
		}
		b, _ := json.MarshalIndent(id, "", " ")
		fmt.Println(string(b))
	case "prepare":
		f, err := parseFlags(args, "manifest", "resume")
		if err != nil {
			fail(err)
		}
		if err := require(f, "manifest"); err != nil {
			fail(err)
		}
		m, err := cohort0031.Prepare(ws, f["manifest"], f["resume"])
		if err != nil {
			fail(err)
		}
		b, _ := json.MarshalIndent(m, "", " ")
		fmt.Println(string(b))
	case "approve":
		f, err := parseFlags(args, "manifest", "operator")
		if err != nil {
			fail(err)
		}
		if err := require(f, "manifest", "operator"); err != nil {
			fail(err)
		}
		operator := f["operator"] + "@" + os.Getenv("USER")
		a, err := cohort0031.Approve(ws, f["manifest"], operator, cohort0031.BuildCommit())
		if err != nil {
			fail(err)
		}
		b, _ := json.MarshalIndent(a, "", " ")
		fmt.Println(string(b))
	case "execute":
		f, err := parseFlags(args, "manifest")
		if err != nil {
			fail(err)
		}
		if err := require(f, "manifest"); err != nil {
			fail(err)
		}
		r, err := cohort0031.Execute(ws, f["manifest"], cohort0031.BuildCommit())
		if r != nil {
			b, _ := json.MarshalIndent(r, "", " ")
			fmt.Println(string(b))
		}
		if err != nil {
			fail(err)
		}
	case "status":
		f, err := parseFlags(args, "manifest")
		if err != nil {
			fail(err)
		}
		if err := require(f, "manifest"); err != nil {
			fail(err)
		}
		path, err := cohort0031.StatusPath(ws, f["manifest"])
		if err != nil {
			fail(err)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			fail(err)
		}
		fmt.Print(string(b))
	case "retire":
		f, err := parseFlags(args, "manifest")
		if err != nil {
			fail(err)
		}
		if err := require(f, "manifest"); err != nil {
			fail(err)
		}
		if _, err := cohort0031.StatusPath(ws, f["manifest"]); err != nil {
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
