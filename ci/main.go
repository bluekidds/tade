// Command ci holds the repository's rules as checks. It is run by ci.sh, locally and in CI, and is
// not part of the tade binary.
//
//	go run ./ci rules [base-ref]        check R1-R4
//	go run ./ci changes [base-ref]      print scope=docs|mac|all and mac=true|false (Mac app to build)
//	go run ./ci test <mode>             run the tests (test.go)
package main

import (
	"fmt"
	"os"
)

func main() {
	args := os.Args[1:]
	if len(args) < 1 || len(args) > 2 {
		fmt.Fprintln(os.Stderr, "usage: go run ./ci rules|changes [base-ref] | test <mode>")
		os.Exit(2)
	}
	if args[0] == "test" && len(args) == 2 {
		if err := runTests(".", args[1], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "ci:", err)
			os.Exit(1)
		}
		return
	}
	ref := ""
	if len(args) == 2 {
		ref = args[1]
	}
	c, err := load(".", ref)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ci:", err)
		os.Exit(1)
	}
	switch args[0] {
	case "rules":
		fmt.Printf("rules: comparing with %s (%.12s)\n", c.baseName, c.base)
		r := c.check()
		for _, s := range r.exempt {
			fmt.Printf("\n!!! R1 EXEMPTION USED !!! %s\n", s)
		}
		for _, s := range r.errors {
			fmt.Println(s)
		}
		if c.err != nil {
			fmt.Fprintln(os.Stderr, "ci:", c.err)
			os.Exit(1)
		}
		if len(r.errors) > 0 {
			fmt.Printf("rules: %d failure(s)\n", len(r.errors))
			os.Exit(1)
		}
		fmt.Println("rules: ok")
	case "changes":
		scope, mac := c.scope(), c.macChanged()
		if c.err != nil {
			fmt.Fprintln(os.Stderr, "ci:", c.err)
			os.Exit(1)
		}
		fmt.Printf("scope=%s\nmac=%t\n", scope, mac)
	default:
		fmt.Fprintln(os.Stderr, "ci: unknown command", args[0])
		os.Exit(2)
	}
}
